// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"crypto/tls"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/testing/stubbmc"
)

func asText(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return err.Error()
	}
	return string(b)
}

// anywhereArgs is the command line of every run in the sweep: a stub that answers at once, no pacing, an
// error run no answer reaches, probes, and the whole second pass with no delay.
func anywhereArgs(t *testing.T, target, out string) []string {
	return cliArgs(t, target, "plat", "--out", out, "--latency-factor", "0", "--error-run", "1000000", "--pass2", "all",
		"--pass2-delay", "0s")
}

// hangRule holds back the answer to the request at place i of lines. The stub counts a rule's ordinal
// over the requests it lets in, so an earlier one it refused does not count; a refused request is held
// by a rule that lets it in, told apart by the token it carries when it carries one.
func hangRule(lines []capdir.Request, i int) stubbmc.Rule {
	r := lines[i-1]
	p, q, _ := strings.Cut(r.URL, "?")
	rule := stubbmc.Rule{Match: stubbmc.Match{Method: r.Method, Path: p, Query: q}, Fault: stubbmc.FaultHang}
	if r.Status == 401 {
		rule.NoAuth = true
		if hasPair(r.ReqHeaders, "X-Auth-Token", "<redacted:24>") {
			rule.Match.Headers = []wire.Header{{Name: "X-Auth-Token", Value: "tyto-probe-invalid-token"}}
			rule.Match.Ordinal = 1
			return rule
		}
	}
	rule.Match.Ordinal = 1
	for _, o := range lines[:i-1] {
		op, oq, _ := strings.Cut(o.URL, "?")
		if o.Method == r.Method && op == p && (q == "" || oq == q) && o.Status != 401 {
			rule.Match.Ordinal++
		}
	}
	return rule
}

// anywhereResources are the mockup's resources the sweep's BMC serves, each without what is below it: enough to give
// the classes of line in anywhereClasses and the probes in anywhereProbes, with a paged collection. Each link beyond
// them is a 404, still a line of the crawl.
var anywhereResources = []string{"", "$metadata", "odata", "Registries", "Registries/Base.1.5.0", "AccountService",
	"AccountService/Accounts", "AccountService/Accounts/1", "AccountService/Accounts/2", "SessionService",
	"SessionService/Sessions", "Chassis", "Chassis/1U", "Chassis/1U/Sensors", "Managers", "Managers/BMC",
	"Managers/BMC/EthernetInterfaces", "Managers/BMC/EthernetInterfaces/eth0", "Managers/BMC/EthernetInterfaces/ToHost",
	"Managers/BMC/LogServices", "Managers/BMC/LogServices/Log", "Managers/BMC/LogServices/Log/Entries",
	"Managers/BMC/LogServices/Log/Entries/1", "Managers/BMC/NetworkProtocol", "Managers/BMC/NetworkProtocol/HTTPS",
	"Managers/BMC/NetworkProtocol/HTTPS/Certificates", "Managers/BMC/NetworkProtocol/HTTPS/Certificates/1", "Systems",
	"Systems/437XR1138R2", "Systems/437XR1138R2/Certificates", "Systems/437XR1138R2/Certificates/contoso-root",
	"Systems/437XR1138R2/EthernetInterfaces", "Systems/437XR1138R2/EthernetInterfaces/12446A3B0411",
	"Systems/437XR1138R2/EthernetInterfaces/12446A3B8890", "Systems/437XR1138R2/LogServices",
	"Systems/437XR1138R2/LogServices/Log1", "Systems/437XR1138R2/LogServices/Log1/Entries",
	"Systems/437XR1138R2/LogServices/Log1/Entries/2", "Systems/437XR1138R2/SimpleStorage", "Systems/437XR1138R2/SimpleStorage/1"}

// anywhereClasses are the classes of line in an uninterrupted run against the whole mockup: phase, method, answered
// 401, carrying the probe token, and asked before. The cut must keep each, or the sweep would shrink unseen.
var anywhereClasses = []string{
	"crawl GET false false false", "crawl GET false false true",
	"host GET false false false", "host GET false false true",
	"pass2 GET false false true",
	"probe GET false false false", "probe GET false false true", "probe GET true false true", "probe GET true true false",
	"session DELETE false false false", "session GET false false false", "session GET false false true",
	"session POST false false false",
}

