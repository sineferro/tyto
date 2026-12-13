// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/credential"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/testing/stubbmc"
)

// TestResumeRecallsSecrets pins that a resume knows the tokens of the runs before it, which no file holds, and
// scrubs them wherever it meets them: in a body, a link and a line's URL; and that it deletes a session an earlier
// run left whose path holds a token, which the journal knows by digest alone. A token or a session path that holds
// the password is kept by no digest.
func TestResumeRecallsSecrets(t *testing.T) {
	t.Run("an earlier run's token, in a body, a link and a URL", inBubble(func(t *testing.T) {
		const first, echo = "stub-session-token-1", "/redfish/v1/Echo" // the stub's first session's
		b := serveMockup(t, func(sc *stubbmc.Script) {
			sc.Rules = append(sc.Rules, at("/redfish/v1/", rootLinking(echo)),
				at(echo, `{"@odata.id":"`+echo+`","Description":"`+first+`","Next":`+odata(echo+"/"+first)+`}`),
				at(echo+"/"+first, odata(echo+"/"+first)),
				jsonAnswer("GET", "/redfish/v1/Registries", 0, `{"@odata.id":"/redfish/v1/Registries","Members":[]}`))
		})
		dir := killRun(t, killable(t, b), "journal", 3)
		holdsNone(t, "the killed run", dir, forms(first))
		n := len(b.Log())
		clean(t, resumeIn(t, b, dir, nil))
		if !slices.ContainsFunc(b.Log()[n:], func(e stubbmc.Entry) bool { return e.Target == echo+"/"+first }) {
			t.Fatalf("the resume sent %v, not the link holding the token", targets(b.Log()[n:]))
		}
		holdsNone(t, "the resumed capture", dir, forms(first))
	}))
	t.Run("an earlier run's token, in a body before it is met whole there, read as it comes or held", func(t *testing.T) {
		const first, echo = "stub-session-token-1", "/redfish/v1/Echo"
		// The root is held on a resume until its session is known; the echo is written as it comes. Each holds the
		// token in its turn, so neither is scrubbed of it for the other's sake.
		plain := `{"@odata.id":"` + echo + `"}`
		for name, bodies := range map[string][2]string{
			"held": {strings.TrimSuffix(rootLinking(echo), "}") + `,"D":"x` + first + `","T":"` + first + `"}`, plain},
			"as it comes": {rootLinking(echo), `{"@odata.id":"` + echo + `","Next":` + odata(echo+"/"+first) +
				`,"Description":"` + first + `"}`},
		} {
			t.Run(name, inBubble(func(t *testing.T) {
				b := serveMockup(t, func(sc *stubbmc.Script) {
					sc.Rules = append(sc.Rules, at("/redfish/v1/", bodies[0]), at(echo, bodies[1]),
						at(echo+"/"+first, odata(echo+"/"+first)),
						jsonAnswer("GET", "/redfish/v1/Registries", 0, `{"@odata.id":"/redfish/v1/Registries","Members":[]}`))
				})
				dir := killRun(t, killable(t, b), "journal", 3)
				clean(t, resumeIn(t, b, dir, nil))
				holdsNone(t, "the resumed capture", dir, forms(first))
			}))
		}
		t.Run("killed between the two readings, resumed", inBubble(func(t *testing.T) {
			resumed := func() (*bmc, *capture.Run) {
				b := serveMockup(t, func(sc *stubbmc.Script) {
					sc.Rules = append(sc.Rules, at("/redfish/v1/", rootLinking(echo)), at(echo, `{"@odata.id":"`+echo+
						`","Next":`+odata(echo+"/"+first)+`,"Description":"`+first+`"}`),
						at(echo+"/"+first, odata(echo+"/"+first)),
						jsonAnswer("GET", "/redfish/v1/Registries", 0, `{"@odata.id":"/redfish/v1/Registries","Members":[]}`))
				})
				return b, resumeRun(t, b, killRun(t, killable(t, b), "journal", 3))
			}
			_, r := resumed()
			again := 0
			watchRun(t, r, func(event string, seq int) {
				if event == "again" && again == 0 {
					again = seq
				}
			})
			if again == 0 {
				t.Fatal("no body was read again")
			}
			b, r := resumed()
			killed := killRun(t, r, "again", again)
			if data, _ := os.ReadFile(filepath.Join(killed, "bodies", strconv.Itoa(again)+".json")); !strings.Contains(
				string(data), first) {
				t.Fatal("the kill left no first reading holding the token")
			}
			clean(t, resumeIn(t, b, killed, nil))
			holdsNone(t, "the capture resumed after the kill", killed, forms(first))
		}))
	})
	t.Run("an earlier run's token, in a body cut at --max-body within it, before it is met whole", func(t *testing.T) {
		const first, echo = "stub-session-token-1", "/redfish/v1/Echo"
		// The password's echoes take the body past the cap as written though not as read.
		body := `{"@odata.id":"` + echo + `","P":"` + strings.Repeat(password+",", 100) + `","Next":` +
			odata(echo+"/"+first) + `,"Description":"` + first + `"}`
		want := strings.ReplaceAll(strings.ReplaceAll(body, password, credential.Redaction(len(password))), first,
			credential.Redaction(len(first)))
		within := int64(strings.Index(want, credential.Redaction(len(first))) + 8)
		// The first reading, before the token is met whole, holds the link's token as it came.
		read := int64(len(want) + len(first) - len(credential.Redaction(len(first))))
		for name, max := range map[string]int64{"cut within the token": within, "kept whole": read} {
			t.Run(name, inBubble(func(t *testing.T) {
				b := serveMockup(t, func(sc *stubbmc.Script) {
					sc.Rules = append(sc.Rules, at("/redfish/v1/", rootLinking(echo)), at(echo, body),
						at(echo+"/"+first, odata(echo+"/"+first)),
						jsonAnswer("GET", "/redfish/v1/Registries", 0, `{"@odata.id":"/redfish/v1/Registries","Members":[]}`))
				})
				r := killable(t, b)
				r.Limits.MaxBody = max
				dir := killRun(t, r, "journal", 3)
				clean(t, resumeIn(t, b, dir, nil))
				l := lineFor(t, readOut(t, atrest.Dir{Path: dir}), "GET", echo)
				data, err := os.ReadFile(filepath.Join(dir, l.Body.File))
				if cut := max < read; err != nil || !strings.HasPrefix(want, string(data)) ||
					cut != (l.Error != "") || !cut && string(data) != want || strings.Contains(string(data), first[:2]) {
					t.Errorf("the body kept is %d bytes, line error %q (%v); want the scrubbed body's first %d at most, "+
						"none of the token", len(data), l.Error, err, max)
				}
			}))
		}
	})
	t.Run("an earlier run's token, whole in a header, and then in a URL", inBubble(func(t *testing.T) {
		const first, echo = "stub-session-token-1", "/redfish/v1/Echo"
		b := serveMockup(t, func(sc *stubbmc.Script) {
			sc.Rules = append(sc.Rules, at("/redfish/v1/", rootLinking(echo)),
				answer("GET", echo, 0, http.StatusOK, append(jsonHead(odata(echo)), wire.Header{Name: "X-Echo",
					Value: first}), `{"@odata.id":"`+echo+`","Next":`+odata(echo+"/x"+first)+`}`),
				at(echo+"/x"+first, odata(echo+"/x"+first)),
				jsonAnswer("GET", "/redfish/v1/Registries", 0, `{"@odata.id":"/redfish/v1/Registries","Members":[]}`))
		})
		dir := killRun(t, killable(t, b), "journal", 3)
		clean(t, resumeIn(t, b, dir, nil))
		holdsNone(t, "the resumed capture", dir, forms(first))
	}))
	t.Run("a session left whose path is its token, deleted though each login is a policy stop", inBubble(
		func(t *testing.T) {
			const first, second = "tokFirstRun7f3a0", "tokSecondRun9c20"
			one, two := issuing(first, first), issuing(second, second)
			one[0].Match.Ordinal, two[0].Match.Ordinal = 1, 2
			b := scriptedRoot(t, rootLinking(), one[0], two[0], at(coll, listing(coll, coll+"/"+first, coll+"/"+second)),
				one[2], two[2])
			dir := killRun(t, killable(t, b), "journal", 2) // before the policy stop's logout
			if j := journalOf(t, dir); len(j.HiddenSessions) != 1 || len(j.Secrets) != 1 {
				t.Fatalf("the journal hides %d sessions and knows %d tokens, want 1 and 1", len(j.HiddenSessions),
					len(j.Secrets))
			}
			n := len(b.Log())
			if res := resumeIn(t, b, dir, nil); res.sum.Exit != 4 {
				t.Errorf("the resume = %v, want a policy stop", res)
			}
			var deleted []string
			for _, e := range b.Log()[n:] {
				if e.Method == "DELETE" {
					deleted = append(deleted, e.Target)
				}
			}
			// A DELETE a dropped connection took is sent again on a new one: one line, two at the stub.
			if !slices.Equal(slices.Compact(deleted), []string{coll + "/" + first, coll + "/" + second}) {
				t.Errorf("the resume deleted %v, want the earlier run's session, then its own; sent %v", deleted,
					targets(b.Log()[n:]))
			}
			if c := captured(t, dir); len(c.Runs) != 2 || !slices.Equal(c.Runs[1].StaleLogout, []string{"ok"}) {
				t.Errorf("runs %s, want the resume's staleLogout [ok]", asText(c.Runs))
			}
			holdsNone(t, "the resumed capture", dir, forms(first, second))
		}))
	t.Run("a session left, once deleted, is known to no later journal", inBubble(func(t *testing.T) {
		const first = "tokFirstRun7f3a0"
		one, two := issuing(first, first), issuing("8", "tokSecondRun9c20")
		one[0].Match.Ordinal, two[0].Match.Ordinal = 1, 2
		b := scriptedRoot(t, rootLinking(), one[0], two[0], at(coll, listing(coll, coll+"/"+first, coll+"/8")), one[2],
			two[2])
		dir := killRun(t, killable(t, b), "journal", 2)
		// The resume's root, login, listing and DELETE are its lines 3 to 6.
		if j := journalOf(t, killRun(t, resumeRun(t, b, dir), "journal", 6)); len(j.HiddenSessions) != 0 {
			t.Errorf("the journal after the DELETE still hides %d sessions", len(j.HiddenSessions))
		}
	}))
	t.Run("no digest of a token, nor of a session path, that holds the password", inBubble(func(t *testing.T) {
		for _, c := range []struct{ id, token string }{{"7", "tok-" + password + "-000"},
			{"x" + password, "tokPlain4f8e2a0000"}} {
			j := journalOf(t, killRun(t, killable(t, scriptedRoot(t, rootLinking(), issuing(c.id, c.token)...)), "journal", 2))
			pathHolds := c.id != "7"
			if len(j.Secrets) != btoi(pathHolds) || len(j.HiddenSessions) != 0 || j.SessionsDropped != btoi(pathHolds) {
				t.Errorf("session %s, token %s: the journal knows %d tokens, hides %d sessions and drops %d", c.id,
					c.token, len(j.Secrets), len(j.HiddenSessions), j.SessionsDropped)
			}
		}
	}))
	t.Run("a session path holding a token but too long for a digest is counted possibly left", inBubble(func(t *testing.T) {
		const token = "tokLongPath7f3a00"
		id := token + strings.Repeat("x", capdir.MaxDigest)
		j := journalOf(t, killRun(t, killable(t, scriptedRoot(t, rootLinking(), issuing(id, token)...)), "journal", 2))
		if len(j.Secrets) != 1 || len(j.HiddenSessions) != 0 || len(j.Sessions) != 0 || j.SessionsDropped != 1 {
			t.Errorf("the journal knows %d tokens, names %d sessions, hides %d and drops %d; want the token, the "+
				"session dropped", len(j.Secrets), len(j.Sessions), len(j.HiddenSessions), j.SessionsDropped)
		}
	}))
}

