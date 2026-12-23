// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/internal/wire"
)

func TestSessionTable(t *testing.T) {
	t.Run("T-REPLAY-063", func(t *testing.T) {
		for _, k := range []int{2, 4} {
			r := rigged(t, rulesB, treeWith(420), "seed-063")
			var tokens, locations []string
			for range k {
				tok, loc := r.login(admin)
				tokens, locations = append(tokens, tok), append(locations, loc)
			}
			if got := r.do("DELETE", locations[1], "", bearing(tokens[1])); !twoXX(got.Status) {
				t.Fatalf("k=%d: DELETE of one session = %d %q, want 2xx", k, got.Status, got.Body)
			}
			want := slices.Delete(slices.Clone(locations), 1, 2)
			for _, h := range []string{"token", "basic"} {
				cred := bearing(tokens[0])
				if h == "basic" {
					cred = basicFor(admin)
				}
				members, count := r.listed(cred)
				if count != k-1 || !reflect.DeepEqual(members, want) {
					t.Errorf("k=%d, read by %s: the collection lists %q (count %d), want the %d live sessions %q", k, h,
						members, count, k-1, want)
				}
			}
		}
	})
	t.Run("T-REPLAY-064", func(t *testing.T) {
		r := rigged(t, rulesA, treeWith(420), "seed-064")
		tok1, loc1 := r.login(admin)
		_, loc2 := r.login(admin)
		tok3, _ := r.login(admin)
		r.wantForm("a create into the full table", r.do("POST", sessionsPath, loginBody(admin)), rulesA.Refused)
		if got := r.do("DELETE", loc1, "", bearing(tok1)); !twoXX(got.Status) {
			t.Errorf("DELETE with the session's own token = %d %q, want 2xx", got.Status, got.Body)
		}
		if got := r.do("DELETE", loc2, "", basicFor(admin)); !twoXX(got.Status) {
			t.Errorf("DELETE with Basic auth = %d %q, want 2xx", got.Status, got.Body)
		}
		r.wantForm("a read with a logged-out token", r.do("GET", systemsPath, "", bearing(tok1)), rulesA.Unauthorized)
		r.wantForm("a GET of a logged-out session", r.do("GET", loc2, "", bearing(tok3)), rulesA.NotFound)
		if members, count := r.listed(bearing(tok3)); count != 1 || len(members) != 1 {
			t.Errorf("after two logouts the collection lists %q (count %d), want one session", members, count)
		}
		r.login(admin)
		r.login(admin)
		r.wantForm("a create once both released slots are taken", r.do("POST", sessionsPath, loginBody(admin)),
			rulesA.Refused)
	})
	t.Run("wrong logins and invalid tokens get their own forms", func(t *testing.T) {
		for name, rules := range map[string]sessionRules{"A": rulesA, "B": rulesB} {
			r := rigged(t, rules, treeWith(420), "seed-forms")
			tok, _ := r.login(admin)
			wrong := admin
			wrong.Password += "x"
			stranger := controller.Account{UserName: "nobody-here", Password: admin.Password}
			shouted := admin
			shouted.UserName = strings.ToUpper(admin.UserName)
			for what, a := range map[string]controller.Account{"a wrong password": wrong, "an unknown user": stranger,
				"the user name in another case": shouted} {
				r.wantForm(name+": a create with "+what, r.do("POST", sessionsPath, loginBody(a)), rules.LoginRefused)
			}
			r.wantForm(name+": a GET with an invalid token", r.do("GET", systemsPath, "", bearing(tok+"0")),
				rules.Unauthorized)
			r.wantReads(name+": the session made before the refusals", tok)
		}
	})
	t.Run("T-REPLAY-069", func(t *testing.T) {
		for name, rules := range map[string]sessionRules{"A": rulesA, "B": rulesB} {
			r := rigged(t, rules, treeWith(420), "seed-069")
			var tokens []string
			for range rules.Cap {
				tok, _ := r.login(admin)
				tokens = append(tokens, tok)
			}
			r.wantForm(name+": the create past the cap", r.do("POST", sessionsPath, loginBody(viewer)), rules.Refused)
			for i, tok := range tokens {
				r.wantReads(fmt.Sprintf("%s: session %d of the full table", name, i+1), tok)
			}
			if _, count := r.listed(bearing(tokens[0])); count != rules.Cap {
				t.Errorf("%s: the full table lists %d sessions, want %d", name, count, rules.Cap)
			}
		}
	})
	t.Run("credentials are checked before the table, and a refused login takes no slot", func(t *testing.T) {
		r := rigged(t, rulesB, treeWith(420), "seed-order")
		r.login(admin)
		wrong := viewer
		wrong.Password = "not-it"
		for range 3 * rulesB.Cap {
			r.do("POST", sessionsPath, loginBody(wrong))
			r.do("POST", sessionsPath, `{"UserName":`)
		}
		for range rulesB.Cap - 1 {
			r.login(viewer)
		}
		r.wantForm("wrong credentials into the full table", r.do("POST", sessionsPath, loginBody(wrong)),
			rulesB.LoginRefused)
		r.wantForm("right credentials into the full table", r.do("POST", sessionsPath, loginBody(viewer)), rulesB.Refused)
	})
	t.Run("T-REPLAY-070", func(t *testing.T) {
		for _, timeout := range []int{420, 45} {
			r := rigged(t, rulesA, treeWith(timeout), "seed-070")
			for range rulesA.Cap {
				r.login(admin)
			}
			r.clk.Advance(time.Duration(timeout)*time.Second - time.Second)
			r.wantForm(fmt.Sprintf("T=%ds: a create 1 s before the idle sessions expire", timeout),
				r.do("POST", sessionsPath, loginBody(admin)), rulesA.Refused)
			r.clk.Advance(time.Second)
			r.login(admin)
		}
	})
}

