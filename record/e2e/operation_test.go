// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/record"
	"github.com/sineferro/tyto/testing/stubbmc"
	"github.com/sineferro/tyto/testing/testkit"
)

// bmcPlanted is what a hostile BMC puts where an error or the trace might quote it.
const bmcPlanted = "QUOTED-BY-THE-BMC"

// byName reaches the stub at addr for any host under .test, and refuses every other name as unresolved.
func byName(addr string) func(ctx context.Context, network, host string) (net.Conn, error) {
	return func(ctx context.Context, network, host string) (net.Conn, error) {
		name, _, err := net.SplitHostPort(host)
		if err != nil {
			return nil, err
		}
		if !strings.HasSuffix(name, ".test") {
			return nil, &net.OpError{Op: "dial", Net: network, Err: &net.DNSError{Err: "no such host", Name: name,
				IsNotFound: true}}
		}
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
}

// failed checks a request through the run ends in a reset and is recorded with the failure kind.
func failed(t *testing.T, r *rig, path, kind string) {
	t.Helper()
	got, err := r.exchange(get(path, r.run.Addr()))
	if !isReset(err) {
		t.Errorf("GET %s: %q (%v), want a reset", path, got, err)
	}
	tr, _ := r.stop()
	wantStatus(t, tr, "GET", path, trace.Status{Failure: kind})
}

func TestOperation(t *testing.T) {
	t.Run("T-REC-010", func(t *testing.T) {
		t.Run("the client is served the run's own certificate, never the stub's", func(t *testing.T) {
			r := newRig(t, script(), nil)
			c := r.dial()
			served := fingerprint(c.ConnectionState().PeerCertificates[0].Raw)
			if got, err := talk(t, c, get("/redfish/v1/", r.run.Addr())); err != nil || !bytes.HasPrefix(got,
				[]byte("HTTP/1.1 200 ")) {
				t.Fatalf("GET /redfish/v1/: %q (%v)", got, err)
			}
			for _, e := range r.bmc.Events() {
				if e.Kind == stubbmc.EventHandshake && e.Fingerprint == served {
					t.Error("the client was served the stub's certificate")
				}
			}
			tr := r.finish()
			if served != r.run.Fingerprint() || tr.Header.DownstreamSHA256 != served {
				t.Errorf("served %s; the run names %s, its trace %s", served, r.run.Fingerprint(), tr.Header.DownstreamSHA256)
			}
		})
		t.Run("without it or a CA the stub's certificate is refused: the client reset, the failure recorded", func(t *testing.T) {
			r := newRig(t, script(), func(p *record.Proxy) { p.InsecureUpstream = false })
			failed(t, r, "/redfish/v1/", trace.TLS)
			if log := r.bmc.Log(); len(log) != 0 {
				t.Errorf("the stub got %d requests over a connection the proxy should not trust", len(log))
			}
		})
		byCA := func(t *testing.T, signer, trusted authority, name ...string) *rig {
			t.Helper()
			sc := script()
			sc.TLS = &stubbmc.TLS{Cert: &signer.leaf}
			r := setup(t, sc)
			_, port, err := net.SplitHostPort(r.bmc.Addr())
			testkit.Must(t, err)
			r.proxy.Upstream = &url.URL{Scheme: "https", Host: append(name, "bmc.test")[0] + ":" + port}
			r.proxy.InsecureUpstream, r.proxy.RootCAs, r.proxy.Dial = false, trusted.pool, byName(r.bmc.Addr())
			r.start()
			return r
		}
		t.Run("with a CA that signs the stub's certificate traffic flows, checked on the run's clock", func(t *testing.T) {
			ca := newAuthority(t)
			r := byCA(t, ca, ca, "bmc.test")
			answered(t, r, get("/redfish/v1/", r.run.Addr()), 200)
			r.finish()
		})
		t.Run("with a CA that did not sign it the stub's certificate is refused", func(t *testing.T) {
			r := byCA(t, newAuthority(t), newAuthority(t), "bmc.test")
			failed(t, r, "/redfish/v1/", trace.TLS)
			if n := len(r.bmc.Log()); n != 0 {
				t.Errorf("%d requests reached the stub", n)
			}
		})
		t.Run("a certificate the CA signed for another name is refused", func(t *testing.T) {
			ca := newAuthority(t)
			r := byCA(t, ca, ca, "other.test")
			failed(t, r, "/redfish/v1/", trace.TLS)
			if n := len(r.bmc.Log()); n != 0 {
				t.Errorf("%d requests reached the stub", n)
			}
		})
		t.Run("a certificate past its NotAfter on the run's clock is refused", func(t *testing.T) {
			ca := newAuthority(t)
			r := byCA(t, ca, ca, "bmc.test")
			r.clk.Advance(25 * time.Hour)
			failed(t, r, "/redfish/v1/", trace.TLS)
			if n := len(r.bmc.Log()); n != 0 {
				t.Errorf("%d requests reached the stub", n)
			}
		})
	})
	t.Run("T-REC-011", func(t *testing.T) {
		const absolute = "https://bmc.example/redfish/v1/Systems/1"
		body := `{"@odata.id":"https://bmc.example/redfish/v1/Linked",` +
			`"Links":{"Chassis":[{"@odata.id":"https://bmc.example/x"}]}}`
		sc := func() *stubbmc.Script {
			return script(
				answer("POST", "/redfish/v1/Systems", 201, "", wire.Header{Name: "Location", Value: absolute}),
				answer("GET", "/redfish/v1/Linked", 200, body, wire.Header{Name: "Content-Type", Value: "application/json"}),
				answer("POST", "/redfish/v1/Chassis", 201, "", wire.Header{Name: "Location", Value: "/redfish/v1/Chassis/1"}))
		}
		t.Run("an absolute Location points at the proxy, and the rewrite is counted", func(t *testing.T) {
			p := newPair(t, sc, nil)
			d, got := p.both(func(h string) string { return request("POST", "/redfish/v1/Systems", h, "{}") })
			want := bytes.Replace(d, []byte("Location: https://bmc.example/"), []byte("Location: https://"+p.run.Addr()+"/"), 1)
			if bytes.Equal(want, d) || !bytes.Equal(got, want) {
				t.Errorf("through the proxy:\n%q\nwant\n%q", got, want)
			}
			tr := p.finish()
			if l := lineFor(t, tr, "POST", "/redfish/v1/Systems"); l.Rewrites != 1 {
				t.Errorf("rewrites %d, want 1", l.Rewrites)
			}
		})
		t.Run("a session's absolute Location on the stub's own authority points at the proxy", func(t *testing.T) {
			sessions := func() *stubbmc.Script {
				sc := script()
				sc.Auth = &stubbmc.Auth{User: "admin", Password: "fake-pass"}
				sc.Sessions = &stubbmc.Sessions{Location: stubbmc.LocationAbsolute, Delete: stubbmc.DeleteOK}
				return sc
			}
			p := newPair(t, sessions, nil)
			d, got := p.both(func(h string) string {
				return request("POST", "/redfish/v1/SessionService/Sessions", h, `{"UserName":"admin","Password":"fake-pass"}`,
					"Content-Type: application/json")
			})
			want := bytes.Replace(d, []byte("https://"+p.direct.Addr()+"/"), []byte("https://"+p.run.Addr()+"/"), 1)
			if bytes.Equal(want, d) || !bytes.Equal(got, want) {
				t.Errorf("through the proxy:\n%q\nwant\n%q", got, want)
			}
			p.finish()
		})
		t.Run("a Location naming any authority points at the run's own, whatever Host the client sent", func(t *testing.T) {
			rules := []stubbmc.Rule{
				answer("GET", "/redfish/v1/L1", 302, "", wire.Header{Name: "Location", Value: "//bmc.example/x"}),
				answer("GET", "/redfish/v1/L2", 302, "", wire.Header{Name: "Location", Value: "http://bmc.example/x"}),
				answer("GET", "/redfish/v1/L3", 302, "",
					wire.Header{Name: "Location", Value: "https://bmc.example@evil.example/x"}),
				answer("GET", "/redfish/v1/L4", 302, "", wire.Header{Name: "Location", Value: "https://bmc.example"}),
				answer("GET", "/redfish/v1/L5", 302, "", wire.Header{Name: "Location", Value: "https://a.example/1"},
					wire.Header{Name: "Location", Value: "https://b.example/2"}),
				answer("GET", "/redfish/v1/L6", 302, "", wire.Header{Name: "Location", Value: "https://bmc.example/y"}),
			}
			r := newRig(t, script(rules...), nil)
			at := r.run.Addr()
			for _, c := range []struct {
				path, host string
				want       []string
				rewrites   int
			}{
				{"/redfish/v1/L1", at, []string{"//" + at + "/x"}, 1},
				{"/redfish/v1/L2", at, []string{"https://" + at + "/x"}, 1},
				{"/redfish/v1/L3", at, []string{"https://" + at + "/x"}, 1},
				{"/redfish/v1/L4", at, []string{"https://" + at}, 1},
				{"/redfish/v1/L5", at, []string{"https://" + at + "/1", "https://" + at + "/2"}, 2},
				{"/redfish/v1/L6", "other.example", []string{"https://" + at + "/y"}, 1},
			} {
				got, err := r.exchange(get(c.path, c.host))
				if err != nil {
					t.Fatalf("GET %s: %v", c.path, err)
				}
				if locs := locations(got); !slices.Equal(locs, c.want) {
					t.Errorf("GET %s with Host %s: Location %q, want %q", c.path, c.host, locs, c.want)
				}
			}
			tr := r.finish()
			for i, n := range []int{1, 1, 1, 1, 2, 1} {
				if l := lineFor(t, tr, "GET", "/redfish/v1/L"+strconv.Itoa(i+1)); l.Rewrites != n {
					t.Errorf("L%d: rewrites %d, want %d", i+1, l.Rewrites, n)
				}
			}
		})
		t.Run("a body's absolute @odata.id and a path-form Location are untouched and not counted", func(t *testing.T) {
			p := newPair(t, sc, nil)
			for _, raw := range []func(string) string{
				func(h string) string { return get("/redfish/v1/Linked", h) },
				func(h string) string { return request("POST", "/redfish/v1/Chassis", h, "{}") },
			} {
				if d, got := p.both(raw); !bytes.Equal(got, d) {
					t.Errorf("through the proxy:\n%q\nwant\n%q", got, d)
				}
			}
			tr := p.finish()
			for _, l := range tr.Lines {
				if l.Rewrites != 0 {
					t.Errorf("%s %s: rewrites %d, want 0", l.Method, l.RawPath, l.Rewrites)
				}
			}
		})
	})
	t.Run("T-REC-012", func(t *testing.T) {
		t.Run("an upstream that refuses the connection: reset, recorded refused", func(t *testing.T) {
			closed := closedAddr(t)
			r := setup(t, script())
			r.proxy.Upstream = &url.URL{Scheme: "https", Host: closed}
			r.start()
			failed(t, r, "/redfish/v1/", trace.Refused)
		})
		t.Run("an upstream name that does not resolve: reset, recorded refused", func(t *testing.T) {
			r := setup(t, script())
			r.proxy.Upstream = &url.URL{Scheme: "https", Host: "gone.invalid:443"}
			r.proxy.Dial = byName(r.bmc.Addr())
			r.start()
			failed(t, r, "/redfish/v1/", trace.Refused)
		})
		t.Run("a reset before the status line: reset, recorded reset", func(t *testing.T) {
			r := newRig(t, script(stubbmc.Rule{Match: stubbmc.Match{Path: "/redfish/v1/Reset"}, Fault: stubbmc.FaultReset}), nil)
			failed(t, r, "/redfish/v1/Reset", trace.Reset)
		})
		t.Run("a reset mid-body: the bytes so far, then a reset, recorded reset", func(t *testing.T) {
			cut := answer("GET", "/redfish/v1/Cut", 200, strings.Repeat("0123456789abcdef", 4))
			cut.Fault = stubbmc.FaultResetMidBody
			r := newRig(t, script(cut), nil)
			var want bytes.Buffer
			half := cut.Respond.Body[:len(cut.Respond.Body)/2]
			if err := wire.WriteResponse(&want, &wire.Response{Status: 200, Reason: "OK", Headers: cut.Respond.Headers,
				Body: half}); err != nil {
				t.Fatal(err)
			}
			got, err := r.exchange(get("/redfish/v1/Cut", r.run.Addr()))
			if !isReset(err) || !bytes.Equal(got, want.Bytes()) {
				t.Errorf("got %q (%v), want %q then a reset", got, err, want.Bytes())
			}
			tr, _ := r.stop()
			wantStatus(t, tr, "GET", "/redfish/v1/Cut", trace.Status{Failure: trace.Reset})
		})
		t.Run("an upstream that accepts and never answers: the client waits, then its timeout is recorded", func(t *testing.T) {
			r := newRig(t, script(stubbmc.Rule{Match: stubbmc.Match{Path: "/redfish/v1/Hang"}, Fault: stubbmc.FaultHang}), nil)
			c := r.sent(get("/redfish/v1/Hang", r.run.Addr()))
			r.bmc.waitLog(t, "the request at the stub", func(log []stubbmc.Entry) bool { return len(log) == 1 })
			if n := r.clk.Waiters(); n != 0 {
				t.Errorf("%d timers wait on the clock: the proxy adds no timeout of its own", n)
			}
			r.clk.Advance(24 * time.Hour)
			testkit.Must(t, c.SetReadDeadline(time.Now()))
			if n, _ := c.Read(make([]byte, 1)); n != 0 {
				t.Error("the proxy answered a request the stub never answered")
			}
			c.Close()
			// The upstream's close, not its timing, is the sign the proxy saw the client go before the run stops.
			conn := r.bmc.Log()[0].ConnID
			r.bmc.connClosed(t, conn)
			tr, _ := r.stop()
			wantStatus(t, tr, "GET", "/redfish/v1/Hang", trace.Status{Failure: trace.Timeout})
		})
		t.Run("an answer the stub holds back a day arrives intact: the proxy adds no timeout", func(t *testing.T) {
			day := answer("GET", "/redfish/v1/Day", 200, `{"day":1}`)
			day.Respond.Delay = 24 * time.Hour
			r := newRig(t, script(day), nil)
			c := r.sent(get("/redfish/v1/Day", r.run.Addr()))
			r.bmc.held(t, day.Respond.Delay)
			if n := r.clk.Waiters(); n != 1 {
				t.Fatalf("%d timers wait on the clock, want the stub's one", n)
			}
			r.clk.Advance(day.Respond.Delay)
			var want bytes.Buffer
			if err := wire.WriteResponse(&want, &wire.Response{Status: 200, Reason: "OK", Headers: day.Respond.Headers,
				Body: day.Respond.Body}); err != nil {
				t.Fatal(err)
			}
			if got, err := talk(t, c, ""); err != nil || !bytes.Equal(got, want.Bytes()) {
				t.Errorf("got %q (%v), want %q", got, err, want.Bytes())
			}
			r.finish()
		})
		t.Run("a failed TLS handshake upstream: reset, recorded tls", func(t *testing.T) {
			sc := script()
			sc.Connections = []stubbmc.ConnRule{{Ordinal: 1, Fault: stubbmc.ConnTLSAlert}}
			failed(t, newRig(t, sc, nil), "/redfish/v1/", trace.TLS)
		})
		// Head-level faults reach the client as nothing at all; a bad chunk as the head, both then a reset.
		malformed := map[string]string{
			"a header line with no colon":   "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n" + bmcPlanted + "\r\n\r\nok",
			"a status line that is not one": "HTTP/1.1 2000 " + bmcPlanted + "\r\nContent-Length: 2\r\n\r\nok",
			"a line over 64 KiB": "HTTP/1.1 200 OK\r\nX-Pad: " + bmcPlanted + strings.Repeat("x", 70<<10) +
				"\r\nContent-Length: 2\r\n\r\nok",
			// The planted bytes sit only where no header can be read from them: a local trace may record those that were.
			"more than 256 headers": "HTTP/1.1 200 OK\r\n" + strings.Repeat("X-Pad: pad\r\n", 300) + bmcPlanted +
				"\r\n\r\nok",
			"two Content-Lengths":         "HTTP/1.1 200 OK\r\nContent-Length: 2\r\nContent-Length: 30\r\n\r\nok" + bmcPlanted,
			"a coding other than chunked": "HTTP/1.1 200 OK\r\nTransfer-Encoding: gzip\r\n\r\n" + bmcPlanted,
			"a bad chunk size":            "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\nzz" + bmcPlanted + "\r\n",
		}
		for name, raw := range malformed {
			t.Run("an answer wire cannot read, "+name+": nothing invented, recorded a failure, never quoted", func(t *testing.T) {
				rule := stubbmc.Rule{Match: stubbmc.Match{Path: "/redfish/v1/Bad"}, Raw: &stubbmc.Raw{Bytes: []byte(raw),
					End: stubbmc.RawClose}}
				r := newRig(t, script(rule), nil)
				got, err := r.exchange(get("/redfish/v1/Bad", r.run.Addr()))
				want := ""
				if name == "a bad chunk size" {
					want = "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n"
				}
				if string(got) != want || !isReset(err) {
					t.Errorf("the client got %q (%v), want %q then a reset", got, err, want)
				}
				tr, e := r.stop()
				wantStatus(t, tr, "GET", "/redfish/v1/Bad", trace.Status{Failure: trace.Malformed})
				if e.err != nil && strings.Contains(e.err.Error(), bmcPlanted) {
					t.Errorf("the run's error quotes the answer: %v", e.err)
				}
				raw, err := os.ReadFile(filepath.Join(r.out, trace.File))
				testkit.Must(t, err)
				if bytes.Contains(raw, []byte(bmcPlanted)) {
					t.Error("the trace quotes an answer it could not read")
				}
			})
		}
	})
	t.Run("T-REC-013", func(t *testing.T) {
		const slow = "/redfish/v1/Slow"
		hold := answer("GET", slow, 200, `{"slow":true}`)
		hold.Respond.Delay = 5 * time.Second
		t.Run("four parallel connections are four upstream, three keep-alive requests one, each new", func(t *testing.T) {
			r := newRig(t, script(hold), nil)
			answers := make(chan []byte, 4)
			for range 4 {
				c := r.sent(get(slow, r.run.Addr()))
				go func() {
					got, _ := io.ReadAll(c)
					answers <- got
				}()
			}
			r.bmc.waitLog(t, "four requests at the stub", func(log []stubbmc.Entry) bool { return len(log) == 4 })
			for range 4 {
				r.bmc.held(t, hold.Respond.Delay)
			}
			if n := r.clk.Waiters(); n != 4 {
				t.Errorf("%d timers wait on the clock, want the stub's four", n)
			}
			parallel := map[int]bool{}
			for _, e := range r.bmc.Log() {
				parallel[e.ConnID] = true
			}
			open := 0
			for _, e := range r.bmc.Events() {
				switch e.Kind {
				case stubbmc.EventOpen:
					open++
				case stubbmc.EventClose:
					open--
				}
			}
			if len(parallel) != 4 || open != 4 {
				t.Errorf("the stub holds the four requests on %d connections, %d open, want 4 and 4", len(parallel), open)
			}
			r.clk.Advance(hold.Respond.Delay)
			for range 4 {
				select {
				case got := <-answers:
					if !bytes.HasPrefix(got, []byte("HTTP/1.1 200 ")) {
						t.Errorf("a parallel answer: %q", got)
					}
				case <-time.After(failsafe):
					t.Fatal("a parallel answer never came")
				}
			}
			c := r.wireClient()
			for range 3 {
				if resp, _ := r.do(c, "GET", "/redfish/v1/"); resp.Status != 200 {
					t.Fatalf("a keep-alive request: %d", resp.Status)
				}
			}
			kept := map[int]bool{}
			for _, e := range r.bmc.Log()[4:] {
				kept[e.ConnID] = true
			}
			for id := range kept {
				if parallel[id] {
					t.Errorf("a keep-alive request reused upstream connection %d of another client connection", id)
				}
			}
			if len(kept) != 1 {
				t.Errorf("three keep-alive requests reached the stub on %d connections, want 1", len(kept))
			}
			tr := r.finish()
			conns := map[string][]int{}
			for _, l := range tr.Lines {
				conns[string(l.RawPath)] = append(conns[string(l.RawPath)], l.Conn)
			}
			slices.Sort(conns[slow])
			if got := slices.Compact(slices.Clone(conns[slow])); len(got) != 4 {
				t.Errorf("the parallel lines carry connections %v, want four", conns[slow])
			}
			root := conns["/redfish/v1/"]
			if len(root) != 3 || root[0] != root[1] || root[1] != root[2] || slices.Contains(conns[slow], root[0]) {
				t.Errorf("the keep-alive lines carry connections %v, want one, not a parallel one's (%v)", root, conns[slow])
			}
			for _, l := range tr.Lines {
				if want := map[string]float64{slow: 0, "/redfish/v1/": 5}[string(l.RawPath)]; l.T != want {
					t.Errorf("%s at t %v, want %v: t is taken at arrival", l.RawPath, l.T, want)
				}
			}
		})
		t.Run("a request the upstream resets on a kept connection is never sent again", func(t *testing.T) {
			cut := stubbmc.Rule{Match: stubbmc.Match{Method: "POST", Path: "/redfish/v1/Cut"}, Fault: stubbmc.FaultReset}
			r := newRig(t, script(cut), nil)
			c := r.dial()
			bounded(t, c)
			br := bufio.NewReader(c)
			send(t, c, "GET /redfish/v1/ HTTP/1.1\r\nHost: "+r.run.Addr()+"\r\n\r\n")
			frameOne(t, br, "GET")
			if _, err := io.WriteString(c, "POST /redfish/v1/Cut HTTP/1.1\r\nHost: "+r.run.Addr()+
				"\r\nContent-Length: 2\r\n\r\n{}"); err != nil {
				t.Fatal(err)
			}
			if got, err := io.ReadAll(br); len(got) != 0 || !isReset(err) {
				t.Errorf("the client got %q (%v), want a reset", got, err)
			}
			posts, opened := 0, 0
			for _, e := range r.bmc.Log() {
				if e.Method == "POST" {
					posts++
				}
			}
			for _, e := range r.bmc.Events() {
				if e.Kind == stubbmc.EventOpen {
					opened++
				}
			}
			if posts != 1 || opened != 1 {
				t.Errorf("the stub got the POST %d times on %d connections, want once on one", posts, opened)
			}
			tr, _ := r.stop()
			wantStatus(t, tr, "POST", "/redfish/v1/Cut", trace.Status{Failure: trace.Reset})
		})
	})
	t.Run("T-REC-014", func(t *testing.T) {
		t.Run("the proxy binds where configured and its trace times follow the driven clock", func(t *testing.T) {
			// A free port is found by listening and letting go; another process may take it between, so try again.
			var r *rig
			var at string
			for try := 0; r == nil; try++ {
				l, err := net.Listen("tcp", testkit.Loopback())
				testkit.Must(t, err)
				at = l.Addr().String()
				l.Close()
				r = setup(t, script())
				r.proxy.Listen = at
				ctx, cancel := context.WithCancel(context.Background())
				run, err := r.proxy.Start(ctx)
				if err != nil {
					cancel()
					if try == 4 || !errors.Is(err, syscall.EADDRINUSE) {
						t.Fatalf("Start on %s: %v", at, err)
					}
					r = nil
					continue
				}
				r.adopt(run, cancel)
			}
			if r.run.Addr() != at {
				t.Fatalf("the run listens on %s, want %s", r.run.Addr(), at)
			}
			if _, err := r.exchange(get("/redfish/v1/", at)); err != nil {
				t.Fatal(err)
			}
			r.clk.Advance(90 * time.Second)
			if _, err := r.exchange(get("/redfish/v1/Systems", at)); err != nil {
				t.Fatal(err)
			}
			tr := r.finish()
			if !tr.Header.Start.Equal(epoch) {
				t.Errorf("the trace starts %v, want the driven %v", tr.Header.Start, epoch)
			}
			a, b := lineFor(t, tr, "GET", "/redfish/v1/"), lineFor(t, tr, "GET", "/redfish/v1/Systems")
			if a.T != 0 || b.T != 90 {
				t.Errorf("t %v and %v, want 0 and 90", a.T, b.T)
			}
		})
		t.Run("an address already taken is refused at start as a usage error, and nothing is sent", func(t *testing.T) {
			l, err := net.Listen("tcp", testkit.Loopback())
			testkit.Must(t, err)
			defer l.Close()
			r := setup(t, script())
			r.proxy.Listen = l.Addr().String()
			ctx, cancel := context.WithCancel(context.Background())
			run, err := r.proxy.Start(ctx)
			cancel()
			if err == nil {
				run.Wait()
				t.Fatal("Start took an address already in use")
			}
			if code := exit.Code(err); code != int(exit.Usage) {
				t.Errorf("the refusal exits %d (%v), want %d", code, err, exit.Usage)
			}
			if entries, err := os.ReadDir(r.out); err != nil || len(entries) != 0 {
				t.Errorf("the refused start left %d entries in the output (%v): it binds before it writes", len(entries), err)
			}
			if events := r.bmc.Events(); len(events) != 0 {
				t.Errorf("the refused start opened %d upstream connections", len(events))
			}
		})
	})
}

// locations are the Location values of an answer's head, in order.
func locations(answer []byte) []string {
	head, _, _ := strings.Cut(string(answer), "\r\n\r\n")
	var out []string
	for _, l := range strings.Split(head, "\r\n")[1:] {
		if name, value, ok := strings.Cut(l, ":"); ok && strings.EqualFold(name, "Location") {
			out = append(out, strings.Trim(value, " \t"))
		}
	}
	return out
}
