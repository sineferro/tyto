// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"context"
	"net"
	"slices"
	"testing"

	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/testing/stubbmc"
)

// cancelled runs r until it waits on a request that cond finds in the stub's log, and ends it there as a signal does.
func cancelled(t *testing.T, b *bmc, r *capture.Run, cond func([]stubbmc.Entry) bool) result {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	w := launchWatched(t, ctx, r, b)
	w.reach(t, cond)
	cancel()
	return w.finish(t)
}

// TestResumeAfterCancel pins that a resource whose answer a signal cut is asked again by the resume, in its place, so
// the whole capture is the one an uninterrupted run makes but for the cut line.
func TestResumeAfterCancel(t *testing.T) {
	const child = manager1 + "/Child"
	rules := func() []stubbmc.Rule {
		return append([]stubbmc.Rule{at(manager1, `{"@odata.id":"`+manager1+`","@odata.type":"#Manager.v1_0_0.Manager","C":`+
			odata(child)+`}`), at(child, odata(child))}, smallRules(at("/redfish/v1/", `{"@odata.id":"/redfish/v1/",`+
			`"Systems":`+odata(hosts)+`,"Managers":`+odata(manager1)+`}`))...)
	}
	cert, _ := testCertificate(t)
	tree := func(t *testing.T, rules ...stubbmc.Rule) *bmc {
		return serveBare(t, func(sc *stubbmc.Script) { withCertificate(cert)(sc); sc.Rules = rules })
	}
	const whole = "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\n"
	steps := map[string]string{
		"before its head": "",
		"in its head":     whole,
		"in its body":     whole + "Content-Length: 900\r\n\r\n" + `{"@odata.id":"/redfish/v1/`,
	}
	edit := func(r *capture.Run) { r.Pass2 = capture.Pass2All }
	var lines []capdir.Request
	var want projection
	t.Run("uninterrupted", inBubble(func(t *testing.T) {
		b := tree(t, rules()...)
		r := killable(t, b)
		edit(r)
		clean(t, driven(t, r, b))
		lines, want = readOut(t, r.Out).Requests, project(t, r.Out.Path)
	}))
	phases := map[capdir.Phase]bool{}
	for i, l := range lines {
		if l.Method != "GET" || l.URL == session1 {
			continue
		}
		phases[l.Phase] = true
		nth := 1
		for _, before := range lines[:i] {
			nth += btoi(before.Method == "GET" && before.URL == l.URL)
		}
		for step, sentOf := range steps {
			t.Run(string(l.Phase)+" "+l.URL+" "+itoa(nth)+", cancelled "+step, inBubble(func(t *testing.T) {
				cut := fault("GET", l.URL, nth, stubbmc.FaultHang)
				if sentOf != "" {
					cut.Fault, cut.Raw = "", &stubbmc.Raw{Bytes: []byte(sentOf), End: stubbmc.RawHang}
				}
				b := tree(t, append([]stubbmc.Rule{cut}, rules()...)...)
				r := killable(t, b)
				edit(r)
				res := cancelled(t, b, r, func(log []stubbmc.Entry) bool { return count(log, "GET", l.URL) == nth })
				ended(t, res, r.Out.Path, 10, "signal")
				clean(t, resumeIn(t, b, r.Out.Path, nil))
				d := readOut(t, r.Out)
				d.Requests = slices.DeleteFunc(d.Requests, func(r capdir.Request) bool { return r.Error == "cancelled" })
				sameProjection(t, projected(d), want)
			}))
		}
	}
	if len(phases) != 4 {
		t.Errorf("the run cancelled has requests of phases %v, want session, host, crawl and pass2", phases)
	}

	t.Run("cancelled as its connection opens", inBubble(func(t *testing.T) {
		b := tree(t, append([]stubbmc.Rule{closing("/redfish/v1/JsonSchemas")}, rules()...)...)
		r := killable(t, b)
		dial := r.Dial
		dialled := 0
		r.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
			if dialled++; dialled == 1 {
				return dial(ctx, network, addr)
			}
			<-ctx.Done()
			return nil, ctx.Err()
		}
		cancelled(t, b, r, sent("GET", "/redfish/v1/JsonSchemas"))
		first := readOut(t, r.Out).Requests
		cut := slices.IndexFunc(first, func(l capdir.Request) bool { return l.Phase == "crawl" && l.Error == "cancelled" })
		if cut < 0 {
			t.Fatalf("no crawl line is cancelled: %v", first)
		}
		clean(t, resumeIn(t, b, r.Out.Path, nil))
		if !slices.ContainsFunc(readOut(t, r.Out).Requests, func(l capdir.Request) bool {
			return l.Phase == "crawl" && l.URL == first[cut].URL && l.Status == 200
		}) {
			t.Errorf("%s, whose request never went out, was not asked again", first[cut].URL)
		}
	}))

	// A 401 the run was to answer with another login is no answer either, whatever step of it the signal falls on.
	refused := func(path string) stubbmc.Rule { return answer("GET", path, 1, 401, nil, "") }
	for _, path := range []string{hosts, manager1} {
		for step, cut := range map[string]stubbmc.Rule{
			"in the login after its 401":       fault("POST", coll, 2, stubbmc.FaultHang),
			"in the DELETE after its 401":      fault("DELETE", session1, 1, stubbmc.FaultHang),
			"as it is asked again after a 401": fault("GET", path, 2, stubbmc.FaultHang),
		} {
			t.Run(path+" cancelled "+step, inBubble(func(t *testing.T) {
				b := tree(t, append([]stubbmc.Rule{refused(path), cut}, rules()...)...)
				r := killable(t, b)
				abandon := make(chan struct{})
				r.Abandon = abandon
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				w := launchWatched(t, ctx, r, b)
				w.reach(t, func(log []stubbmc.Entry) bool {
					return count(log, cut.Match.Method, cut.Match.Path) == cut.Match.Ordinal
				})
				cancel()
				close(abandon) // the DELETE waits for a second signal
				w.finish(t)
				clean(t, resumeIn(t, b, r.Out.Path, nil))
				wasRead(t, b, manager1, child)
				if got := captured(t, r.Out.Path).HostState.Start; got[host1] != "On" {
					t.Errorf("hostState.start %v, want %s On", got, host1)
				}
			}))
		}
	}

	t.Run("cancelled past a body sent with a byte order mark and no type, whose links the resume reads again", inBubble(
		func(t *testing.T) {
			b := tree(t, append([]stubbmc.Rule{typedAs(manager1, "", bom+`{"C":`+odata(child)+`}`),
				fault("GET", child, 1, stubbmc.FaultHang)}, rules()...)...)
			r := killable(t, b)
			cancelled(t, b, r, sent("GET", child))
			clean(t, resumeIn(t, b, r.Out.Path, nil))
			if n := count(b.Log(), "GET", child); n != 2 {
				t.Errorf("%s was asked %d times, want again by the resume", child, n)
			}
		}))

	t.Run("cancelled again at the same resource, then resumed", inBubble(func(t *testing.T) {
		b := tree(t, append([]stubbmc.Rule{fault("GET", manager1, 1, stubbmc.FaultHang),
			fault("GET", manager1, 2, stubbmc.FaultHang)}, rules()...)...)
		r := killable(t, b)
		cancelled(t, b, r, sent("GET", manager1))
		second := resumeRun(t, b, r.Out.Path)
		cancelled(t, b, second, func(log []stubbmc.Entry) bool { return count(log, "GET", manager1) == 2 })
		clean(t, resumeIn(t, b, r.Out.Path, nil))
		wasRead(t, b, child)
		if n := len(linesOf(readOut(t, r.Out), "GET", manager1)); n != 3 {
			t.Errorf("%d lines of %s, want the two cut and the answer", n, manager1)
		}
	}))
}

// wasRead holds when the stub had a GET of each path.
func wasRead(t *testing.T, b *bmc, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if count(b.Log(), "GET", p) == 0 {
			t.Errorf("%s was never read", p)
		}
	}
}