func TestSessionTimeout(t *testing.T) {
	t.Run("T-REPLAY-067", func(t *testing.T) {
		for _, c := range []struct {
			name  string
			tree  captured
			idle  time.Duration
			rules sessionRules
		}{
			{"captured 420 s", treeWith(420), 420 * time.Second, rulesA},
			{"captured 45 s", treeWith(45), 45 * time.Second, rulesB},
		} {
			r := rigged(t, c.rules, c.tree, "seed-067")
			tok, loc := r.login(admin)
			r.clk.Advance(c.idle - time.Second)
			r.wantReads(c.name+": idle T-1 s", tok)
			r.clk.Advance(c.idle - time.Second)
			r.wantReads(c.name+": idle T-1 s again after a use", tok)
			r.clk.Advance(c.idle)
			r.wantForm(c.name+": a use after idle T", r.do("GET", systemsPath, "", bearing(tok)), c.rules.Unauthorized)
			other, _ := r.login(admin)
			r.wantForm(c.name+": a GET of the expired session", r.do("GET", loc, "", bearing(other)), c.rules.NotFound)
			if members, _ := r.listed(bearing(other)); slices.Contains(members, loc) {
				t.Errorf("%s: the collection still lists the expired session", c.name)
			}
		}
	})
	t.Run("asking whether a request is relayed neither uses its session nor outlives it", func(t *testing.T) {
		r, _ := spied(t, rulesA, "seed-relays-idle", relayedPath)
		tok, _ := r.login(admin)
		asked := func() bool {
			return r.sim.Relays(&controller.Request{Method: "GET", Path: relayedPath, Header: []wire.Header{bearing(tok)}})
		}
		r.clk.Advance(420*time.Second - time.Second) // spied captures a SessionTimeout of 420 s
		if !asked() {
			t.Fatal("a live session's request is not relayed")
		}
		r.clk.Advance(time.Second)
		if asked() {
			t.Error("an idle session's request is relayed")
		}
		r.wantForm("a use after the asks", r.do("GET", systemsPath, "", bearing(tok)), rulesA.Unauthorized)
	})
	t.Run("a captured SessionTimeout that is not a usable count of seconds gives way to the family's", func(t *testing.T) {
		service := func(status int, body string) *controller.Resource {
			return &controller.Resource{Status: status, Body: []byte(body)}
		}
		wrap := func(v string) string { return `{"@odata.id":"/redfish/v1/SessionService","SessionTimeout":` + v + `}` }
		for name, svc := range map[string]*controller.Resource{
			"none captured":      nil,
			"zero":               service(200, wrap("0")),
			"fractional":         service(200, wrap("45.5")),
			"a string":           service(200, wrap(`"45"`)),
			"past a duration":    service(200, wrap("9223372037")),
			"a failed answer":    service(500, wrap("45")),
			"an oversized body":  service(200, wrap("45")[:len(wrap("45"))-1]+`,"Pad":"`+strings.Repeat("x", 1<<20)+`"}`),
			"a repeated member":  service(200, `{"SessionTimeout":45,"SessionTimeout":45}`),
			"a nested timeout":   service(200, `{"Oem":{"SessionTimeout":45}}`),
			"a name twice below": service(200, `{"SessionTimeout":45,"Oem":{"X":1,"X":2}}`),
			"another case":       service(200, `{"sessiontimeout":45}`),
			"trailing garbage":   service(200, wrap("45")+"x"),
		} {
			r := rigged(t, rulesB, treeWithService(svc), "seed-hostile-timeout")
			tok, _ := r.login(admin)
			r.clk.Advance(rulesB.Timeout - time.Second)
			r.wantReads(name+": idle at the family's T-1 s", tok)
			r.clk.Advance(rulesB.Timeout)
			r.wantForm(name+": idle at the family's T", r.do("GET", systemsPath, "", bearing(tok)), rulesB.Unauthorized)
		}
	})
	t.Run("a captured SessionTimeout in a well-formed body is used", func(t *testing.T) {
		r := rigged(t, rulesB, treeWithService(&controller.Resource{Status: 200,
			Body: []byte(" {\"Name\":\"x\", \"SessionTimeout\" : 75 }\n")}), "seed-good-timeout")
		tok, _ := r.login(admin)
		r.clk.Advance(74 * time.Second)
		r.wantReads("idle 74 s", tok)
		r.clk.Advance(75 * time.Second)
		r.wantForm("idle 75 s", r.do("GET", systemsPath, "", bearing(tok)), rulesB.Unauthorized)
	})
	t.Run("with no SessionTimeout captured, the family's timeout applies", func(t *testing.T) {
		for _, rules := range []sessionRules{rulesA, rulesB} {
			r := rigged(t, rules, treeWith(-1), "seed-family")
			tok, _ := r.login(admin)
			r.clk.Advance(rules.Timeout - time.Second)
			r.wantReads(fmt.Sprintf("family %v: idle T-1 s", rules.Timeout), tok)
			r.clk.Advance(rules.Timeout)
			r.wantForm(fmt.Sprintf("family %v: idle T", rules.Timeout), r.do("GET", systemsPath, "", bearing(tok)),
				rules.Unauthorized)
		}
	})
	t.Run("only a use of the session itself refreshes it, whatever the answer", func(t *testing.T) {
		r := rigged(t, rulesB, treeWith(45), "seed-refresh")
		tok, _ := r.login(admin)
		other, _ := r.login(viewer)
		r.clk.Advance(30 * time.Second)
		r.do("GET", systemsPath, "", basicFor(admin))
		r.wantReads("another user's session at 30 s", other)
		r.clk.Advance(15 * time.Second)
		r.wantForm("a session whose user read only by Basic while others read", r.do("GET", systemsPath, "",
			bearing(tok)), rulesB.Unauthorized)
		mine, mineLoc := r.login(admin)
		r.wantForm("a ReadOnly logout of an admin's session", r.do("DELETE", mineLoc, "", bearing(other)),
			rulesB.Forbidden)
		r.clk.Advance(30 * time.Second)
		if got := r.do("GET", "/redfish/v1/NoSuchThing", "", bearing(mine)); got.Status != 404 {
			t.Fatalf("an authenticated GET of an unknown path = %d, want 404", got.Status)
		}
		r.wantReads("a session refreshed 30 s ago by a forbidden answer, 45 s after its last read", other)
		r.clk.Advance(30 * time.Second)
		r.wantReads("a session refreshed by a not-found answer", mine)
	})
	t.Run("a session gone idle is not found by a reader with Basic credentials", func(t *testing.T) {
		r := rigged(t, rulesA, treeWith(45), "seed-basic-expiry")
		_, loc := r.login(viewer)
		r.clk.Advance(44 * time.Second)
		if got := r.do("GET", loc, "", basicFor(admin)); got.Status != 200 {
			t.Errorf("GET of a session idle 44 s with Basic = %d, want 200", got.Status)
		}
		r.clk.Advance(time.Second)
		r.wantForm("GET of a session idle 45 s with Basic", r.do("GET", loc, "", basicFor(admin)), rulesA.NotFound)
		r.wantForm("DELETE of a session idle 45 s with Basic", r.do("DELETE", loc, "", basicFor(admin)), rulesA.NotFound)
	})
	t.Run("an override replaces the captured timeout for sessions old and new", func(t *testing.T) {
		r := rigged(t, rulesB, treeWith(420), "seed-override")
		old, _ := r.login(admin)
		if err := r.sim.SetTimeout(30 * time.Second); err != nil {
			t.Fatalf("SetTimeout(30s) = %v", err)
		}
		fresh, _ := r.login(admin)
		r.clk.Advance(29 * time.Second)
		r.wantReads("the old session at 29 s", old)
		r.wantReads("the new session at 29 s", fresh)
		r.clk.Advance(30 * time.Second)
		for name, tok := range map[string]string{"old": old, "new": fresh} {
			r.wantForm("the "+name+" session after 30 s idle", r.do("GET", systemsPath, "", bearing(tok)), rulesB.Unauthorized)
		}
	})
	t.Run("an override that is not a positive duration is refused and changes nothing", func(t *testing.T) {
		r := rigged(t, rulesB, treeWith(45), "seed-override-bad")
		tok, _ := r.login(admin)
		for _, d := range []time.Duration{0, -time.Second, time.Nanosecond - time.Second} {
			if err := r.sim.SetTimeout(d); err == nil {
				t.Errorf("SetTimeout(%v) succeeded", d)
			}
		}
		r.clk.Advance(44 * time.Second)
		r.wantReads("after refused overrides, at 44 s", tok)
		r.clk.Advance(45 * time.Second)
		r.wantForm("after refused overrides, at 45 s idle", r.do("GET", systemsPath, "", bearing(tok)), rulesB.Unauthorized)
	})
}

