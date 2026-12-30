// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine/null"
)

func TestNewRefusesRules(t *testing.T) {
	for name, edit := range map[string]func(*sessionRules){
		"a zero cap":                  func(r *sessionRules) { r.Cap = 0 },
		"a negative cap":              func(r *sessionRules) { r.Cap = -1 },
		"a zero timeout":              func(r *sessionRules) { r.Timeout = 0 },
		"a negative timeout":          func(r *sessionRules) { r.Timeout = -time.Second },
		"no unauthorised status":      func(r *sessionRules) { r.Unauthorized.Status = 0 },
		"a 2xx unauthorised":          func(r *sessionRules) { r.Unauthorized.Status = 200 },
		"no token alphabet":           func(r *sessionRules) { r.Token.Alphabet = "" },
		"a one-character alphabet":    func(r *sessionRules) { r.Token = profile.Token{Alphabet: "a", Length: 200} },
		"a repeated character":        func(r *sessionRules) { r.Token.Alphabet = "0123456789abcdee" },
		"a space in the alphabet":     func(r *sessionRules) { r.Token.Alphabet = "0123456789abcde " },
		"a control character":         func(r *sessionRules) { r.Token.Alphabet = "0123456789abcde\x01" },
		"a byte past ASCII":           func(r *sessionRules) { r.Token.Alphabet = "0123456789abcde\xff" },
		"a zero length":               func(r *sessionRules) { r.Token.Length = 0 },
		"a token a guesser can reach": func(r *sessionRules) { r.Token.Length = 16 },
		"more than the MAC holds":     func(r *sessionRules) { r.Token.Length = 65 },
		"no logout status":            func(r *sessionRules) { r.Logout = controller.Answer{} },
		"a logout that fails":         func(r *sessionRules) { r.Logout.Status = 404 },
		"no session type":             func(r *sessionRules) { r.Session.Type = "" },
		"no session name":             func(r *sessionRules) { r.Session.Name = "" },
		"no collection":               func(r *sessionRules) { r.Collection = nil },
		"a collection not an object":  func(r *sessionRules) { r.Collection = []byte(`["Members"]`) },
		"a collection cut short":      func(r *sessionRules) { r.Collection = []byte(`{"Name":"x"`) },
	} {
		rules := rulesB
		edit(&rules)
		clk := clock.NewDriven(epoch)
		sim, err := controller.New(treeWith(420), direct, null.New(clk), clk,
			controller.WithSessions(sessionsFrom(nil, []controller.Account{admin}, rules)))
		if err == nil || sim != nil {
			t.Errorf("New with %s = %v, %v; want a refusal", name, sim, err)
		}
	}
	clk := clock.NewDriven(epoch)
	if _, err := controller.New(treeWith(420), direct, null.New(clk), clk,
		controller.WithSessions(sessionsFrom(nil, []controller.Account{admin}, rulesB))); err != nil {
		t.Errorf("New with good rules = %v", err)
	}
	for name, tok := range map[string]profile.Token{"96 bits of hex": {Alphabet: hexDigits, Length: 24},
		"256 bits of hex": {Alphabet: hexDigits, Length: 64}, "20 alphanumerics": {Alphabet: alphanumeric, Length: 20}} {
		rules := rulesB
		rules.Token = tok
		if _, err := controller.New(treeWith(420), direct, null.New(clk), clk,
			controller.WithSessions(sessionsFrom(nil, []controller.Account{admin}, rules))); err != nil {
			t.Errorf("New with a token of %s = %v", name, err)
		}
	}
}