// TestHiddenSessionsKept pins that a session an earlier run left, known by digest alone, is forgotten only when its
// DELETE succeeds or answers 404: one no listed member matches, under a password since changed, in a listing that
// is no collection, or missing from the listing, stays in the journal and the run ends counting it possibly left;
// a member listed with a trailing slash is matched, and its session deleted.
func TestHiddenSessionsKept(t *testing.T) {
	const first = "tokFirstRun7f3a0"
	left := func(t *testing.T, list stubbmc.Rule, deleted int) (*bmc, string) {
		t.Helper()
		one, two, three := issuing(first, first), issuing("8", "tokSecondRun9c20"), issuing("9", "tokThirdRun4b1e00")
		one[0].Match.Ordinal, two[0].Match.Ordinal, three[0].Match.Ordinal = 1, 2, 3
		rules := []stubbmc.Rule{one[0], two[0], three[0], list, two[2], three[2]}
		if deleted > 0 {
			rules = append(rules, answer("DELETE", coll+"/"+first, 0, deleted, nil, ""))
		}
		b := scriptedRoot(t, rootLinking(), rules...)
		return b, killRun(t, killable(t, b), "journal", 2)
	}
	// The resume's root, login and listing are its lines 3 to 5, and a DELETE its line 6.
	resumedTo := func(t *testing.T, b *bmc, dir string, edit func(*capture.Run), seq int) string {
		t.Helper()
		r := resumeRun(t, b, dir)
		if edit != nil {
			edit(r)
		}
		return killRun(t, r, "journal", seq)
	}
	rotated := func(r *capture.Run) { r.Auth.Password = "fake-pass-rotated" }
	for _, c := range []struct {
		name string
		list stubbmc.Rule
		edit func(*capture.Run)
	}{
		{"missing from the listing", at(coll, listing(coll, coll+"/8")), nil},
		{"in a listing that is no collection", at(coll, `{"@odata.id":"`+coll+`"}`), nil},
		{"under a password since changed", at(coll, listing(coll, coll+"/"+first, coll+"/8")), rotated},
	} {
		t.Run(c.name+", it is kept and counted possibly left", inBubble(func(t *testing.T) {
			b, dir := left(t, c.list, 0)
			killed := resumedTo(t, b, dir, c.edit, 5)
			if j := journalOf(t, killed); len(j.HiddenSessions) != 1 {
				t.Errorf("the journal after the listing hides %d sessions, want the earlier run's kept", len(j.HiddenSessions))
			}
			res := resumeIn(t, b, killed, c.edit)
			if res.sum.Logout == nil || !strings.Contains(res.sum.Logout.Error(), "possibly left") {
				t.Errorf("the resume = %v, want a session counted possibly left", res)
			}
			// The killed resume's own session, named, is deleted too.
			if c := captured(t, killed); len(c.Runs) != 3 || !slices.Equal(c.Runs[2].StaleLogout, []string{"failed", "ok"}) {
				t.Errorf("runs %s, want the last resume's staleLogout [failed ok]", asText(c.Runs))
			}
			if slices.ContainsFunc(b.Log(), func(e stubbmc.Entry) bool {
				return e.Method == "DELETE" && strings.Contains(e.Target, first)
			}) {
				t.Error("a resume deleted a session it never matched")
			}
		}))
	}
	for _, c := range []struct {
		name, member string
		status       int
		want         string
		kept         int
	}{
		{"listed with a trailing slash, it is matched, deleted and forgotten", coll + "/" + first + "/",
			http.StatusNoContent, "ok", 0},
		{"its DELETE answering 404, it is gone and forgotten", coll + "/" + first, http.StatusNotFound, "gone", 0},
		{"its DELETE failing, it is kept", coll + "/" + first, http.StatusInternalServerError, "failed", 1},
	} {
		t.Run(c.name, inBubble(func(t *testing.T) {
			b, dir := left(t, at(coll, listing(coll, c.member, coll+"/8")), c.status)
			j := journalOf(t, resumedTo(t, b, dir, nil, 6))
			if len(j.HiddenSessions) != c.kept || len(j.Runs) != 2 ||
				!slices.Equal(j.Runs[1].StaleLogout, []string{c.want}) {
				t.Errorf("the journal after the DELETE hides %d sessions, runs %s; want %d, and staleLogout [%s]",
					len(j.HiddenSessions), asText(j.Runs), c.kept, c.want)
			}
			if !slices.ContainsFunc(b.Log(), func(e stubbmc.Entry) bool {
				return e.Method == "DELETE" && e.Target == coll+"/"+first
			}) {
				t.Errorf("the resume never deleted %s", coll+"/"+first)
			}
		}))
	}
}