func TestSessionChurn(t *testing.T) {
	t.Run("T-REPLAY-071", func(t *testing.T) {
		const idle, step = 40 * time.Second, 15 * time.Second // at most three live at a cap of four
		rules := rulesA
		rules.Cap = 4
		r := rigged(t, rules, treeWith(int(idle/time.Second)), "seed-071")
		type made struct {
			location string
			at       time.Time
		}
		var all []made
		gone := map[string]bool{}
		for i := range 60 {
			tok, loc := r.login(admin)
			r.wantReads(fmt.Sprintf("step %d", i), tok)
			now := r.clk.Now()
			all = append(all, made{loc, now})
			var live []string
			for _, m := range all {
				if now.Sub(m.at) < idle {
					live = append(live, m.location)
				} else if !gone[m.location] {
					gone[m.location] = true
					r.wantForm(fmt.Sprintf("step %d: GET of a session gone idle", i), r.do("GET", m.location, "",
						bearing(tok)), rules.NotFound)
				}
			}
			if members, count := r.listed(bearing(tok)); !reflect.DeepEqual(members, live) || count != len(live) {
				t.Fatalf("step %d: the collection lists %q (count %d), want %q", i, members, count, live)
			}
			r.clk.Advance(step)
		}
		if len(gone) < 50 {
			t.Errorf("only %d sessions expired over the run, want the churn to have expired nearly all", len(gone))
		}
	})
	t.Run("ids and tokens are never reused, through logout and expiry", func(t *testing.T) {
		r := rigged(t, rulesA, treeWith(45), "seed-ids")
		seen := map[string]bool{}
		for i := range 200 {
			tok, loc := r.login(admin)
			if seen[loc] || seen[tok] {
				t.Fatalf("create %d reused the Location %s or its token", i, loc)
			}
			seen[loc], seen[tok] = true, true
			if i%2 == 0 {
				r.do("DELETE", loc, "", bearing(tok))
			} else {
				r.clk.Advance(45 * time.Second)
			}
		}
	})
}

