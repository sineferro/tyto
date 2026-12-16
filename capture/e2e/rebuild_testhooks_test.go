// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/marker"
	"github.com/sineferro/tyto/testing/stubbmc"
)

const (
	manager1 = "/redfish/v1/Managers/1"
	manager2 = "/redfish/v1/Managers/2"
)

// managed is serve's BMC with two managers, which the default second pass sends again.
func managed(t *testing.T, rules ...stubbmc.Rule) *bmc {
	t.Helper()
	m := func(id string) string { return `{"@odata.id":"` + id + `","@odata.type":"#Manager.v1_0_0.Manager"}` }
	return serve(t, addRules(append(slices.Clone(rules), at("/redfish/v1/", rootLinking(manager1, manager2)),
		at(manager1, m(manager1)), at(manager2, m(manager2)))...))
}

// probing is a run with the probes and the default second pass, no pacing.
func probing(t *testing.T, b *bmc, delay time.Duration) *capture.Run {
	t.Helper()
	r := killable(t, b)
	r.Probes, r.Pass2, r.Limits.Pass2Delay = true, capture.Pass2Default, delay
	return r
}

// placeIn is the place in lines of the first line for method and url.
func placeIn(lines []capdir.Request, method, url string) int {
	return slices.IndexFunc(lines, func(l capdir.Request) bool { return l.Method == method && l.URL == url })
}

