// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/marker"
	"github.com/sineferro/tyto/testing/hooks"
	"github.com/sineferro/tyto/testing/stubbmc"
)

// sessionsFrom is the session paths from n down to last.
func sessionsFrom(n, last int) []string {
	var out []string
	for i := n; i >= last; i-- {
		out = append(out, coll+"/"+itoa(i))
	}
	return out
}

func countMethod(reqs []stubbmc.Req, method string) int {
	n := 0
	for _, q := range reqs {
		if q.Method == method {
			n++
		}
	}
	return n
}

func lineEntriesOf(reqs []stubbmc.Req) []stubbmc.Entry {
	var out []stubbmc.Entry
	for _, q := range reqs {
		out = append(out, stubbmc.Entry{Method: q.Method, Target: q.Target})
	}
	return out
}

func TestResumeSessions(t *testing.T) {
	t.Run("T-CAP-241", func(t *testing.T) {
		t.Run("a session taken from a login head cut short is logged out as the run's own, and resumed",
			inBubble(func(t *testing.T) {
				stall := delayed(loginHead(session1, "{}"), time.Second)
				stall.Fault, stall.Match.Ordinal = stubbmc.FaultHangInHead, 1
				b := serve(t, scripted(session1, stall))
				r := killable(t, b)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				w := launchWatched(t, ctx, r, b)
				released(t, b, w)
				cancel()
				ended(t, w.finish(t), r.Out.Path, 10, "signal")
				if l := lineFor(t, readOut(t, r.Out), "DELETE", session1); l.Status/100 != 2 {
					t.Fatalf("the logout line %+v, want the session deleted", l)
				}
				clean(t, resumedSends(t, b, r.Out.Path, nil))
			}))
		// resumed resumes dir against b, with edit's changes, and returns how it ended, what it sent after its root
		// GET and login, and its staleLogout.
		resumed := func(t *testing.T, b *bmc, dir string, edit func(*capture.Run)) (result, []stubbmc.Req, []string) {
			t.Helper()
			n := len(b.Log())
			res := resumeIn(t, b, dir, edit)
			log := after(b, n)
			if len(log) < 2 || log[0].Target != "/redfish/v1/" || log[1].Method != "POST" {
				t.Fatalf("the resume = %v began %v, want its root GET and a login", res, targets(log))
			}
			c := captured(t, dir)
			if len(c.Runs) < 2 {
				t.Fatalf("capture.json runs %s, want the resume listed", asText(c.Runs))
			}
			return res, reqsOf(log[2:]), c.Runs[len(c.Runs)-1].StaleLogout
		}
		t.Run("(a) killed after its login: one DELETE of exactly that session", inBubble(func(t *testing.T) {
			b := serve(t, nil)
			r := killable(t, b)
			killRun(t, r, "journal", 2)
			res, sent, stale := resumed(t, b, r.Out.Path, nil)
			clean(t, res)
			if sent[0] != remove(session1) || count(lineEntriesOf(sent), "DELETE", session1) != 1 ||
				!slices.Equal(stale, []string{"ok"}) {
				t.Errorf("after its login the resume sent %v, staleLogout %v; want one DELETE of %s first, [ok]", sent, stale,
					session1)
			}
			noneLive(t, b)
		}))
		t.Run("(b) a logout answered 404 leaves no session in the journal", inBubble(func(t *testing.T) {
			b := serve(t, addRules(answer("DELETE", session1, 1, 404, nil, "")))
			r := killable(t, b)
			r.Limits.MaxRequests = 7
			ended(t, driven(t, r, b), r.Out.Path, 10, "max-requests")
			if j := journalOf(t, r.Out.Path); len(j.Sessions) != 0 {
				t.Errorf("the journal holds %v after a logout answered 404, want none", j.Sessions)
			}
		}))
		t.Run("(b) a logout that succeeded leaves nothing to delete", inBubble(func(t *testing.T) {
			b := serve(t, nil)
			r := killable(t, b)
			r.Limits.MaxRequests = 7
			ended(t, driven(t, r, b), r.Out.Path, 10, "max-requests")
			res, sent, stale := resumed(t, b, r.Out.Path, func(r *capture.Run) { r.Limits.MaxRequests = 1000 })
			clean(t, res)
			if slices.Contains(sent, remove(session1)) || stale == nil || len(stale) != 0 {
				t.Errorf("the resume sent %v, staleLogout %v; want no DELETE of %s, []", sent, stale, session1)
			}
		}))
		t.Run("(c) Basic auth has no session to delete", inBubble(func(t *testing.T) {
			b := serve(t, nil)
			r := killable(t, b)
			r.Auth.Basic = true
			killRun(t, r, "journal", 3)
			n := len(b.Log())
			clean(t, resumeIn(t, b, r.Out.Path, nil))
			for _, e := range after(b, n) {
				if e.Method != "GET" {
					t.Errorf("a Basic resume sent %s %s", e.Method, e.Target)
				}
			}
			if c := captured(t, r.Out.Path); len(c.Runs) != 2 || c.Runs[1].StaleLogout == nil || len(c.Runs[1].StaleLogout) != 0 {
				t.Errorf("runs %s, want the resume's staleLogout []", asText(c.Runs))
			}
		}))
		t.Run("(d) killed between a re-login and the old session's DELETE: the new one, then the old", inBubble(
			func(t *testing.T) {
				b := serve(t, addRules(answer("GET", "/redfish", 1, 401, nil, "")))
				r := killable(t, b)
				killRun(t, r, "journal", 7) // the 401 at 6, the re-login's POST at 7
				res, sent, stale := resumed(t, b, r.Out.Path, nil)
				clean(t, res)
				second := coll + "/2"
				if len(sent) < 2 || sent[0] != remove(second) || sent[1] != remove(session1) || !slices.Equal(stale,
					[]string{"ok", "ok"}) {
					t.Errorf("after its login the resume sent %v, staleLogout %v; want DELETEs of %s then %s, [ok ok]", sent,
						stale, second, session1)
				}
				noneLive(t, b)
			}))
		t.Run("(e) killed after the login's line, before the journal: the path from its Location", inBubble(
			func(t *testing.T) {
				b := serve(t, nil)
				r := killable(t, b)
				killRun(t, r, "line", 2)
				if j := journalOf(t, r.Out.Path); len(j.Sessions) != 0 {
					t.Fatalf("the journal holds %v, want no session yet", j.Sessions)
				}
				res, sent, stale := resumed(t, b, r.Out.Path, nil)
				clean(t, res)
				if sent[0] != remove(session1) || !slices.Equal(stale,
					[]string{"ok"}) {
					t.Errorf("after its login the resume sent %v, staleLogout %v; want a DELETE of %s, [ok]", sent, stale,
						session1)
				}
				noneLive(t, b)
			}))
		// staleAfter resumes dir and kills the resume once its first stale DELETE has a line, at 5, and returns the
		// journal then and what the resume sent.
		staleAfter := func(t *testing.T, b *bmc, dir string) (capdir.Journal, []stubbmc.Req) {
			t.Helper()
			n := len(b.Log())
			killed := killRun(t, resumeRun(t, b, dir), "journal", 5)
			return journalOf(t, killed), reqsOf(after(b, n))
		}
		t.Run("(f) a stale DELETE that fails is a failed logout: exit 12, the path kept, never retried", inBubble(
			func(t *testing.T) {
				b := serve(t, addRules(answer("DELETE", session1, 1, 500, nil, ""), answer("DELETE", session1, 2, 500, nil, "")))
				r := killable(t, b)
				dir := killRun(t, r, "journal", 2)
				if j, sent := staleAfter(t, b, copyCapture(t, dir)); !slices.Contains(j.Sessions, session1) ||
					count(lineEntriesOf(sent), "DELETE", session1) != 1 {
					t.Errorf("after a 500 the journal holds %v and the resume sent %v; want %s kept, its DELETE sent once",
						j.Sessions, sent, session1)
				}
				res, _, stale := resumed(t, b, dir, nil)
				ended(t, res, dir, 12, "complete")
				// The report names no path: the directory gave it.
				if res.sum.Logout == nil || !strings.Contains(res.sum.Logout.Error(), "earlier run") ||
					strings.Contains(res.sum.Logout.Error(), session1) {
					t.Errorf("the resume reports %v, want the failed DELETE of an earlier run's session, its path not quoted",
						res.sum.Logout)
				}
				if !slices.Equal(stale, []string{"failed"}) {
					t.Errorf("staleLogout %v, want [failed]", stale)
				}
			}))
		t.Run("(f) a stale DELETE that times out, is cut, or answers 503 is never retried", inBubble(func(t *testing.T) {
			for _, c := range []struct {
				rule    stubbmc.Rule
				outcome string
			}{
				{fault("DELETE", session1, 0, stubbmc.FaultHang), "timeout"},
				{fault("DELETE", session1, 0, stubbmc.FaultReset), "failed"},
				{busyWith(session1, 0, 503), "failed"},
			} {
				c.rule.Match.Method = "DELETE"
				b := serve(t, addRules(c.rule))
				r := killable(t, b)
				dir := killRun(t, r, "journal", 2)
				n := len(b.Log())
				res, _, stale := resumed(t, b, dir, nil)
				// The wire sends a request once more, on a new connection, when a reused one fails before any answer;
				// the run itself never sends it again.
				lines := linesOf(readOut(t, atrest.Dir{Path: dir}), "DELETE", session1)
				if res.sum.Exit != 12 || !slices.Equal(stale, []string{c.outcome}) || len(lines) != 1 ||
					count(after(b, n), "DELETE", session1) > 2 {
					t.Errorf("%s: the resume = %v, staleLogout %v, %d lines for the DELETE of %s; want exit 12, [%s], one",
						c.outcome, res, stale, len(lines), session1, c.outcome)
				}
			}
		}))
		t.Run("(g) a login line's Location outside the collection is never sent, reported once and dropped", inBubble(
			func(t *testing.T) {
				const system1 = "/redfish/v1/Systems/1"
				b := serve(t, nil)
				r := killable(t, b)
				dir := killRun(t, r, "journal", 2)
				replaceIn(t, dir, "journal", `"`+session1+`"`, `"`+system1+`"`)
				replaceIn(t, dir, "requests.jsonl", `["Location","`+session1+`"]`, `["Location","`+system1+`"]`)
				if j, sent := staleAfter(t, b, copyCapture(t, dir)); slices.Contains(j.Sessions, system1) ||
					slices.Contains(sent, remove(system1)) {
					t.Errorf("the journal holds %v after the resume's login, which sent %v; want %s dropped, never sent",
						j.Sessions, sent, system1)
				}
				res, sent, stale := resumed(t, b, dir, nil)
				ended(t, res, dir, 12, "complete")
				if slices.Contains(sent, remove(system1)) || sent[len(sent)-1].Method != "DELETE" ||
					countMethod(sent, "DELETE") != 1 ||
					!slices.Equal(stale, []string{"failed"}) || res.sum.Logout == nil ||
					!strings.Contains(res.sum.Logout.Error(), "earlier run") ||
					strings.Contains(res.sum.Logout.Error(), system1) {
					t.Errorf("the resume sent %v, staleLogout %v, reporting %v; want no DELETE of %s, [failed], reported", sent,
						stale, res.sum.Logout, system1)
				}
			}))
		t.Run("(h) a stale DELETE answered 404 finds the session gone: nothing reported, the path dropped", inBubble(
			func(t *testing.T) {
				b := serve(t, addRules(answer("DELETE", session1, 0, 404, nil, "")))
				r := killable(t, b)
				dir := killRun(t, r, "journal", 2)
				if j, _ := staleAfter(t, b, copyCapture(t, dir)); slices.Contains(j.Sessions, session1) {
					t.Errorf("after a 404 the journal holds %v, want %s dropped", j.Sessions, session1)
				}
				res, _, stale := resumed(t, b, dir, nil)
				clean(t, res)
				if !slices.Equal(stale, []string{"gone"}) || res.sum.Logout != nil {
					t.Errorf("staleLogout %v, reporting %v; want [gone], nothing reported", stale, res.sum.Logout)
				}
			}))
		t.Run("(h) a 404 whose line the journal lacks drops the session too", inBubble(func(t *testing.T) {
			b := serve(t, addRules(answer("DELETE", session1, 1, 404, nil, "")))
			r := killable(t, b)
			dir := killRun(t, r, "journal", 2)
			dir = killRun(t, resumeRun(t, b, dir), "line", 5) // the stale DELETE's 404, before the journal
			res, sent, _ := resumed(t, b, dir, nil)
			clean(t, res)
			if slices.Contains(sent, remove(session1)) ||
				sent[0] != remove(coll+"/2") {
				t.Errorf("the next resume sent %v; want the first resume's session deleted, %s never again", sent, session1)
			}
		}))
		t.Run("(h) a stale DELETE is sent with no request left, paced by --interval", inBubble(func(t *testing.T) {
			b := serve(t, nil)
			r := killable(t, b)
			r.Limits.MaxRequests, r.Limits.Interval = 4, time.Minute
			dir := killRun(t, r, "journal", 2)
			n := len(b.Log())
			ended(t, resumeIn(t, b, dir, nil), dir, 10, "max-requests")
			log := after(b, n)
			if got := targets(log); !slices.Equal(got[:min(3, len(got))], []string{"/redfish/v1/", coll, session1}) ||
				waitBefore(log, 2) != time.Minute {
				t.Errorf("the resume sent %v; want its stale DELETE after its login, which used up the cap, a minute on", got)
			}
		}))
		// fourHeld is a capture whose journal holds four sessions, each a login line's Location, made by kills
		// alone: a run killed after a re-login's POST, then twice resumed and killed after the resume's login.
		fourHeld := func(t *testing.T, b *bmc) string {
			t.Helper()
			r := killable(t, b)
			dir := killRun(t, r, "journal", 7) // the 401 at 6, the re-login's POST at 7
			dir = killRun(t, resumeRun(t, b, dir), "journal", 9)
			dir = killRun(t, resumeRun(t, b, dir), "journal", 11)
			if j := journalOf(t, dir); !slices.Equal(j.Sessions, sessionsFrom(4, 1)) || j.SessionsDropped != 0 {
				t.Fatalf("the journal holds %v, %d dropped; want %v", j.Sessions, j.SessionsDropped, sessionsFrom(4, 1))
			}
			return dir
		}
		reloginRule := addRules(answer("GET", "/redfish", 1, 401, nil, ""))
		t.Run("(i) a fifth session drops the oldest from the journal, counted, and a later run reports it", inBubble(
			func(t *testing.T) {
				b := serve(t, reloginRule)
				dir := killRun(t, resumeRun(t, b, fourHeld(t, b)), "journal", 13)
				j := journalOf(t, dir)
				if held := sessionsFrom(5, 2); !slices.Equal(j.Sessions, held) || j.SessionsDropped != 1 {
					t.Fatalf("the journal holds %v, %d dropped; want %v, its own first, and 1 dropped", j.Sessions,
						j.SessionsDropped, held)
				}
				res, sent, _ := resumed(t, b, dir, nil)
				ended(t, res, dir, 12, "complete")
				var deleted []string
				for _, q := range sent {
					if q.Method == "DELETE" {
						deleted = append(deleted, q.Target)
					}
				}
				if want := sessionsFrom(6, 2); !slices.Equal(deleted, append(want[1:], want[0])) {
					t.Errorf("the second resume deleted %v, want the journal's four, then its own", deleted)
				}
				if res.sum.Logout == nil || !strings.Contains(res.sum.Logout.Error(), "1 session") {
					t.Errorf("the second resume reports %v, want one session possibly left", res.sum.Logout)
				}
			}))
		t.Run("(j) the dropped session's DELETE comes back: the count falls to 0", inBubble(func(t *testing.T) {
			b := serve(t, reloginRule)
			r := resumeRun(t, b, fourHeld(t, b))
			dir := r.Out.Path
			var dropped []int
			res := watchRun(t, r, func(event string, _ int) {
				if event == "journal" {
					dropped = append(dropped, journalOf(t, dir).SessionsDropped)
				}
			})
			clean(t, res)
			if res.sum.Logout != nil || !slices.Contains(dropped, 1) || dropped[len(dropped)-1] != 0 {
				t.Errorf("sessionsDropped went %v, reporting %v; want 1 once the login made a fifth, then 0", dropped,
					res.sum.Logout)
			}
			c := captured(t, dir)
			if want := []string{"ok", "ok", "ok", "ok"}; len(c.Runs) != 4 || !slices.Equal(c.Runs[3].StaleLogout, want) {
				t.Errorf("runs %s, want the last resume's staleLogout %v", asText(c.Runs), want)
			}
			noneLive(t, b)
		}))
		t.Run("(h) the re-login window runs from the resume's login", inBubble(func(t *testing.T) {
			for _, c := range []struct {
				interval time.Duration
				stop     capdir.Stop
			}{{0, "auth"}, {time.Minute, "complete"}} {
				b := serve(t, addRules(answer("GET", "/redfish/v1/$metadata", 1, 401, nil, "")))
				r := killable(t, b)
				r.Limits.ReloginWindow, r.Limits.Interval = 90*time.Second, c.interval
				dir := killRun(t, r, "journal", 6)
				if res := resumeIn(t, b, dir, nil); res.sum.Stop != c.stop {
					t.Errorf("a 401 %v after each send: the resume = %v, want stop %s", c.interval, res, c.stop)
				}
			}
		}))
	})

	t.Run("T-CAP-243", func(t *testing.T) {
		first, _ := testCertificate(t)
		second, secondLeaf := testCertificate(t)
		// The stub presents the second leaf to every connection after the killed run's five requests.
		swapped := func(sc *stubbmc.Script) {
			sc.TLS = &stubbmc.TLS{Cert: &first, Swap: &stubbmc.Swap{Cert: &second, Ordinal: 6}}
		}
		t.Run("a new leaf stops the resume, which stays resumable; named, it is taken and kept", inBubble(
			func(t *testing.T) {
				b := serve(t, swapped)
				dir := killRun(t, killable(t, b), "journal", 5)
				back := copyCapture(t, dir)

				n := len(b.Log())
				res := resumeIn(t, b, dir, nil)
				ended(t, res, dir, 3, "pin")
				if len(b.Log()) != n {
					t.Errorf("the resume sent %v over the connection that presented another leaf", targets(after(b, n)))
				}
				journalOf(t, dir) // a resume's pin stop keeps it

				sum := sha256.Sum256(secondLeaf.Raw)
				named := resumeRun(t, b, dir)
				named.Pin = sum[:]
				dir = killRun(t, named, "journal", 10)
				if j := journalOf(t, dir); j.LeafSHA256 != hex.EncodeToString(sum[:]) {
					t.Errorf("the journal pins %s, want the leaf the resume named", j.LeafSHA256)
				}
				old := serve(t, withCertificate(first))
				toOld := func(r *capture.Run) { r.Target, r.Dial = bmcURL(b), redirected(old) }
				if res := resumeIn(t, old, copyCapture(t, dir), toOld); res.sum.Stop != "pin" {
					t.Errorf("the old leaf after the new one was named: %v, want stop pin, the new leaf kept", res)
				}
				if res := resumedSends(t, b, dir, nil); res.sum.Stop == "pin" || res.sum.Exit == 3 {
					t.Errorf("the new leaf again, not named: %v, want the run to go on", res)
				}

				res = resumedSends(t, old, back, toOld)
				if res.sum.Stop == "pin" || res.sum.Exit == 3 || !sent("GET", "/redfish/v1/odata")(old.Log()) {
					t.Errorf("the resume meeting the old leaf again = %v, want it to go on", res)
				}
			}))
	})

	t.Run("T-CAP-244", func(t *testing.T) {
		killedAt := func(t *testing.T, b *bmc, edit func(*capture.Run)) string {
			t.Helper()
			r := killable(t, b)
			if edit != nil {
				edit(r)
			}
			killRun(t, r, "journal", 5)
			return r.Out.Path
		}
		stoppedBy := func(t *testing.T, b *bmc, stop capdir.Stop, edit func(*capture.Run)) string {
			t.Helper()
			r := killable(t, b)
			if edit != nil {
				edit(r)
			}
			if res := driven(t, r, b); res.sum.Stop != stop {
				t.Fatalf("the first run = %v, want stop %s", res, stop)
			}
			return r.Out.Path
		}
		t.Run("a resume holds the lock only while it is done, reading the journal again under it", inBubble(
			func(t *testing.T) {
				b := serve(t, nil)
				dir := killedAt(t, b, nil)
				if _, err := capture.Resume(dir); err != nil {
					t.Fatalf("the capture cannot be resumed: %v", err)
				}
				// A resume never done leaves the capture free.
				spoilt := copyCapture(t, dir)
				clean(t, resumedSends(t, b, dir, nil))
				r := resumeRun(t, b, spoilt)
				editJournal(t, spoilt, func(j map[string]any) { j["written"] = "2026-11-24T00:00:00Z" })
				n, before := len(b.Log()), treeOf(t, spoilt)
				if sum, _ := r.Do(t.Context()); sum.Exit != 2 || len(b.Log()) != n {
					t.Errorf("the journal changed after the resume read it: exit %d, sent %v; want 2, nothing", sum.Exit,
						targets(after(b, n)))
				}
				sameTree(t, spoilt, before)
			}))
		t.Run("refused: max-log, its lines otherwise whole", inBubble(func(t *testing.T) {
			b := serve(t, nil)
			r := killable(t, b)
			_, restore := fullAt(t, r, 5)
			_, _ = r.Do(t.Context())
			restore()
			refusedResume(t, b, r.Out.Path, nil)
		}))
		t.Run("refused: complete, auth, policy and pin", inBubble(func(t *testing.T) {
			b := serve(t, nil)
			refusedResume(t, b, stoppedBy(t, b, "complete", nil), nil)
			refusedResume(t, b, stoppedBy(t, serve(t, addRules(answer("POST", coll, 0, 401, nil, ""))), "auth", nil), nil)
			hooks.OnCaptureSend(func(m, target string) (string, string) {
				if target == "/redfish/v1/odata" {
					return "PATCH", target
				}
				return m, target
			})
			policy := stoppedBy(t, b, "policy", nil)
			hooks.OnCaptureSend(nil)
			refusedResume(t, b, policy, nil)
			// Refused at its first connection, a run leaves no capture; refused on a later one, it leaves one that ended.
			swapped := serve(t, func(sc *stubbmc.Script) {
				sc.TLS = &stubbmc.TLS{Swap: &stubbmc.Swap{Ordinal: 7}}
				sc.Rules = append(sc.Rules, closing("/redfish"))
			})
			refusedResume(t, swapped, stoppedBy(t, swapped, "pin", nil), nil)
			// The admitting side: a killed capture is resumed.
			resumedSends(t, b, killedAt(t, b, nil), nil)
		}))
		t.Run("refused: no journal, no marker, another build", inBubble(func(t *testing.T) {
			b := serve(t, nil)
			dir := killedAt(t, b, nil)
			for name, spoil := range map[string]func(string){
				"no journal": func(d string) { os.Remove(filepath.Join(d, "journal")) },
				"no marker":  func(d string) { os.Remove(filepath.Join(d, marker.Name)) },
				"another tool": func(d string) {
					replaceIn(t, d, "capture.json", `"tool":"tyto capture `, `"tool":"tyto capture 9.`)
				},
				"another format": func(d string) { replaceIn(t, d, "capture.json", `"format":1`, `"format":2`) },
			} {
				spoiled := copyCapture(t, dir)
				spoil(spoiled)
				n, before := len(b.Log()), treeOf(t, spoiled)
				if res := resumeIn(t, b, spoiled, nil); res.sum.Exit != 2 || len(b.Log()) != n {
					t.Errorf("%s: the resume = %v, sent %v; want refused, exit 2, nothing sent", name, res, targets(after(b, n)))
				}
				sameTree(t, spoiled, before)
			}
			resumedSends(t, b, dir, nil)
		}))
		t.Run("refused: no request left, no runtime left, resumed 100 times", inBubble(func(t *testing.T) {
			b := serve(t, nil)
			full := killedAt(t, b, func(r *capture.Run) { r.Limits.MaxRequests = 5 })
			refusedResume(t, b, full, nil)
			resumedSends(t, b, copyCapture(t, full), func(r *capture.Run) { r.Limits.MaxRequests = 6 })
			spent := stoppedBy(t, b, "max-runtime", func(r *capture.Run) {
				r.Limits.MaxRuntime, r.Limits.Interval = 30*time.Minute, 20*time.Minute
			})
			if j := journalOf(t, spent); j.RuntimeMS < (30 * time.Minute).Milliseconds() {
				t.Fatalf("the journal counts %d ms run, want the cap, 30 min, or more after the logout's pacing", j.RuntimeMS)
			}
			refusedResume(t, b, spent, nil)
			resumedSends(t, b, copyCapture(t, spent), func(r *capture.Run) { r.Limits.MaxRuntime = time.Hour })

			dir := killedAt(t, b, nil)
			worn := func(runs int) string {
				d := copyCapture(t, dir)
				editJournal(t, d, func(j map[string]any) {
					first := j["runs"].([]any)[0].(map[string]any)
					list := []any{first}
					for range runs - 1 {
						list = append(list, map[string]any{"start": first["start"], "gap_ms": 0, "stop": "killed",
							"staleLogout": []any{}})
					}
					first["stop"] = "killed"
					j["runs"] = list
				})
				return d
			}
			refusedResume(t, b, worn(101), nil)
			resumedSends(t, b, worn(100), nil)
		}))
		t.Run("refused: a capture another process still runs, resumed once it is killed", func(t *testing.T) {
			withCredentials(t)
			b := serve(t, addRules(fault("GET", "/redfish/v1/odata", 1, stubbmc.FaultHang)))
			out := filepath.Join(t.TempDir(), "out")
			c := child(t, nil, cliArgs(t, "https://"+b.Addr(), "plat", "--out", out)...)
			done := make(chan struct{})
			go func() { defer close(done); _ = c.Wait() }()
			until(t, b, done, "the held request", sent("GET", "/redfish/v1/odata"))
			// The lock is tried, never waited on: a resume that waited would not end before the failsafe.
			commandRefused(t, b, out)
			if err := c.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			<-done
			if got := command(t, "--resume", out, "--target", "https://"+b.Addr()); got.code != 0 {
				t.Errorf("once the first run was killed: exited %d, want 0 (stderr %q)", got.code, got.stderr)
			}
		})
		t.Run("resumed: every other stop, and a kill", inBubble(func(t *testing.T) {
			raised := func(r *capture.Run) { r.Limits.MaxRequests, r.Limits.MaxRuntime = 1000, 10*time.Hour }
			b := serve(t, nil)
			resumedSends(t, b, killedAt(t, b, nil), nil)
			resumedSends(t, b, stoppedBy(t, b, "max-requests", func(r *capture.Run) { r.Limits.MaxRequests = 7 }), raised)
			resumedSends(t, b, stoppedBy(t, b, "max-runtime", func(r *capture.Run) {
				r.Limits.MaxRuntime, r.Limits.Interval = 30*time.Minute, 20*time.Minute
			}), raised)
			held := serve(t, addRules(fault("GET", "/redfish/v1/odata", 1, stubbmc.FaultHang)))
			r := killable(t, held)
			ctx, cancel := context.WithCancel(t.Context())
			done := launch(ctx, r)
			until(t, held, done, "the held request", sent("GET", "/redfish/v1/odata"))
			cancel()
			if res := <-done; res.sum.Stop != "signal" {
				t.Fatalf("the first run = %v, want stop signal", res)
			}
			resumedSends(t, held, r.Out.Path, nil)
			failing := serve(t, addRules(busy("/redfish", 1), busy("/redfish/v1/", 2), busy("/redfish/v1/", 3),
				busy("/redfish/v1/", 4)))
			resumedSends(t, failing, stoppedBy(t, failing, "unhealthy", func(r *capture.Run) {
				r.Limits.BackoffBase, r.Limits.BackoffCap = time.Second, time.Second
			}), nil)
			sick := serve(t, addRules(busy("/redfish", 1)))
			resumedSends(t, sick, stoppedBy(t, sick, "unhealthy-time", func(r *capture.Run) {
				r.Limits.BackoffBase, r.Limits.BackoffCap, r.Limits.MaxUnhealthy = time.Minute, time.Minute, time.Second
			}), nil)
			// The rebuild holds to the first run's bounds, so a capture that stopped on them stops again.
			if res := resumedSends(t, b, stoppedBy(t, b, "max-links", func(r *capture.Run) { r.Limits.MaxLinks = 1 }),
				nil); res.sum.Stop != "max-links" {
				t.Errorf("a capture stopped by --max-links resumed: %v, want stop max-links again", res)
			}
			if res := resumedSends(t, b, stoppedBy(t, b, "max-links", func(r *capture.Run) { r.Limits.MaxLinkBytes = 64 }),
				nil); res.sum.Stop != "max-links" {
				t.Errorf("a capture stopped by --max-link-bytes resumed: %v, want stop max-links again", res)
			}
			resumedSends(t, b, stoppedBy(t, b, "unreachable", func(r *capture.Run) {
				r.Dial = func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("no route") }
			}), nil)
			w := killable(t, b)
			var restore func()
			res := watchRun(t, w, func(event string, seq int) {
				if event == "journal" && seq == 6 {
					restore = unwritable(t, w.Out.Path)
				}
			})
			if res.sum.Stop != "write-error" || restore == nil {
				t.Fatalf("the first run = %v, want stop write-error", res)
			}
			restore()
			resumedSends(t, b, w.Out.Path, nil)
		}))
	})
}