// script runs the same session script on a fresh controller seeded with seed and returns a digest of every answer
// a client saw, with the time it saw it.
func script(t *testing.T, seed string) (saw []string, refusals int) {
	t.Helper()
	r := rigged(t, rulesA, treeWith(45), seed)
	note := func(a controller.Answer) {
		if isForm(a, rulesA.Refused) {
			refusals++
		}
		sum := sha256.Sum256(fmt.Appendf(nil, "%d %q %q", a.Status, a.Header, a.Body))
		saw = append(saw, fmt.Sprintf("%v %x", r.clk.Now().Sub(epoch), sum))
	}
	var tokens, locations []string
	for range 4 {
		a := r.do("POST", sessionsPath, loginBody(admin))
		note(a)
		if a.Status == 201 {
			tokens, locations = append(tokens, valueOf(a, "X-Auth-Token")), append(locations, valueOf(a, "Location"))
		}
		r.clk.Advance(7 * time.Second)
	}
	if len(locations) == 0 {
		t.Fatal("no create in the script succeeded")
	}
	note(r.do("DELETE", locations[0], "", bearing(tokens[0])))
	note(r.do("GET", locations[1], "", bearing(tokens[1])))
	for range 3 {
		note(r.do("POST", sessionsPath, loginBody(viewer)))
		r.clk.Advance(20 * time.Second)
	}
	r.clk.Advance(45 * time.Second)
	for range 4 {
		note(r.do("POST", sessionsPath, loginBody(admin2)))
	}
	note(r.do("GET", sessionsPath, "", basicFor(admin2)))
	return saw, refusals
}

