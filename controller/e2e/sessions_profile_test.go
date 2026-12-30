// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine/null"
)

// sessionsOf is a controller on tree whose sessions are ps, as the profile gives them, and the rig that drives it.
func sessionsOf(t *testing.T, ps profile.Sessions, path string, tree captured) (*rig, error) {
	t.Helper()
	clk := clock.NewDriven(epoch)
	sim, err := controller.New(tree, direct, null.New(clk), clk, controller.WithSessions(controller.Sessions{
		Seed: []byte("seed-profile"), Accounts: []controller.Account{admin, viewer}, Profile: withTimeout(ps, tree),
		UnauthorizedPath: path}))
	if err != nil {
		return nil, err
	}
	return &rig{t: t, sim: sim, clk: clk}, nil
}

// Every field of the profile's sessions reaches the controller: each of the seven answers is the profile's, and so are
// the cap, the session's type and name, the token's form and the collection.
func TestSessionsFromProfile(t *testing.T) {
	answers := map[string]struct {
		set  func(*profile.Sessions, profile.Value[profile.Answer])
		call func(*rig) controller.Answer
		want profile.Value[profile.Answer]
	}{
		"unauthorized": {func(p *profile.Sessions, a profile.Value[profile.Answer]) { p.Unauthorized = a },
			func(r *rig) controller.Answer { return r.do("GET", systemsPath, "") }, answerFor(401, "u")},
		"login refused": {func(p *profile.Sessions, a profile.Value[profile.Answer]) { p.LoginRefused = a },
			func(r *rig) controller.Answer {
				return r.do("POST", sessionsPath, loginBody(controller.Account{UserName: admin.UserName, Password: "nope"}))
			}, answerFor(402, "l")},
		"full": {func(p *profile.Sessions, a profile.Value[profile.Answer]) { p.Full = a },
			func(r *rig) controller.Answer {
				r.login(admin)
				r.login(viewer)
				return r.do("POST", sessionsPath, loginBody(admin))
			},
			answerFor(507, "r")},
		"not found": {func(p *profile.Sessions, a profile.Value[profile.Answer]) { p.NotFound = a },
			func(r *rig) controller.Answer {
				tok, _ := r.login(admin)
				return r.do("GET", sessionsPath+"/no-such-session", "", bearing(tok))
			}, answerFor(410, "n")},
		"malformed": {func(p *profile.Sessions, a profile.Value[profile.Answer]) { p.Malformed = a },
			func(r *rig) controller.Answer { return r.do("POST", sessionsPath, `{`) }, answerFor(422, "m")},
		"forbidden": {func(p *profile.Sessions, a profile.Value[profile.Answer]) { p.Forbidden = a },
			func(r *rig) controller.Answer {
				_, loc := r.login(admin)
				tok, _ := r.login(viewer)
				return r.do("DELETE", loc, "", bearing(tok))
			}, answerFor(451, "f")},
		"logout": {func(p *profile.Sessions, a profile.Value[profile.Answer]) { p.Logout = a },
			func(r *rig) controller.Answer {
				tok, loc := r.login(admin)
				return r.do("DELETE", loc, "", bearing(tok))
			}, answerFor(202, "o")},
	}
	base := profileOf(rulesA)
	base.Cap.V = 2
	for name, c := range answers {
		t.Run(name+" is the profile's", func(t *testing.T) {
			ps := base
			c.set(&ps, c.want)
			r, err := sessionsOf(t, ps, "", treeWith(420))
			if err != nil {
				t.Fatal(err)
			}
			got, want := c.call(r), answerOf(c.want)
			if name == "logout" {
				// A success carries the node's Date, which no profile gives.
				got.Header = slices.DeleteFunc(got.Header, func(h wire.Header) bool { return h.Name == "Date" })
			}
			r.wantForm(name, got, want)
		})
	}
	t.Run("the cap, the session's names, the token's form and the collection are the profile's", func(t *testing.T) {
		ps := profileOf(rulesB)
		ps.Cap.V = 1
		ps.Session.V = profile.Named{Type: "#Session.v1_9_9.Session", Name: "Profile Session"}
		ps.Token.V = profile.Token{Alphabet: "abcdef", Length: 64}
		ps.Collection.V = `{"Name":"Profile Sessions"}`
		tree := treeWith(420)
		delete(tree, sessionsPath)
		r, err := sessionsOf(t, ps, "", tree)
		if err != nil {
			t.Fatal(err)
		}
		tok, loc := r.login(admin)
		if len(tok) != 64 || strings.Trim(tok, "abcdef") != "" {
			t.Errorf("the token %q is not 64 of a to f", tok)
		}
		if got := r.do("GET", loc, "", bearing(tok)); !strings.Contains(string(got.Body), `"#Session.v1_9_9.Session"`) ||
			!strings.Contains(string(got.Body), `"Profile Session"`) {
			t.Errorf("the session = %s, want the profile's type and name", got.Body)
		}
		if got := r.do("GET", sessionsPath, "", bearing(tok)); !strings.Contains(string(got.Body), `"Profile Sessions"`) {
			t.Errorf("the collection = %s, want the profile's", got.Body)
		}
		r.wantForm("a second session past the cap", r.do("POST", sessionsPath, loginBody(admin)), answerOf(ps.Full))
	})
	t.Run("the unauthorised body is cut at its path", func(t *testing.T) {
		const target = "/redfish/v1/Systems"
		ps := profileOf(rulesA)
		ps.Unauthorized.V.Body = `{"at":"` + target + `","also":"` + target + `/x"}`
		r, err := sessionsOf(t, ps, target, treeWith(420))
		if err != nil {
			t.Fatal(err)
		}
		if got := r.do("GET", "/redfish/v1/Chassis", ""); string(got.Body) != `{"at":"/redfish/v1/Chassis","also":"`+
			target+`/x"}` {
			t.Errorf("GET of another path = %s, want its own path where the body named the target", got.Body)
		}
	})
}