func TestSessionForms(t *testing.T) {
	t.Run("a token is printed in the family's form", func(t *testing.T) {
		for name, rules := range map[string]sessionRules{"A": rulesA, "B": rulesB} {
			rules.Cap = 64
			r := rigged(t, rules, treeWith(420), "seed-printed")
			used := map[rune]bool{}
			for range rules.Cap {
				tok, _ := r.login(admin)
				if len(tok) != rules.Token.Length {
					t.Fatalf("%s: token of %d characters, want %d", name, len(tok), rules.Token.Length)
				}
				for _, c := range tok {
					if !strings.ContainsRune(rules.Token.Alphabet, c) {
						t.Fatalf("%s: token holds %q, outside the family's alphabet", name, c)
					}
					used[c] = true
				}
				r.wantReads(name+": a printed token", tok)
			}
			if len(used) != len(rules.Token.Alphabet) {
				t.Errorf("%s: %d tokens used %d of the alphabet's %d characters, want all", name, rules.Cap, len(used),
					len(rules.Token.Alphabet))
			}
		}
	})
	t.Run("a logout answers in the family's form", func(t *testing.T) {
		for name, rules := range map[string]sessionRules{"A": rulesA, "B": rulesB} {
			r := rigged(t, rules, treeWith(420), "seed-logout-form")
			tok, loc := r.login(admin)
			r.clk.Advance(3 * time.Second)
			got := r.do("DELETE", loc, "", bearing(tok))
			want := rules.Logout
			want.Header = append(want.Header, wireDate(r.clk.Now()))
			r.wantForm(name+": a logout", got, want)
		}
	})
	t.Run("a session reads as the family types and names it", func(t *testing.T) {
		for name, rules := range map[string]sessionRules{"A": rulesA, "B": rulesB} {
			r := rigged(t, rules, treeWith(420), "seed-member-form")
			tok, loc := r.login(admin)
			for what, a := range map[string]controller.Answer{"the create": r.do("POST", sessionsPath, loginBody(viewer)),
				"a read": r.do("GET", loc, "", bearing(tok))} {
				var body struct {
					Type string `json:"@odata.type"`
					Name string
				}
				if err := json.Unmarshal(a.Body, &body); err != nil || body.Type != rules.Session.Type ||
					body.Name != rules.Session.Name {
					t.Errorf("%s: %s = %q (%v), want type %q named %q", name, what, a.Body, err, rules.Session.Type,
						rules.Session.Name)
				}
			}
		}
	})
	t.Run("with no collection captured, the family's is listed", func(t *testing.T) {
		for name, c := range map[string]struct {
			rules sessionRules
			want  string
		}{
			"A": {rulesA, `{"@odata.type":"#SessionCollection.SessionCollection","Name":"Sessions A","Members":[` +
				`{"@odata.id":"%s"}],"Members@odata.count":1}`},
			"B": {rulesB, `{"Name":"Sessions B","@odata.id":"` + sessionsPath + `","Description":"b","Members":[` +
				`{"@odata.id":"%s"}],"Members@odata.count":1}`},
		} {
			tree := treeWith(420)
			delete(tree, sessionsPath)
			r := rigged(t, c.rules, tree, "seed-fallback")
			tok, loc := r.login(admin)
			got := r.do("GET", sessionsPath, "", bearing(tok))
			if want := strings.Replace(c.want, "%s", loc, 1); got.Status != 200 || string(got.Body) != want {
				t.Errorf("%s: the collection = %d %s, want %s", name, got.Status, got.Body, want)
			}
		}
	})
	t.Run("a captured collection is listed live, without the tags of the body captured", func(t *testing.T) {
		tree := treeWith(420)
		tree[sessionsPath] = controller.Resource{Status: 200, Header: hdr("ETag", `W/"captured"`, "OData-Version", "4.0"),
			Body: []byte(`{"@odata.etag":"W/\"captured\"","@odata.id":"` + sessionsPath + `","Name":"Captured",` +
				`"Members":[],"Members@odata.count":0}`)}
		r := rigged(t, rulesA, tree, "seed-untagged")
		tok, loc := r.login(admin)
		got := r.do("GET", sessionsPath, "", bearing(tok))
		want := `{"@odata.id":"` + sessionsPath + `","Name":"Captured","Members":[{"@odata.id":"` + loc +
			`"}],"Members@odata.count":1}`
		if got.Status != 200 || string(got.Body) != want || len(values(got, "ETag")) != 0 ||
			valueOf(got, "OData-Version") != "4.0" {
			t.Errorf("the collection = %d %v %s, want %s with the captured head but its ETag", got.Status, got.Header,
				got.Body, want)
		}
	})
}

func TestUnauthorisedNamesThePath(t *testing.T) {
	const target = "/redfish/v1/Systems"
	rules := rulesA
	rules.UnauthorizedPath = target
	rules.Unauthorized = form(401, `{"error":{"message":"The resource at the URI '`+target+`' is unauthorized.",`+
		`"MessageArgs":["`+target+`","Unauthorized"],"Other":"`+target+`/Bios"}}`, "WWW-Authenticate", "Basic")
	r := rigged(t, rules, treeWith(420), "seed-named")
	for _, path := range []string{target, "/redfish/v1/Chassis", sessionsPath + "/x", `/redfish/v1/a"b`, `/redfish/v1/a\b`,
		"/redfish/v1/a\x01b", "/redfish/v1/a\xffb", "/redfish/v1/a<b>&c", "/redfish/v1/a'b", ""} {
		got := r.do("GET", path, "")
		var body struct {
			Error struct {
				Message     string `json:"message"`
				MessageArgs []string
				Other       string
			} `json:"error"`
		}
		named := strings.ToValidUTF8(path, "\uFFFD")
		if err := json.Unmarshal(got.Body, &body); err != nil || got.Status != 401 ||
			body.Error.Message != "The resource at the URI '"+named+"' is unauthorized." ||
			!slices.Equal(body.Error.MessageArgs, []string{named, "Unauthorized"}) || body.Error.Other != target+"/Bios" ||
			!slices.Equal(values(got, "WWW-Authenticate"), []string{"Basic"}) {
			t.Errorf("GET %q with no credentials = %d %v %s (%v), want the form naming the path", path, got.Status,
				got.Header, got.Body, err)
		}
	}
	plain := rigged(t, rulesA, treeWith(420), "seed-unnamed")
	plain.wantForm("an unauthorised form naming no path", plain.do("GET", "/redfish/v1/Chassis", ""), rulesA.Unauthorized)
}