func TestSessionDeterminism(t *testing.T) {
	t.Run("T-REPLAY-072", func(t *testing.T) {
		first, refusals := script(t, "seed-072")
		second, _ := script(t, "seed-072")
		if !reflect.DeepEqual(first, second) {
			t.Errorf("the same script and seed gave\n%q\nthen\n%q", first, second)
		}
		if refusals != 3 || len(first) != 14 {
			t.Errorf("the script saw %d refusals in %d answers, want 3 in 14", refusals, len(first))
		}
	})
	t.Run("another seed gives other tokens", func(t *testing.T) {
		tokens := func(seed string) []string {
			r := rigged(t, rulesB, treeWith(420), seed)
			var out []string
			for range rulesB.Cap {
				tok, _ := r.login(admin)
				out = append(out, tok)
			}
			return out
		}
		a, b := tokens("seed-one"), tokens("seed-two")
		for _, tok := range a {
			if slices.Contains(b, tok) {
				t.Errorf("token %q came from both seeds", tok)
			}
		}
	})
	t.Run("an unset seed is drawn afresh, never a fixed default", func(t *testing.T) {
		a, _ := rigged(t, rulesB, treeWith(420), "").login(admin)
		b, _ := rigged(t, rulesB, treeWith(420), "").login(admin)
		if a == b {
			t.Errorf("two controllers with no seed issued the same first token %q", a)
		}
	})
}

func TestSessionTokens(t *testing.T) {
	t.Run("tokens are distinct, printable, unpadded and not the session id", func(t *testing.T) {
		rules := rulesB
		rules.Cap = 2000
		r := rigged(t, rules, treeWith(420), "seed-tokens")
		seen := map[string]bool{}
		for range 2000 {
			tok, loc := r.login(admin)
			id := loc[strings.LastIndex(loc, "/")+1:]
			if seen[tok] || tok == id || strings.TrimSpace(tok) != tok || len(tok) > 1024 {
				t.Fatalf("token %q for session %q: repeated, the id itself, padded or too long", tok, id)
			}
			for _, c := range tok {
				if c <= ' ' || c > '~' {
					t.Fatalf("token %q holds a character a header cannot carry plainly", tok)
				}
			}
			seen[tok] = true
		}
	})
	t.Run("a guessed token is refused, and the real one still works", func(t *testing.T) {
		r := rigged(t, rulesA, treeWith(420), "seed-guess")
		tok, loc := r.login(admin)
		flip := []byte(tok)
		flip[len(flip)-1] ^= 1
		guesses := []string{"", " ", tok[:len(tok)-1], tok + "0", string(flip), strings.ToUpper(tok), strings.ToLower(tok),
			" " + tok, tok + " ", loc, loc[strings.LastIndex(loc, "/")+1:], "Bearer " + tok, tok + "\x00",
			strings.Repeat(tok, 40)}
		for i := range 2000 {
			guesses = append(guesses, fmt.Sprintf("%0*x", len(tok), i*7919))
		}
		for _, g := range guesses {
			if g == tok {
				continue
			}
			if got := r.do("GET", systemsPath, "", bearing(g)); !isForm(got, rulesA.Unauthorized) {
				t.Fatalf("the guess %q = %d %q, want the unauthorised form", g, got.Status, got.Body)
			}
		}
		r.wantReads("after the guesses", tok)
	})
	t.Run("repeated or mixed credentials are refused, in any header case and order", func(t *testing.T) {
		r := rigged(t, rulesA, treeWith(420), "seed-mixed")
		tok, _ := r.login(admin)
		named := func(name string, h wire.Header) wire.Header { h.Name = name; return h }
		for what, hs := range map[string][]wire.Header{
			"two tokens, the right one last":   {bearing("wrong"), bearing(tok)},
			"the same token twice":             {bearing(tok), named("x-auth-token", bearing(tok))},
			"two Basic headers, good last":     {basicFor(viewer), named("authorization", basicFor(admin))},
			"a token and Basic":                {bearing(tok), basicFor(admin)},
			"a bad token beside good Basic":    {basicFor(admin), bearing("wrong")},
			"good Basic beside an empty token": {basicFor(admin), bearing("")},
		} {
			r.wantForm(what, r.do("GET", systemsPath, "", hs...), rulesA.Unauthorized)
		}
		r.wantReads("after the mixed credentials", tok)
		if got := r.do("GET", systemsPath, "", named("x-auth-token", bearing(tok))); got.Status != 200 {
			t.Errorf("one token under a lower-case name = %d, want 200", got.Status)
		}
	})
}