func TestResumeWhatIsSent(t *testing.T) {
	t.Run("T-CAP-242", func(t *testing.T) {
		cert, _ := testCertificate(t)
		childArgsFor := func(b *bmc, out string) []string {
			return cliArgs(t, "https://"+b.Addr(), "plat", "--out", out, "--latency-factor", "0", "--pass2", "default",
				"--pass2-delay", "0s")
		}
		t.Run("(a) a crawl request in flight is sent again under the next seq", func(t *testing.T) {
			b := serve(t, func(sc *stubbmc.Script) {
				withCertificate(cert)(sc)
				sc.Rules = append(sc.Rules, fault("GET", "/redfish/v1/odata", 1, stubbmc.FaultHang))
			})
			out := filepath.Join(t.TempDir(), "out")
			inFlight(t, b, "the held odata", logHolds(8), childArgsFor(b, out)...)
			lines, _ := killedLines(t, out)
			if b.Log()[len(b.Log())-1].Target != "/redfish/v1/odata" {
				t.Fatalf("the stub holds %v, want odata held", targets(b.Log()))
			}
			if res := resumedAt(t, b, out); res.sum.Exit != 0 {
				t.Fatalf("the resume = %v, want exit 0", res)
			}
			d := readOut(t, atrest.Dir{Path: out})
			odata := linesOf(d, "GET", "/redfish/v1/odata")
			if count(b.Log(), "GET", "/redfish/v1/odata") != 2 || len(odata) != 1 || odata[0].Seq != len(lines)+4 {
				t.Errorf("odata sent %d times, its lines %d; want it sent again, one line, seq %d after the resume's root "+
					"GET, login and stale DELETE", count(b.Log(), "GET", "/redfish/v1/odata"), len(odata), len(lines)+4)
			}
		})
		t.Run("(b) a 503 whose line was written is not sent again: the crawl goes on", inBubble(func(t *testing.T) {
			b := serve(t, addRules(busy("/redfish", 1)))
			r := probing(t, b, 0)
			r.Limits.BackoffBase, r.Limits.BackoffCap = time.Minute, time.Hour
			killRun(t, r, "journal", 6) // the run waits its back-off
			n := len(b.Log())
			clean(t, resumeIn(t, b, r.Out.Path, nil))
			if got := targets(after(b, n)); len(got) < 4 || got[3] != "/redfish/v1/$metadata" ||
				count(b.Log(), "GET", "/redfish") != 1 {
				t.Errorf("the resume sent %v; want $metadata after its own three, and /redfish never again", got)
			}
		}))
		t.Run("(c) a request whose body was cut keeps its line", inBubble(func(t *testing.T) {
			cut := jsonAnswer("GET", "/redfish", 1, `{"@odata.id":"/redfish","Padding":"0123456789abcdef"}`)
			cut.Fault = stubbmc.FaultResetMidBody
			b := serve(t, addRules(cut))
			r := probing(t, b, 0)
			killRun(t, r, "journal", 6)
			if l := readOut(t, r.Out).Requests[5]; l.URL != "/redfish" || l.Error == "" {
				t.Fatalf("line 6 %+v, want the cut /redfish", l)
			}
			clean(t, resumeIn(t, b, r.Out.Path, nil))
			if n := len(linesOf(readOut(t, r.Out), "GET", "/redfish")); n != 1 || count(b.Log(), "GET", "/redfish") != 1 {
				t.Errorf("/redfish has %d lines, sent %d times; want its one line kept, never sent again", n,
					count(b.Log(), "GET", "/redfish"))
			}
		}))
		t.Run("(d) a probe in flight is never sent again: interrupted", func(t *testing.T) {
			b := serveMockup(t, func(sc *stubbmc.Script) {
				withCertificate(cert)(sc)
				sc.Rules = append([]stubbmc.Rule{fault("GET", absent, 1, stubbmc.FaultHang)}, sc.Rules...)
			})
			out := filepath.Join(t.TempDir(), "out")
			inFlight(t, b, "the fourth probe", sent("GET", absent), childArgsFor(b, out)...)
			if res := resumedAt(t, b, out); res.sum.Exit != 0 {
				t.Fatalf("the resume = %v, want exit 0", res)
			}
			d := readOut(t, atrest.Dir{Path: out})
			var sentFirst []string
			for _, p := range d.Probes {
				switch {
				case p.ID == "unknown-path":
					if p.Outcome != "interrupted" || p.Target != absent || p.Seq != nil {
						t.Errorf("unknown-path %+v, want interrupted, aimed at %s, no seq", p, absent)
					}
				case slices.Contains([]capdir.ProbeID{"select-id", "top-skip", "only"}, p.ID):
					if p.Outcome != "sent" {
						t.Fatalf("%s %+v, want sent before the kill", p.ID, p)
					}
					sentFirst = append(sentFirst, d.Requests[placeOfSeq(d, *p.Seq)].URL)
				case p.Outcome != "sent" && p.Outcome != "not-applicable":
					t.Errorf("%s %s, want the rest sent", p.ID, p.Outcome)
				}
			}
			for _, target := range append(sentFirst, absent) {
				if n := count(b.Log(), "GET", target); n != 1 {
					t.Errorf("the stub saw %s %d times, want once: no probe is sent again", target, n)
				}
			}
			if len(sentFirst) != 3 || len(linesOf(d, "GET", absent)) != 0 {
				t.Errorf("probes sent before the kill %v, lines for %s %d; want three, none", sentFirst, absent,
					len(linesOf(d, "GET", absent)))
			}
		})
		t.Run("(e) killed before the pass: the resume waits the full delay", inBubble(func(t *testing.T) {
			const delay = 10 * time.Minute
			lines := dryRun(t, func(t *testing.T) *bmc { return managed(t) }, func(r *capture.Run) {
				r.Probes, r.Pass2, r.Limits.Pass2Delay = true, capture.Pass2Default, delay
			})
			read := placeIn(lines, "GET", session1) // the session read the delay holds back
			if read < 0 || lines[read+1].Phase != "pass2" {
				t.Fatalf("the dry run has no session read before its pass: %v", lines)
			}
			b := managed(t)
			r := probing(t, b, delay)
			killRun(t, r, "journal", lines[read-1].Seq)
			// Half the delay passes before the resume: one that counted the delay from the journal would wait the
			// half left.
			time.Sleep(delay / 2)
			n := len(b.Log())
			clean(t, resumeIn(t, b, r.Out.Path, nil))
			log := b.Log()
			i := placeOf(t, log, n, "GET", coll+"/2")
			if log[i-1].Method != "DELETE" || waitBefore(log, i) != delay || log[i+1].Target != manager1 {
				t.Errorf("the resume read its session %v after %s, then %s; want the full delay %v after its stale DELETE, "+
					"then the pass", waitBefore(log, i), log[i-1].Target, log[i+1].Target, delay)
			}
		}))
		pass := func(r *capture.Run) {
			r.Probes, r.Pass2, r.Limits.Pass2Delay, r.Limits.Pass2Changes = true, capture.Pass2Default, 10*time.Minute, 1
		}
		// firstPass is the seq of the first pass2 line of a dry run on managed's tree with rules.
		firstPass := func(t *testing.T, rules ...stubbmc.Rule) int {
			t.Helper()
			lines := dryRun(t, func(t *testing.T) *bmc { return managed(t, rules...) }, pass)
			if first := slices.IndexFunc(lines, func(l capdir.Request) bool { return l.Phase == "pass2" }); first >= 0 &&
				lines[first].URL == manager1 {
				return lines[first].Seq
			}
			t.Fatalf("the dry run's pass does not begin with %s: %v", manager1, lines)
			return 0
		}
		for _, event := range []string{"journal", "line"} {
			t.Run("(f) killed after one pass2 line, at its "+event+": no second delay, the next resource", inBubble(
				func(t *testing.T) {
					first := firstPass(t)
					b := managed(t)
					r := probing(t, b, 10*time.Minute)
					dir := killRun(t, r, event, first)
					if j := journalOf(t, dir); j.Pass2 != (event == "journal") {
						t.Errorf("the journal records pass2 %v at the %s, want %v", j.Pass2, event, event == "journal")
					}
					n := len(b.Log())
					clean(t, resumeIn(t, b, dir, nil))
					log := b.Log()
					i := placeOf(t, log, n, "GET", manager2)
					if log[i-1].Method != "DELETE" || waitBefore(log, i) != 0 || count(log[n:], "GET", manager1) != 0 ||
						count(log[n:], "GET", coll+"/2") != 0 {
						t.Errorf("the resume sent %v; want %s at once after its stale DELETE, no session read, %s never again",
							targets(log[n:]), manager2, manager1)
					}
					v := readOut(t, r.Out).Volatile
					if !v.Complete || len(v.Resources) != 2 || v.Resources[0].URL != manager1 || v.Resources[1].URL != manager2 {
						t.Errorf("volatile.json %s, want both managers, complete", asText(v))
					}
				}))
		}
		t.Run("(f) the changes and their cap read back from the lines equal an uninterrupted run's", inBubble(
			func(t *testing.T) {
				moved := jsonAnswer("GET", manager1, 2, `{"@odata.id":"`+manager1+`","@odata.type":"#Manager.v1_0_0.Manager",`+
					`"A":1,"B":2}`)
				first := firstPass(t, moved)
				whole := managed(t, moved)
				w := killable(t, whole)
				pass(w)
				clean(t, driven(t, w, whole))
				b := managed(t, moved)
				r := killable(t, b)
				pass(r)
				dir := killRun(t, r, "journal", first+1)
				clean(t, resumeIn(t, b, dir, nil))
				got, want := project(t, dir).volatile, project(t, w.Out.Path).volatile
				if asText(got) != asText(want) || len(want.Resources) == 0 || !*want.Resources[0].Capped {
					t.Errorf("volatile.json %s, want the uninterrupted run's, its first resource capped, %s", asText(got),
						asText(want))
				}
			}))
		t.Run("(d) a probe sent again after an attempt that never went out is resumed, its last line kept",
			inBubble(func(t *testing.T) {
				b := smallTree(t)
				before, _ := smallRun()
				r, d := newRun(t, b)
				r.Limits.Pass2Changes, r.Probes = 10000, true
				dialled := 0
				r.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
					if dialled++; dialled == 2 { // the first probe's own connection
						return nil, syscall.ECONNREFUSED
					}
					return d.dial(ctx, network, addr)
				}
				dir := killRun(t, r, "journal", len(before)+5)
				lines, _ := killedLines(t, dir)
				var tries []int
				for _, l := range lines {
					if l.Phase == "probe" && l.URL == lines[len(before)].URL {
						tries = append(tries, l.Seq)
					}
				}
				if len(tries) != 2 {
					t.Fatalf("the probe has lines %v, want two: the attempt never sent and the one sent", tries)
				}
				clean(t, resumedSends(t, b, dir, nil))
				probes := readOut(t, atrest.Dir{Path: dir}).Probes
				only := slices.IndexFunc(probes, func(p capdir.Probe) bool { return p.ID == "only" })
				if p := probes[only]; p.Outcome != "sent" || p.Seq == nil || *p.Seq != tries[1] {
					t.Errorf("probes.jsonl has %+v, want only sent at %d, the attempt that went out", p, tries[1])
				}
			}))
		t.Run("(b) a request retried to a 200 keeps its last line, which the rebuild reads", inBubble(func(t *testing.T) {
			const linked = "/redfish/v1/Linked"
			b := serve(t, addRules(busy("/redfish", 1), jsonAnswer("GET", "/redfish", 2, `{"L":`+odata(linked)+`}`),
				at(linked, "{}")))
			r := killable(t, b)
			r.Limits.Retries, r.Limits.BackoffBase, r.Limits.BackoffCap = 1, time.Minute, time.Minute
			dir := killRun(t, r, "journal", 8) // the 503, its check, then the 200
			clean(t, resumeIn(t, b, dir, nil))
			if count(b.Log(), "GET", "/redfish") != 2 || count(b.Log(), "GET", linked) != 1 {
				t.Errorf("the stub saw /redfish %d times and %s %d; want /redfish not sent again, the link its 200 gave sent",
					count(b.Log(), "GET", "/redfish"), linked, count(b.Log(), "GET", linked))
			}
		}))
	})

	t.Run("T-CAP-247", func(t *testing.T) {
		// wholeLines holds when every line of dir reads back with its body, and seqs rise by one from 1.
		wholeLines := func(t *testing.T, dir string) *capdir.Dir {
			t.Helper()
			d := readOut(t, atrest.Dir{Path: dir})
			for i, l := range d.Requests {
				if l.Seq != i+1 {
					t.Errorf("line %d has seq %d", i+1, l.Seq)
				}
				if l.Body != nil {
					if _, err := d.Body(l); err != nil {
						t.Errorf("seq %d: %v", l.Seq, err)
					}
				}
			}
			return d
		}
		t.Run("(a) a body file with no line is removed, the request sent again", inBubble(func(t *testing.T) {
			b := serve(t, nil)
			r := killable(t, b)
			killRun(t, r, "body", 7)
			if !slices.Contains(bodyFiles(t, r.Out.Path), "7.xml") {
				t.Fatalf("bodies %v, want 7.xml, $metadata's, written before its line", bodyFiles(t, r.Out.Path))
			}
			clean(t, resumeIn(t, b, r.Out.Path, nil))
			d := wholeLines(t, r.Out.Path)
			if got := linesOf(d, "GET", "/redfish/v1/$metadata"); len(got) != 1 || got[0].Seq != 10 || count(b.Log(), "GET",
				"/redfish/v1/$metadata") != 2 || d.Requests[6].URL != "/redfish/v1/" {
				t.Errorf("$metadata has lines %v; want it sent again under seq 10, after the resume's root GET, login and "+
					"stale DELETE at 7, 8 and 9", got)
			}
			if slices.Contains(bodyFiles(t, r.Out.Path), "7.xml") {
				t.Errorf("bodies %v: the orphan 7.xml is still there", bodyFiles(t, r.Out.Path))
			}
		}))
		t.Run("(b) a last line cut short is truncated away, the request sent again", inBubble(func(t *testing.T) {
			b := serve(t, nil)
			r := killable(t, b)
			killRun(t, r, "line", 7)
			p := filepath.Join(r.Out.Path, "requests.jsonl")
			data, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			last := strings.LastIndexByte(strings.TrimSuffix(string(data), "\n"), '\n') + 1
			if err := os.WriteFile(p, data[:last+(len(data)-last)/2], 0o600); err != nil {
				t.Fatal(err)
			}
			clean(t, resumeIn(t, b, r.Out.Path, nil))
			d := wholeLines(t, r.Out.Path)
			if got := linesOf(d, "GET", "/redfish/v1/$metadata"); len(got) != 1 || count(b.Log(), "GET",
				"/redfish/v1/$metadata") != 2 {
				t.Errorf("$metadata has %d lines; want the cut one gone, the request sent again", len(got))
			}
		}))
		t.Run("(c) a journal one line behind is advanced for that line", inBubble(func(t *testing.T) {
			// Two 500s in a row fire the run; the first is the line the journal lacks.
			b := serve(t, addRules(busyWith("/redfish", 1, 500), busyWith("/redfish/v1/$metadata", 1, 500)))
			r := killable(t, b)
			r.Limits.ErrorRun, r.Limits.BackoffBase, r.Limits.BackoffCap = 2, time.Minute, time.Hour
			killRun(t, r, "line", 6)
			if j := journalOf(t, r.Out.Path); j.Seq != 5 || j.ErrorRun != 0 {
				t.Fatalf("the journal is at %d, error run %d; want one line behind, 5, before the 500", j.Seq, j.ErrorRun)
			}
			clean(t, resumeIn(t, b, r.Out.Path, nil))
			log := b.Log()
			i := placeOf(t, log, 0, "GET", "/redfish/v1/$metadata")
			if i+1 >= len(log) || log[i+1].Target != "/redfish/v1/" || captured(t, r.Out.Path).Guards.Errors != 1 {
				t.Errorf("after the second 500, %v; want the run fired: a wait and a check", targets(log[i:]))
			}
		}))
		t.Run("(c) the line the journal lacks counts toward --max-requests", inBubble(func(t *testing.T) {
			b := serve(t, nil)
			r := killable(t, b)
			r.Limits.MaxRequests = 8
			dir := killRun(t, r, "line", 6)
			n := len(b.Log())
			ended(t, resumeIn(t, b, dir, nil), dir, 10, "max-requests")
			if got := targets(after(b, n)); !slices.Equal(got, []string{"/redfish/v1/", coll, session1, coll + "/2"}) {
				t.Errorf("the resume sent %v; want its root GET and login, the 8th, then the DELETEs alone", got)
			}
		}))
		t.Run("(c) a stale DELETE the journal lacks counts toward no limit", inBubble(func(t *testing.T) {
			b := smallTree(t)
			r := killable(t, b)
			r.Limits.MaxRequests = 12
			dir := killRun(t, r, "journal", 7)
			dir = killRun(t, resumeRun(t, b, dir), "line", 10) // its root GET, login, then the stale DELETE
			if l := readOut(t, atrest.Dir{Path: dir}).Requests[9]; l.Method != "DELETE" || l.URL != session1 {
				t.Fatalf("line 10 %s %s, want the stale DELETE of %s", l.Method, l.URL, session1)
			}
			n := len(b.Log())
			ended(t, resumeIn(t, b, dir, nil), dir, 10, "max-requests")
			// Nine counted before it: the resume's root GET and login make eleven, and one more request is left.
			if got := after(b, n); countMethod(reqsOf(got), "GET") != 2 {
				t.Errorf("the resume sent %v; want its root GET, login, stale DELETE, one GET, then its logout",
					targets(got))
			}
		}))
		t.Run("(c) a failed check the journal lacks raises the back-off count and the guard", inBubble(func(t *testing.T) {
			b := serve(t, addRules(busy("/redfish", 1), busy("/redfish/v1/", 2), busy("/redfish/v1/$metadata", 1)))
			r := killable(t, b)
			r.Limits.Retries, r.Limits.BackoffBase, r.Limits.BackoffCap = 0, time.Minute, time.Hour
			dir := killRun(t, r, "line", 7) // the failed check
			clean(t, resumeIn(t, b, dir, nil))
			log := b.Log()
			i := placeOf(t, log, 0, "GET", "/redfish/v1/$metadata")
			if w := waitBefore(log, i+1); w != 4*time.Minute || captured(t, dir).Guards.Backoff != 3 {
				t.Errorf("after the resume's 503 it waited %v, guards %+v; want 4 min, the failures counted 3",
					w, captured(t, dir).Guards)
			}
		}))
		t.Run("(d) (e) (f) a capture out of step is refused", inBubble(func(t *testing.T) {
			b := serve(t, nil)
			r := killable(t, b)
			killRun(t, r, "journal", 7)
			ahead, many, exact := copyCapture(t, r.Out.Path), copyCapture(t, r.Out.Path), copyCapture(t, r.Out.Path)
			editJournal(t, ahead, func(j map[string]any) { j["seq"] = 8 })
			refusedResume(t, b, ahead, nil)
			editJournal(t, many, func(j map[string]any) { j["seq"] = 5 })
			refusedResume(t, b, many, nil)
			behind := copyCapture(t, r.Out.Path) // seq plus one lines, as a kill between a line and the journal leaves
			editJournal(t, behind, func(j map[string]any) { j["seq"], j["requests"] = 6, 6 })
			resumedSends(t, b, behind, nil)
			resumedSends(t, b, r.Out.Path, nil)

			// A line of exactly 1 MiB, its newline included, is read; one byte more is not.
			data, err := os.ReadFile(filepath.Join(exact, "requests.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			first, _, _ := strings.Cut(string(data), "\n")
			pad := 1<<20 - len(first) - 1 - len(`/`)
			for _, c := range []struct {
				extra   int
				refused bool
			}{{0, false}, {1, true}} {
				d := copyCapture(t, exact)
				padded := strings.Replace(string(data), `"from":""`, `"from":"/`+strings.Repeat("x", pad+c.extra)+`"`, 1)
				if err := os.WriteFile(filepath.Join(d, "requests.jsonl"), []byte(padded), 0o600); err != nil {
					t.Fatal(err)
				}
				if c.refused {
					refusedResume(t, b, d, nil)
				} else {
					resumedSends(t, b, d, nil)
				}
			}

			// The writer refuses a line over 1 MiB, writing nothing.
			out := outDir(t, "writer")
			w, err := capdir.Create(out.Path, marker.Capture, capdir.Capture{Start: epoch, End: epoch, Logout: "none",
				Pass2: "none"})
			if err != nil {
				t.Fatal(err)
			}
			// Four headers of 200,000 bytes and one of n: no header is past the most one may hold.
			headers := func(n int) [][2]string {
				var out [][2]string
				for i := range 4 {
					out = append(out, [2]string{"X-Fill" + itoa(i), strings.Repeat("x", 200_000)})
				}
				return append(out, [2]string{"X-Long", strings.Repeat("x", n)})
			}
			line := capdir.Request{Seq: 1, Phase: "crawl", Method: "GET", URL: "/redfish/v1/", ReqHeaders: [][2]string{},
				RespHeaders: headers(250_000)}
			if err := w.Add(line); err == nil {
				t.Error("the writer took a line over 1 MiB")
			}
			line.RespHeaders = headers(1000)
			if err := w.Add(line); err != nil {
				t.Errorf("the writer refused a line under 1 MiB: %v", err)
			}
			if d := readOut(t, out); len(d.Requests) != 1 {
				t.Errorf("requests.jsonl holds %d lines, want the short one alone", len(d.Requests))
			}
			// The writer takes a line of exactly 1 MiB and refuses one a byte longer.
			size, err := os.Stat(filepath.Join(out.Path, "requests.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			for _, c := range []struct {
				extra int
				taken bool
			}{{1, false}, {0, true}} {
				out := outDir(t, "exact-"+itoa(c.extra))
				w, err := capdir.Create(out.Path, marker.Capture, capdir.Capture{Start: epoch, End: epoch, Logout: "none",
					Pass2: "none"})
				if err != nil {
					t.Fatal(err)
				}
				line.RespHeaders = headers(1000 + (1 << 20) - int(size.Size()) + c.extra)
				if err := w.Add(line); (err == nil) != c.taken {
					t.Errorf("a line %d bytes over 1 MiB: taken %v, want %v", c.extra, err == nil, c.taken)
				}
			}
		}))
	})

	t.Run("T-CAP-248", func(t *testing.T) {
		const deep, long, tainter, queuer, sel = "/redfish/v1/Deep", "/redfish/v1/Long", "/redfish/v1/T",
			"/redfish/v1/Q", "/redfish/v1/Managers/1/LogServices/Log/Entries"
		const victim = "/redfish/v1/Victim"
		e := func(n string) string { return sel + "/" + n }
		tree := func(t *testing.T) *bmc {
			return serveTree(t, at("/redfish/v1/", rootLinking(deep, long, queuer, tainter, sel)),
				at(deep, strings.Repeat(`{"a":`, 64)+odata("/redfish/v1/FromDeep")+strings.Repeat("}", 64)),
				at(long, `{"L":{"@odata.id":"/redfish/v1/Chassis/`+strings.Repeat("x", 2049)+`"}}`),
				at(queuer, `{"V":`+odata(victim)+`}`), at(tainter, `{"Image":"`+victim+`"}`),
				at(sel, `{"@odata.id":"`+sel+`","@odata.type":"#LogEntryCollection.LogEntryCollection","Members":[`+
					odata(e("1"))+","+odata(e("2"))+","+odata(e("3"))+`],"Members@odata.nextLink":"`+sel+`?$skip=3"}`),
				atQuery(sel, "$skip=3", `{"Members":[`+odata(e("4"))+`]}`),
				at(e("1"), "{}"), at(e("2"), "{}"), at(victim, "{}"))
		}
		limits := func(r *capture.Run) { r.Limits.LogPages, r.Limits.LogEntries = 0, 2 }
		for _, k := range []struct{ name, path string }{{"the deep body", deep}, {"the long link", long},
			{"the queued key", queuer}, {"the taint", tainter}, {"the log's first page", sel}, {"a log entry", e("1")}} {
			t.Run("killed after "+k.name, inBubble(func(t *testing.T) {
				_, wholeLog, log := rebuiltAsWhole(t, tree, limits, k.path)
				if sent("GET", victim)(wholeLog) || sent("GET", "/redfish/v1/FromDeep")(wholeLog) {
					t.Fatalf("the uninterrupted run sent %v", targets(wholeLog))
				}
				if sent("GET", victim)(log) || sent("GET", "/redfish/v1/FromDeep")(log) || sent("GET", e("3"))(log) {
					t.Errorf("the stub saw %v; want the tainted key, the deep body's link and the capped entry unrequested",
						targets(log))
				}
			}))
		}
	})

	t.Run("T-CAP-249", func(t *testing.T) {
		filesOf := func(t *testing.T, dir string) (string, string, string) {
			t.Helper()
			var out [3]string
			for i, name := range []string{"links.jsonl", "probes.jsonl", "volatile.json"} {
				data, err := os.ReadFile(filepath.Join(dir, name))
				if err != nil {
					t.Fatal(err)
				}
				out[i] = string(data)
			}
			return out[0], out[1], out[2]
		}
		t.Run("(a) a stopped run writes them; the resume replaces them with the whole capture's", inBubble(
			func(t *testing.T) {
				whole := managed(t)
				w := probing(t, whole, time.Minute)
				clean(t, driven(t, w, whole))
				want := project(t, w.Out.Path)
				wantLinks, _, _ := filesOf(t, w.Out.Path)
				probe := slices.IndexFunc(readOut(t, w.Out).Requests, func(l capdir.Request) bool { return l.Phase == "probe" })
				b := managed(t)
				r := probing(t, b, time.Minute)
				r.Limits.MaxRequests = probe + 1 // one of the two probes sent
				ended(t, driven(t, r, b), r.Out.Path, 10, "max-requests")
				links, probes, _ := filesOf(t, r.Out.Path)
				if links == "" || strings.Count(probes, `"outcome":"sent"`) != 1 || !strings.Contains(probes, `"unsent"`) {
					t.Fatalf("the stopped run's links.jsonl %q, probes.jsonl %q; want what it read, one probe sent", links,
						probes)
				}
				clean(t, resumeIn(t, b, r.Out.Path, func(r *capture.Run) { r.Limits.MaxRequests = 1000 }))
				view := project(t, r.Out.Path)
				if links, _, _ := filesOf(t, r.Out.Path); links != wantLinks {
					t.Errorf("after the resume links.jsonl\n%s\nwant the whole capture's\n%s", links, wantLinks)
				}
				if !slices.EqualFunc(view.probes, want.probes, sameProbe) || asText(view.volatile) != asText(want.volatile) ||
					len(want.volatile.Resources) != 2 {
					t.Errorf("after the resume probes.jsonl %v, volatile.json %s; want the whole capture's, %v, %s",
						probeText(view.probes), asText(view.volatile), probeText(want.probes), asText(want.volatile))
				}
			}))
		t.Run("(b) a killed run leaves them as created until the resume ends", inBubble(func(t *testing.T) {
			b := managed(t)
			r := probing(t, b, time.Minute)
			killRun(t, r, "journal", 9)
			asCreated := func(what string) {
				t.Helper()
				if l, p, v := filesOf(t, r.Out.Path); l != "" || p != "" || v != "{\"complete\":false,\"resources\":[]}\n" {
					t.Errorf("%s: links.jsonl %q, probes.jsonl %q, volatile.json %q; want them as created", what, l, p, v)
				}
			}
			asCreated("after the kill")
			r.Out.Path = killRun(t, resumeRun(t, b, r.Out.Path), "journal", 14)
			asCreated("after the resume's own kill")
			clean(t, resumeIn(t, b, r.Out.Path, nil))
			if l, _, v := filesOf(t, r.Out.Path); l == "" || !strings.Contains(v, manager2) {
				t.Errorf("after the last resume links.jsonl %q, volatile.json %q; want the whole capture's", l, v)
			}
		}))
	})

	t.Run("T-CAP-250", func(t *testing.T) {
		const system2 = "/redfish/v1/Systems/2"
		t.Run("a read sent again after a 503 is rebuilt from its last answer", inBubble(func(t *testing.T) {
			failingOnce := func(t *testing.T) *bmc { return smallTree(t, busy(hosts, 1), busy(coll, 1)) }
			whole := failingOnce(t)
			w := killable(t, whole)
			clean(t, driven(t, w, whole))
			want := readOut(t, w.Out)
			first := slices.IndexFunc(want.Requests, func(l capdir.Request) bool { return l.Phase == "crawl" })
			start := &capdir.Dir{Requests: want.Requests[:first]}
			if len(linesOf(start, "GET", hosts)) != 2 || len(linesOf(start, "GET", coll)) != 2 {
				t.Fatalf("before its crawl the uninterrupted run read %s and %s %d and %d times, want each twice", hosts,
					coll, len(linesOf(start, "GET", hosts)), len(linesOf(start, "GET", coll)))
			}
			b := failingOnce(t)
			dir := killRun(t, killable(t, b), "journal", want.Requests[first].Seq)
			clean(t, resumeIn(t, b, dir, nil))
			c := captured(t, dir)
			if !reflect.DeepEqual(c.HostState.Start, want.Capture.HostState.Start) ||
				!reflect.DeepEqual(c.Sessions.Start, want.Capture.Sessions.Start) {
				t.Errorf("hostState.start %v, sessions.start %s; want the uninterrupted run's %v, %s", c.HostState.Start,
					asText(c.Sessions.Start), want.Capture.HostState.Start, asText(want.Capture.Sessions.Start))
			}
		}))
		t.Run("(a) the start state is the first run's, the end the resume's", inBubble(func(t *testing.T) {
			b := serve(t, addRules(jsonAnswer("GET", system, 2, `{"@odata.id":"`+system+`","PowerState":"Off"}`)))
			r := killable(t, b)
			killRun(t, r, "journal", 7)
			foreignSession(t, b)
			n := len(b.Log())
			clean(t, resumeIn(t, b, r.Out.Path, nil))
			c := captured(t, r.Out.Path)
			if c.HostState.Start[system] != "On" || c.HostState.End[system] != "Off" || c.HostState.Changed == nil ||
				!*c.HostState.Changed {
				t.Errorf("hostState %s, want On at the start, the first run's, and Off at the end", asText(c.HostState))
			}
			if s := c.Sessions; s.Start == nil || s.End == nil || s.Start.Count != 1 || s.End.Count != 2 || !s.End.Own {
				t.Errorf("sessions %s, want 1 at the start, the first run's, and 2 at the end, the resume's own among them",
					asText(c.Sessions))
			}
			if log := after(b, n); count(log, "GET", "/redfish/v1/Systems") != 0 || count(log, "GET", system) != 1 ||
				count(log, "GET", coll) != 1 {
				t.Errorf("the resume sent %v; want the Systems collection unread, %s and the sessions read once, at the end",
					targets(log), system)
			}
		}))
		t.Run("(b) killed after the first of two systems: the second alone, then on", inBubble(func(t *testing.T) {
			b := serve(t, addRules(at("/redfish/v1/Systems", listing("/redfish/v1/Systems", system, system2)),
				at(system2, `{"@odata.id":"`+system2+`","PowerState":"Off"}`)))
			r := killable(t, b)
			killRun(t, r, "journal", 5)
			n := len(b.Log())
			clean(t, resumeIn(t, b, r.Out.Path, nil))
			if got := targets(after(b, n)); len(got) < 5 || got[3] != system2 || got[4] != "/redfish" {
				t.Errorf("the resume sent %v; want %s after its own three, then the crawl", got, system2)
			}
			if c := captured(t, r.Out.Path); c.HostState.Start[system] != "On" || c.HostState.Start[system2] != "Off" {
				t.Errorf("hostState.start %v, want both systems", c.HostState.Start)
			}
		}))
		t.Run("(c) a second system whose id, read back, holds a redaction is skipped, with no backoff", inBubble(
			func(t *testing.T) {
				hidden := "/redfish/v1/Systems/" + password
				b := serve(t, addRules(at("/redfish/v1/Systems", listing("/redfish/v1/Systems", system, hidden)),
					at(hidden, `{"@odata.id":"`+hidden+`","PowerState":"Off"}`)))
				r := killable(t, b)
				killRun(t, r, "journal", 5)
				n := len(b.Log())
				clean(t, resumeIn(t, b, r.Out.Path, nil))
				for _, e := range after(b, n) {
					if strings.Contains(e.Target, "redacted") || strings.Contains(e.Target, password) {
						t.Errorf("the resume sent %s %s", e.Method, e.Target)
					}
				}
				if g := captured(t, r.Out.Path).Guards; g.Backoff != 0 {
					t.Errorf("guards %+v, want no backoff", g)
				}
			}))
	})
}

// rebuiltAsWhole kills a run on tree under limits once its line for point is in the journal, resumes it,
// and holds its links and caps to an uninterrupted run's. It returns that run's capture and stub log, and
// the killed and resumed run's stub log.
func rebuiltAsWhole(t *testing.T, tree func(*testing.T) *bmc, limits func(*capture.Run),
	point string) (want *capdir.Dir, wholeLog, log []stubbmc.Entry) {
	t.Helper()
	lines := dryRun(t, tree, limits)
	wb := tree(t)
	whole := killable(t, wb)
	limits(whole)
	clean(t, driven(t, whole, wb))
	want = readOut(t, whole.Out)
	b := tree(t)
	r := killable(t, b)
	limits(r)
	r.Limits.MaxLinks = len(want.Links)
	killRun(t, r, "journal", lines[placeIn(lines, "GET", point)].Seq)
	clean(t, resumeIn(t, b, r.Out.Path, nil))
	d := readOut(t, r.Out)
	if !slices.Equal(d.Links, want.Links) {
		t.Errorf("links.jsonl\n%s\nwant\n%s", asText(d.Links), asText(want.Links))
	}
	if asText(d.Capture.Caps) != asText(want.Capture.Caps) {
		t.Errorf("caps %s, want %s", asText(d.Capture.Caps), asText(want.Capture.Caps))
	}
	return want, wb.Log(), b.Log()
}

// resumeRun is the run that resumes the capture at dir against b.
func resumeRun(t *testing.T, b *bmc, dir string) *capture.Run {
	t.Helper()
	r, err := capture.Resume(dir)
	if err != nil {
		t.Fatalf("the capture at %s cannot be resumed: %v", dir, err)
	}
	r.Auth.User, r.Auth.Password, r.Target = user, password, bmcURL(b)
	r.Clock, r.Dial, r.Resolver, r.Insecure = b.runClock, b.dial, noDNS(), true
	return r
}

func placeOfSeq(d *capdir.Dir, seq int) int {
	return slices.IndexFunc(d.Requests, func(l capdir.Request) bool { return l.Seq == seq })
}

// TestResumeCutRoot pins that a resume goes on from a root the run kept whole, and ends at the policy stop, as the run
// would have, at one kept to --max-body: its plan from what was kept could not be told from the BMC's.
func TestResumeCutRoot(t *testing.T) {
	const max = 1024
	scrubbed := func(body string) string { return strings.ReplaceAll(body, password, "<redacted:9>") }
	linked := `{"@odata.id":"/redfish/v1/","L0":{"@odata.id":"/redfish/v1/Chassis"},"D":"`
	toCap := strings.Repeat("a", max-len(scrubbed(linked+password+`"}`)))
	for name, c := range map[string]struct {
		body string
		past bool
	}{
		"its redactions past the cap":      {linked + strings.Repeat(password+",", 90) + `"}`, true},
		"its redactions bringing it to it": {linked + toCap + password + `"}`, false},
	} {
		t.Run(name, inBubble(func(t *testing.T) {
			b := serve(t, addRules(at("/redfish/v1/", c.body)))
			r := killable(t, b)
			r.Limits.MaxBody = max
			dir := killRun(t, r, "journal", 1) // the root's line written, the stop not yet
			n := len(b.Log())
			res := resumeIn(t, b, dir, nil)
			if c.past {
				ended(t, res, dir, 4, capdir.StopPolicy)
				noJournal(t, dir)
			} else {
				clean(t, res)
			}
			chassis := func(e stubbmc.Entry) bool { return e.Target == "/redfish/v1/Chassis" }
			if sent := slices.ContainsFunc(b.Log()[n:], chassis); sent == c.past {
				t.Errorf("the resume sent the root's link: %v; want %v (sent %v)", sent, !c.past, targets(b.Log()[n:]))
			}
		}))
	}
}

// TestResumeCutReads pins that the session snapshot, the Systems members and a system's state are read from no body
// kept to --max-body, by the run as by a resume, which reads the body back cut where the run read it whole.
func TestResumeCutReads(t *testing.T) {
	const max, sysA = 1024, "/redfish/v1/Systems/A"
	scrubbed := func(body string) string { return strings.ReplaceAll(body, password, "<redacted:9>") }
	padded := func(head string, past bool) string {
		if past { // under the cap as read, past it as written
			return head + strings.Repeat(password+",", 90) + `"}`
		}
		return head + strings.Repeat("a", max-len(scrubbed(head+password+`"}`))) + password + `"}`
	}
	sessions := func(n int, own bool) capdir.Sessions {
		return capdir.Sessions{Start: &capdir.SessionCount{Count: n, Own: own}}
	}
	host := func(m map[string]string) capdir.HostState { return capdir.HostState{Start: m} }
	for _, c := range []struct {
		name, path, head string
		whole, cut       capdir.Capture // what is read of the body kept whole, and of one kept to the cap
	}{
		{"the session collection", coll, `{"Members":[` + odata(session1) + `],"D":"`,
			capdir.Capture{Sessions: sessions(1, true)}, capdir.Capture{Sessions: sessions(0, false)}},
		{"the Systems collection", "/redfish/v1/Systems", `{"Members":[` + odata(sysA) + `],"D":"`,
			capdir.Capture{HostState: host(map[string]string{sysA: "On"})}, capdir.Capture{HostState: host(map[string]string{})}},
		{"a system", sysA, `{"PowerState":"On","D":"`,
			capdir.Capture{HostState: host(map[string]string{sysA: "On"})},
			capdir.Capture{HostState: host(map[string]string{sysA: ""})}},
	} {
		for name, past := range map[string]bool{"kept to the cap": true, "kept whole": false} {
			edit := func(sc *stubbmc.Script) {
				sc.Rules = append(sc.Rules, jsonAnswer("GET", c.path, 0, padded(c.head, past)),
					jsonAnswer("GET", "/redfish/v1/Systems", 0, `{"Members":[`+odata(sysA)+`]}`),
					jsonAnswer("GET", sysA, 0, `{"PowerState":"On"}`),
					jsonAnswer("GET", coll, 0, `{"Members":[`+odata(session1)+`]}`))
			}
			want := c.whole
			if past {
				want = c.cut
			}
			read := func(t *testing.T, what string, got capdir.Capture) {
				t.Helper()
				if want.Sessions.Start != nil && !reflect.DeepEqual(got.Sessions.Start, want.Sessions.Start) ||
					want.HostState.Start != nil && !reflect.DeepEqual(got.HostState.Start, want.HostState.Start) {
					t.Errorf("%s: sessions.start %v, hostState.start %v; want %v, %v", what, asText(got.Sessions.Start),
						got.HostState.Start, asText(want.Sessions.Start), want.HostState.Start)
				}
			}
			t.Run(c.name+", "+name, inBubble(func(t *testing.T) {
				b := serve(t, edit)
				r := killable(t, b)
				r.Limits.MaxBody = max
				clean(t, driven(t, r, b))
				d := readOut(t, r.Out)
				l := lineFor(t, d, "GET", c.path)
				if over := l.Error != ""; over != past {
					t.Fatalf("line error %q, want past the cap %v", l.Error, past)
				}
				read(t, "the run", d.Capture)
				b = serve(t, edit)
				r = killable(t, b)
				r.Limits.MaxBody = max
				dir := killRun(t, r, "journal", l.Seq) // its line written, what it is read for not yet
				clean(t, resumeIn(t, b, dir, nil))
				read(t, "the resume", captured(t, dir))
			}))
		}
	}
}