// anywhereProbes are the probes of an uninterrupted run against the whole mockup, with their outcomes: one the cut
// lost would leave a resume's walk past a probe the BMC offered nothing for unswept.
var anywhereProbes = []string{"select-id sent", "top-skip sent", "only sent", "unknown-path sent", "unknown-chassis sent",
	"no-credentials sent", "invalid-token sent", "root-no-credentials sent", "root-if-none-match not-applicable",
	"sensors-expand-1 sent", "ports-expand-2 not-applicable", "processor-expand-3 not-applicable"}

// anywhereTree is the mockup cut to anywhereResources, in a directory of t's.
func anywhereTree(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, r := range anywhereResources {
		ents, err := os.ReadDir(filepath.Join(mockup, r))
		if err == nil {
			err = os.MkdirAll(filepath.Join(dir, r), 0o700)
		}
		for _, e := range ents {
			if err != nil || e.IsDir() {
				continue
			}
			var data []byte
			if data, err = os.ReadFile(filepath.Join(mockup, r, e.Name())); err == nil {
				err = os.WriteFile(filepath.Join(dir, r, e.Name()), data, 0o600)
			}
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// sweepStride is the gap, in requests, between the places that every kind of kill is taken, beyond the first of each class
// and the last of each phase: a resume that goes wrong only deep into a class is found within a stride of it.
const sweepStride = 10

// killPoint is where a sweep kills its run: an event the kill hook names, or "flight" for a request the
// stub holds back.
type killPoint struct {
	event string
	seq   int
}

func (k killPoint) String() string { return fmt.Sprintf("%s %d", k.event, k.seq) }

func TestResumeAnywhere(t *testing.T) {
	t.Run("T-CAP-077", func(t *testing.T) {
		cert, _ := testCertificate(t)
		tree := anywhereTree(t)
		b := serveMockup(t, onTree(tree, cert))
		base := filepath.Join(t.TempDir(), "out")
		exited(t, 0, nil, anywhereArgs(t, "https://"+b.Addr(), base)...)
		want := project(t, base)
		d := readOut(t, atrest.Dir{Path: base})
		lines := d.Requests
		var probes []string
		for _, p := range d.Probes {
			probes = append(probes, fmt.Sprintf("%s %s", p.ID, p.Outcome))
		}
		if !slices.Equal(probes, anywhereProbes) {
			t.Fatalf("the uninterrupted run's probes %q, want %q", probes, anywhereProbes)
		}
		if n := len(b.Log()); n != len(lines) {
			t.Fatalf("the stub saw %d requests, the uninterrupted run wrote %d lines", n, len(lines))
		}
		// A kill is taken at the first request of each class of line, the last of each phase and every sweepStride-th,
		// for each place a run can be killed. What a kill leaves behind depends on the place, the phase, the method
		// (a login leaks a session, a logout finds it gone), an answer 401 with or without the probe token, and a path
		// asked before.
		points := []killPoint{{"journal", 0}, {"close", len(lines)}}
		seen := map[string]bool{}
		last := map[string]killPoint{}
		var lastKeys []string
		var strided []killPoint
		for i, l := range lines {
			seq := i + 1
			if l.Seq != seq {
				t.Fatalf("line %d has seq %d: the sweep takes a run with a line for every request", seq, l.Seq)
			}
			class := fmt.Sprintf("%s %s %t %t %t", l.Phase, l.Method, l.Status == 401, hasPair(l.ReqHeaders, "X-Auth-Token",
				"<redacted:24>"), hangRule(lines, seq).Match.Ordinal > 1)
			take := func(event string, at int) {
				k := killPoint{event, at}
				if key := event + " " + class; !seen[key] {
					seen[key] = true
					points = append(points, k)
				}
				if key := string(l.Phase) + " " + event; last[key] == (killPoint{}) {
					lastKeys = append(lastKeys, key)
				}
				last[string(l.Phase)+" "+event] = k
			}
			if l.Body != nil {
				take("body", seq)
			}
			if l.Phase == "probe" {
				take("probe", seq-1)
			}
			take("line", seq)
			take("journal", seq)
			take("flight", seq)
			if seq%sweepStride == 0 {
				strided = append(strided, killPoint{"line", seq}, killPoint{"journal", seq}, killPoint{"flight", seq})
				if l.Body != nil {
					strided = append(strided, killPoint{"body", seq})
				}
				if l.Phase == "probe" {
					strided = append(strided, killPoint{"probe", seq - 1})
				}
			}
		}
		for _, k := range strided {
			if !slices.Contains(points, k) {
				points = append(points, k)
			}
		}
		for _, key := range lastKeys {
			if !slices.Contains(points, last[key]) {
				points = append(points, last[key])
			}
		}
		var kinds []string
		for _, c := range anywhereClasses {
			kinds = append(kinds, "body "+c, "flight "+c, "journal "+c, "line "+c)
			if strings.HasPrefix(c, "probe ") {
				kinds = append(kinds, "probe "+c)
			}
		}
		if got := slices.Sorted(maps.Keys(seen)); !slices.Equal(got, slices.Sorted(slices.Values(kinds))) {
			t.Fatalf("the sweep kills at the first of %q, want the first of %q", got, kinds)
		}
		for _, k := range points {
			t.Run(k.String(), func(t *testing.T) {
				t.Parallel()
				killedAndResumed(t, tree, cert, lines, want, k)
			})
		}
		// A resume killed in turn, at a stride of first kills: the third run still gives the same capture.
		for _, first := range []int{2, 9, len(lines) / 2, firstPhase(lines, "probe"), firstPhase(lines, "pass2")} {
			t.Run(fmt.Sprintf("journal %d, then the resume's journal %d", first, first+6), func(t *testing.T) {
				t.Parallel()
				killedTwice(t, tree, cert, want, first)
			})
		}
	})
}

// onTree serves tree with cert.
func onTree(tree string, cert tls.Certificate) func(*stubbmc.Script) {
	return func(sc *stubbmc.Script) {
		withCertificate(cert)(sc)
		sc.Tree = tree
	}
}

// firstPhase is the seq of the first line of phase.
func firstPhase(lines []capdir.Request, phase capdir.Phase) int {
	return lines[slices.IndexFunc(lines, func(l capdir.Request) bool { return l.Phase == phase })].Seq
}

// killedTwice kills a run at journal first and its resume six lines on, resumes again, and holds the capture
// to the uninterrupted one.
func killedTwice(t *testing.T, tree string, cert tls.Certificate, want projection, first int) {
	t.Helper()
	b := serveMockup(t, onTree(tree, cert))
	out := filepath.Join(t.TempDir(), "out")
	killedChild(t, nil, "journal", first, anywhereArgs(t, "https://"+b.Addr(), out)...)
	killedChild(t, nil, "journal", first+6, "--resume", out, "--target", "https://"+b.Addr())
	if res := resumedAt(t, b, out); res.sum.Exit != 0 || res.err != nil || res.sum.Logout != nil {
		t.Fatalf("the last resume = %v, want exit 0, nothing reported", res)
	}
	sameProjection(t, project(t, out), want)
	stopsAre(t, captured(t, out).Runs, "killed", "killed", "complete")
	noneLive(t, b)
}

// killedAndResumed kills a run at k, checks it left its directory as a kill there does, resumes it with no
// new settings, and holds the capture to the uninterrupted one.
func killedAndResumed(t *testing.T, tree string, cert tls.Certificate, lines []capdir.Request, want projection, k killPoint) {
	t.Helper()
	b := serveMockup(t, func(sc *stubbmc.Script) {
		onTree(tree, cert)(sc)
		if k.event == "flight" {
			sc.Rules = append([]stubbmc.Rule{hangRule(lines, k.seq)}, sc.Rules...)
		}
	})
	out := filepath.Join(t.TempDir(), "out")
	args := anywhereArgs(t, "https://"+b.Addr(), out)
	if k.event == "flight" {
		inFlight(t, b, "request "+itoa(k.seq), logHolds(k.seq), args...)
	} else {
		killedChild(t, nil, k.event, k.seq, args...)
	}
	if k.event == "flight" {
		if log := b.Log(); log[len(log)-1].Target != lines[k.seq-1].URL {
			t.Fatalf("killed at %v: the stub's last request is %s, want the held %s", k, log[len(log)-1].Target,
				lines[k.seq-1].URL)
		}
	}
	if k.event == "close" {
		// capture.json ended the capture before its journal went: it is not resumed, and is already whole.
		before := len(b.Log())
		if res := resumedAt(t, b, out); res.sum.Exit != 2 || len(b.Log()) != before {
			t.Fatalf("the resume = %v, sent %v; want refused, exit 2, nothing sent", res, targets(b.Log()[before:]))
		}
		sameProjection(t, project(t, out), want)
		return
	}
	got, journal := killedLines(t, out)
	// lost is the place of the request the kill took before its line, and reached is whether the stub saw it.
	written, behind, lost, reached := k.seq, 0, 0, false
	switch k.event {
	case "body", "flight":
		written, lost, reached = k.seq-1, k.seq, true
	case "probe":
		lost = k.seq + 1
	case "line":
		behind = 1
	}
	// The lines before the login's are written only once its token is known: a kill in flight before then
	// leaves none, and one as they are written is a kill of the login, answered, before its line.
	login := slices.IndexFunc(lines, func(l capdir.Request) bool { return l.Phase == "session" && l.Method == "POST" }) + 1
	unlined := btoi(reached) // the requests the stub saw that have no line
	switch {
	case k.event == "flight" && k.seq <= login:
		written, unlined = 0, k.seq
	case k.event != "probe" && k.seq > 0 && k.seq < login:
		lost, reached, unlined = login, true, login-written
	}
	if len(got) != written || journal != written-behind {
		t.Fatalf("killed at %v: %d lines and a journal at %d, want %d and %d", k, len(got), journal, written, written-behind)
	}
	if k.event == "body" && !slices.ContainsFunc(bodyFiles(t, out), func(n string) bool {
		return strings.HasPrefix(n, fmt.Sprintf("%d.", k.seq))
	}) {
		t.Fatalf("killed at %v: no body file of request %d", k, k.seq)
	}
	// A login or a logout whose answer came, killed before its line, did on the BMC what no line records (for the
	// login, so too a kill as the lines held for its token are written):
	// the session the login made cannot be deleted, a stated limit, and the logout's DELETE is sent again
	// and finds the session gone.
	var killed capdir.Request
	if lost > 0 {
		killed = lines[lost-1]
	}
	leaked := reached && (k.event == "body" || lost == login && k.seq < login) && killed.Method == "POST"
	gone := reached && k.event == "body" && killed.Method == "DELETE"
	live := liveSessions(t, b)
	stale := slices.Clone(live)
	switch {
	case leaked:
		stale = nil
	case gone:
		stale = []string{killed.URL}
	}
	before := len(b.Log())
	if res := resumedAt(t, b, out); res.sum.Exit != 0 || res.err != nil || res.sum.Logout != nil {
		t.Fatalf("the resume = %v, want exit 0, nothing reported", res)
	}
	interrupted := killed.Phase == "probe"
	expect := want
	if interrupted {
		expect = interruptedAt(want, lost)
	}
	d := readOut(t, atrest.Dir{Path: out})
	view := projected(d)
	if leaked {
		view, expect = withoutSessions(view), withoutSessions(expect)
	}
	sameProjection(t, view, expect)
	c := d.Capture
	if target := c.Target; target != "https://"+b.Addr() {
		t.Errorf("capture.json target %s, want the first run's, https://%s", target, b.Addr())
	}

	resumed := b.Log()[before:]
	if len(resumed) < 2 || resumed[0].Method != "GET" || resumed[0].Target != "/redfish/v1/" ||
		resumed[1].Method != "POST" || resumed[1].Target != coll {
		t.Fatalf("the resume began %v, want its root GET and a login", firstOf(resumed, 2))
	}
	var deletes []string
	for _, e := range resumed {
		if e.Method == "DELETE" {
			deletes = append(deletes, e.Target)
		}
	}
	if len(deletes) != len(stale)+1 || slices.Contains(stale, deletes[len(deletes)-1]) ||
		!slices.Equal(targets(resumed[2:min(2+len(stale), len(resumed))]), stale) {
		t.Errorf("the resume deleted %v; want the killed run's %v right after its login, then its own session", deletes, stale)
	}
	if leaked {
		if after := liveSessions(t, b); len(after) != 1 || slices.Contains(deletes, after[0]) {
			t.Errorf("sessions left on the stub %v, want the one the killed login made alone", after)
		}
	} else {
		noneLive(t, b)
	}
	outcomes := slices.Repeat([]string{"ok"}, len(stale))
	if gone {
		outcomes = []string{"gone"}
	}
	if len(c.Runs) != 2 || c.Runs[0].Stop != "killed" || c.Runs[1].Stop != "complete" ||
		!slices.Equal(c.Runs[1].StaleLogout, outcomes) || c.Runs[1].StaleLogout == nil {
		t.Errorf("capture.json runs %s, want the killed run and the resume, its stale logouts %v", asText(c.Runs), outcomes)
	}
	if interrupted {
		// The resume's own root GET is no probe, and a probe recorded but not yet sent never reached the stub.
		if n := count(slices.Delete(b.Log(), before, before+1), "GET", killed.URL); n != count(lineEntries(lines), "GET",
			killed.URL)-btoi(!reached) {
			t.Errorf("the stub saw %s %d times: the probe is never sent again", killed.URL, n)
		}
	}
	final := d.Requests
	phaseOrder(t, final)
	// Every request the stub saw has a line but the one the kill took, and the test's two reads of the sessions.
	if n, want := len(b.Log()), len(final)+unlined+2; n != want {
		t.Errorf("the stub saw %d requests, want %d: one per line, the lost one and the test's own two", n, want)
	}
}

// withoutSessions is p without the session count at the start and the links to sessions, which a
// session left on the BMC changes.
func withoutSessions(p projection) projection {
	p.links = slices.DeleteFunc(slices.Clone(p.links), func(l capdir.Link) bool { return l.Key == coll+"/*" })
	p.capture.Sessions.Start = nil
	return p
}

// resumedAt resumes the capture at out against b with no new settings, on a clock frozen at epoch, and
// runs it to its end.
func resumedAt(t *testing.T, b *bmc, out string) result {
	t.Helper()
	r := resumeRun(t, b, out)
	r.Clock = clock.NewDriven(epoch)
	select {
	case res := <-launch(t.Context(), r):
		return res
	case <-time.After(childFailsafe):
		t.Fatal("the resume did not end")
	}
	return result{}
}

// phaseOrder holds when every probe line follows every crawl line, and every pass2 line every probe line.
func phaseOrder(t *testing.T, lines []capdir.Request) {
	t.Helper()
	rank := map[capdir.Phase]int{"crawl": 1, "probe": 2, "pass2": 3}
	top := 0
	for _, l := range lines {
		if r, ok := rank[l.Phase]; ok {
			if r < top {
				t.Fatalf("line %d, phase %s, after a later phase: the probes and the pass go once, after the crawl", l.Seq,
					l.Phase)
			}
			top = r
		}
	}
}

func targets(log []stubbmc.Entry) []string {
	var out []string
	for _, e := range log {
		out = append(out, e.Target)
	}
	return out
}

func firstOf(log []stubbmc.Entry, n int) []string { return targets(log[:min(n, len(log))]) }

func lineEntries(lines []capdir.Request) []stubbmc.Entry {
	var out []stubbmc.Entry
	for _, l := range lines {
		out = append(out, stubbmc.Entry{Method: l.Method, Target: l.URL})
	}
	return out
}