func TestBasicAuth(t *testing.T) {
	t.Run("Basic credentials read, whatever the scheme's case", func(t *testing.T) {
		r := rigged(t, rulesA, treeWith(420), "seed-basic")
		good := basicFor(admin)
		for _, scheme := range []string{"Basic", "basic", "BASIC"} {
			h := good
			h.Value = scheme + good.Value[len("Basic"):]
			wantStatus(t, r.do("GET", systemsPath, "", h), 200, "scheme %q: GET", scheme)
		}
	})
	t.Run("Basic credentials that are malformed, wrong or oversized get the unauthorised form", func(t *testing.T) {
		r := rigged(t, rulesA, treeWith(420), "seed-basic")
		up := admin.UserName + ":" + admin.Password
		for name, v := range map[string]string{
			"not base64":              "Basic !!!!",
			"a wrong password":        "Basic " + b64(up+"x"),
			"a password prefix":       "Basic " + b64(up[:len(up)-1]),
			"another's password":      "Basic " + b64(admin.UserName+":"+viewer.Password),
			"the user in upper case":  "Basic " + b64(strings.ToUpper(admin.UserName)+":"+admin.Password),
			"oversized":               "Basic " + b64(admin.UserName+":"+strings.Repeat("p", 45<<10)),
			"a session token instead": "Basic " + b64("token:"+admin.Password),
		} {
			if got := r.do("GET", systemsPath, "", wireAuth(v)); !isForm(got, rulesA.Unauthorized) {
				t.Errorf("%s: GET = %d %q, want the unauthorised form", name, got.Status, got.Body)
			}
		}
		if got := r.do("GET", systemsPath, "", basicFor(admin)); got.Status != 200 {
			t.Errorf("after the refusals, good Basic credentials = %d, want 200", got.Status)
		}
	})
	t.Run("without credentials only the open paths are answered", func(t *testing.T) {
		r := rigged(t, rulesA, treeWith(420), "seed-open")
		for _, p := range []string{"/redfish", "/redfish/v1", "/redfish/v1/", "/redfish/v1/$metadata", "/redfish/v1/odata"} {
			if got := r.do("GET", p, ""); isForm(got, rulesA.Unauthorized) {
				t.Errorf("GET %s with no credentials got the unauthorised form, want it answered", p)
			}
		}
		if got := r.do("GET", "/redfish/v1", ""); got.Status != 200 {
			t.Errorf("GET of the captured service root with no credentials = %d, want 200", got.Status)
		}
		for _, p := range []string{systemsPath, sessionsPath, sessionsPath + "/", "/redfish/v1/NoSuchThing",
			sessionsPath + "/no-such-session", sessionsPath + "/SYNTHSESSION01", "/redfish/v1/SessionService",
			"/redfish/v1//", "/redfish/v2", "/Redfish/v1", ""} {
			r.wantForm("GET "+p+" with no credentials", r.do("GET", p, ""), rulesA.Unauthorized)
		}
		r.wantForm("DELETE of an unknown session with no credentials", r.do("DELETE", sessionsPath+"/no-such-session", ""),
			rulesA.Unauthorized)
		for _, p := range []string{sessionsPath, sessionsPath + "/"} {
			wantStatus(t, r.do("POST", p, loginBody(viewer)), 201, "POST %s with no credentials", p)
		}
	})
}