// answerFor is an answer of status, and a header and a body that tell it from the others.
func answerFor(status int, body string) profile.Value[profile.Answer] {
	return profile.Value[profile.Answer]{V: profile.Answer{Status: status, Body: `{"form":"` + body + `"}`,
		Headers: [][]string{{"X-Form", body}}}, From: profile.Manual}
}

// A profile the controller cannot run is refused, each fault alone, where the same profile otherwise builds.
func TestSessionsProfileRefused(t *testing.T) {
	good := profileOf(rulesA)
	if _, err := sessionsOf(t, good, "", treeWith(-1)); err != nil {
		t.Fatalf("New with a good profile = %v", err)
	}
	for name, edit := range map[string]func(*profile.Sessions){
		"a zero cap":            func(p *profile.Sessions) { p.Cap.V = 0 },
		"a zero timeout":        func(p *profile.Sessions) { p.Timeout.V = 0 },
		"a 2xx unauthorised":    func(p *profile.Sessions) { p.Unauthorized.V.Status = 200 },
		"a logout that fails":   func(p *profile.Sessions) { p.Logout.V.Status = 404 },
		"a token with no chars": func(p *profile.Sessions) { p.Token.V.Alphabet = "" },
		"no session type":       func(p *profile.Sessions) { p.Session.V.Type = "" },
		"no collection":         func(p *profile.Sessions) { p.Collection.V = "" },
		"a negative timeout":    func(p *profile.Sessions) { p.Timeout.V = -time.Hour },
	} {
		ps := good
		edit(&ps)
		if r, err := sessionsOf(t, ps, "", treeWith(-1)); err == nil || r != nil {
			t.Errorf("New with %s = %v, want a refusal", name, err)
		}
	}
}

// withTimeout is ps with the timeout the capture gives, where it gives one.
func withTimeout(ps profile.Sessions, tree captured) profile.Sessions {
	if d, ok := controller.CapturedTimeout(tree); ok {
		ps.Timeout = profile.Value[time.Duration]{V: d, From: profile.Capture}
	}
	return ps
}