// secretFree fails if any body a client can read holds a live token or a password.
func (r *rig) secretFree(what string, a controller.Answer, secrets ...string) {
	r.t.Helper()
	for _, s := range secrets {
		if strings.Contains(string(a.Body), s) {
			r.t.Errorf("%s: the body holds a credential", what)
		}
	}
}

func TestLogin(t *testing.T) {
	t.Run("a create answers 201 with a token and a member path as its Location", func(t *testing.T) {
		r := rigged(t, rulesB, treeWith(420), "seed-login")
		for _, a := range []controller.Account{viewer, admin2} {
			got := r.do("POST", sessionsPath, loginBody(a))
			loc, tok := valueOf(got, "Location"), valueOf(got, "X-Auth-Token")
			if got.Status != 201 || tok == "" || !strings.HasPrefix(loc, sessionsPath+"/") ||
				strings.Contains(loc[len(sessionsPath)+1:], "/") {
				t.Fatalf("create = %d Location %q token %q, want 201, a token and a member of %s", got.Status, loc, tok,
					sessionsPath)
			}
			var body struct {
				ODataID  string `json:"@odata.id"`
				ID       string `json:"Id"`
				UserName string
			}
			if err := json.Unmarshal(got.Body, &body); err != nil || body.ODataID != loc || body.UserName != a.UserName ||
				loc != sessionsPath+"/"+body.ID {
				t.Errorf("create body %q (%v), want the session at %s for %s", got.Body, err, loc, a.UserName)
			}
			member := r.do("GET", loc, "", bearing(tok))
			if member.Status != 200 || !strings.Contains(string(member.Body), `"`+body.ID+`"`) ||
				!strings.Contains(string(member.Body), `"`+a.UserName+`"`) {
				t.Errorf("GET %s = %d %q, want the session of %s", loc, member.Status, member.Body, a.UserName)
			}
		}
	})
	t.Run("no session body holds a live token or a password, to its owner or another", func(t *testing.T) {
		r := rigged(t, rulesB, treeWith(420), "seed-secrets")
		created := r.do("POST", sessionsPath, loginBody(admin))
		tok, loc := valueOf(created, "X-Auth-Token"), valueOf(created, "Location")
		other, _ := r.login(admin2)
		secrets := []string{tok, other, admin.Password, admin2.Password}
		r.secretFree("the create", created, secrets...)
		for name, reader := range map[string]string{"the owner": tok, "another user": other} {
			r.secretFree(name+" reading the member", r.do("GET", loc, "", bearing(reader)), secrets...)
			r.secretFree(name+" reading the collection", r.do("GET", sessionsPath, "", bearing(reader)), secrets...)
		}
		if tok == "" {
			t.Error("no session was made")
		}
	})
	t.Run("a create chooses its own token and id, whatever the client sends", func(t *testing.T) {
		r := rigged(t, rulesB, treeWith(420), "seed-chosen")
		body := `{"UserName":"` + admin.UserName + `","Password":"` + admin.Password + `","Id":"mine","Token":"chosen-tok"}`
		got := r.do("POST", sessionsPath, body, bearing("client-tok"))
		loc, tok := valueOf(got, "Location"), valueOf(got, "X-Auth-Token")
		if got.Status != 201 || tok == "" || tok == "client-tok" || tok == "chosen-tok" || strings.HasSuffix(loc, "/mine") {
			t.Fatalf("create with chosen values = %d Location %q token %q, want 201 with its own", got.Status, loc, tok)
		}
		for _, chosen := range []string{"client-tok", "chosen-tok"} {
			r.wantForm("a read with the token the client chose", r.do("GET", systemsPath, "", bearing(chosen)),
				rulesB.Unauthorized)
		}
		r.wantReads("the issued token", tok)
	})
	t.Run("a body that is not a login gets the malformed form, and creates nothing", func(t *testing.T) {
		r := rigged(t, rulesB, treeWith(420), "seed-login")
		r.login(viewer)
		for name, body := range map[string]string{
			"truncated":           `{"UserName":"` + admin.UserName + `","Password":"`,
			"an empty user":       `{"UserName":"","Password":"` + admin.Password + `"}`,
			"an unknown member":   `{"UserName":"` + admin.UserName + `","Password":"` + admin.Password + `","Oem":{}}`,
			"padded past the cap": loginBody(admin) + strings.Repeat(" ", 1<<20),
		} {
			if got := r.do("POST", sessionsPath, body); !isForm(got, rulesB.Malformed) {
				t.Errorf("%s: create = %d %q, want the malformed form", name, got.Status, got.Body)
			}
		}
		if _, count := r.listed(basicFor(admin)); count != 1 {
			t.Errorf("after the malformed creates the table holds %d sessions, want the one made before", count)
		}
	})
}

func b64(s string) string { return basicRaw(s).Value[len("Basic "):] }

func wireAuth(v string) wire.Header { return wire.Header{Name: "Authorization", Value: v} }

func TestLogout(t *testing.T) {
	t.Run("a session can be logged out by its own user or an administrator, by nobody else", func(t *testing.T) {
		r := rigged(t, rulesB, treeWith(420), "seed-logout")
		victim, victimLoc := r.login(admin)
		mine, _ := r.login(viewer)
		for name, h := range map[string][]wire.Header{
			"no credentials":                nil,
			"an invalid token":              {bearing(victim + "0")},
			"wrong Basic":                   {basicRaw(admin.UserName + ":nope")},
			"the session's path as token":   {bearing(victimLoc)},
			"a token and Basic together":    {bearing(mine), basicFor(admin)},
			"two tokens, the victim's last": {bearing(mine), bearing(victim)},
		} {
			r.wantForm("a logout of another's session with "+name, r.do("DELETE", victimLoc, "", h...), rulesB.Unauthorized)
		}
		r.wantForm("a ReadOnly account's token logging out another's session", r.do("DELETE", victimLoc, "", bearing(mine)),
			rulesB.Forbidden)
		r.wantForm("a ReadOnly account's Basic logging out another's session", r.do("DELETE", victimLoc, "",
			basicFor(viewer)), rulesB.Forbidden)
		r.wantForm("a logout of a session that never was", r.do("DELETE", sessionsPath+"/no-such-session", "",
			bearing(mine)), rulesB.NotFound)
		r.wantReads("the victim, after every refused logout", victim)
		for _, how := range []string{"its own token", "its user's Basic", "another session of its user"} {
			own, loc := r.login(viewer)
			h := map[string]wire.Header{"its own token": bearing(own), "its user's Basic": basicFor(viewer),
				"another session of its user": bearing(mine)}[how]
			if got := r.do("DELETE", loc, "", h); !twoXX(got.Status) {
				t.Errorf("a ReadOnly account's session logged out by %s = %d, want 2xx", how, got.Status)
			}
			r.wantForm("the session logged out by "+how, r.do("GET", systemsPath, "", bearing(own)), rulesB.Unauthorized)
		}
		if got := r.do("DELETE", victimLoc, "", basicFor(admin2)); !twoXX(got.Status) {
			t.Errorf("another administrator logging out the session = %d, want 2xx", got.Status)
		}
		r.wantForm("the victim after an administrator's logout", r.do("GET", systemsPath, "", bearing(victim)),
			rulesB.Unauthorized)
	})
	t.Run("the captured dead session is not found, to read or to log out", func(t *testing.T) {
		r := rigged(t, rulesB, treeWith(420), "seed-dead")
		tok, _ := r.login(admin)
		dead := sessionsPath + "/SYNTHSESSION01"
		r.wantForm("GET of the captured session", r.do("GET", dead, "", bearing(tok)), rulesB.NotFound)
		r.wantForm("DELETE of the captured session", r.do("DELETE", dead, "", bearing(tok)), rulesB.NotFound)
	})
}

// The session table counts the sessions live now: one per login, less those logged out and those past their timeout.
func TestSessionCount(t *testing.T) {
	const timeout = 300
	r := rigged(t, rulesA, treeWith(timeout), "seed-count")
	count := func(want int, what string) {
		t.Helper()
		if got := r.sim.Sessions(); got != want {
			t.Errorf("%s: %d sessions, want %d", what, got, want)
		}
	}
	count(0, "before any login")
	token, location := r.login(admin)
	r.login(admin)
	count(2, "after two logins")
	if got := r.do("DELETE", location, "", bearing(token)); !twoXX(got.Status) {
		t.Fatalf("logout = %d", got.Status)
	}
	count(1, "after one logout")
	r.clk.Advance(timeout*time.Second + time.Second)
	count(0, "past the timeout")
}
