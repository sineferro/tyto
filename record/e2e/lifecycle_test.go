// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/record"
	"github.com/sineferro/tyto/testing/stubbmc"
	"github.com/sineferro/tyto/testing/testkit"
)

const (
	uploadPath  = "/redfish/v1/UpdateService/upload"
	heldSession = "/redfish/v1/SessionService/Sessions/1"
)

// watchTimers has the proxy, not yet started, report each timer it arms on the run's clock.
func watchTimers(r *rig) <-chan time.Duration {
	ch := make(chan time.Duration, 64)
	r.proxy.Clock = stubbmc.HoldClock{Clock: r.clk, Holds: ch}
	return ch
}

// armed waits for the proxy to arm a timer of d, passing over any other.
func armed(t *testing.T, timers <-chan time.Duration, d time.Duration) {
	t.Helper()
	deadline := time.After(failsafe)
	for {
		select {
		case got := <-timers:
			if got == d {
				return
			}
		case <-deadline:
			t.Fatalf("the proxy never armed a timer of %v", d)
		}
	}
}

// refusesNew waits for a new connection to addr to be refused, letting go of any the listener takes before it
// closes.
func refusesNew(t *testing.T, addr string) {
	t.Helper()
	deadline := time.Now().Add(failsafe)
	for {
		c, err := net.DialTimeout("tcp", addr, failsafe)
		if err != nil {
			// A listener that closes mid-handshake resets the connection, which refuses it as well.
			if !errors.Is(err, syscall.ECONNREFUSED) && !errors.Is(err, syscall.ECONNRESET) {
				t.Errorf("a connection after the stop: %v, want refused", err)
			}
			return
		}
		c.Close()
		if time.Now().After(deadline) {
			t.Fatal("connections are still taken after the stop")
		}
	}
}

// draining is a run with an upload half sent and a session DELETE the stub holds, both in flight, and a client
// idle on a kept connection.
type draining struct {
	*rig
	timers       <-chan time.Duration
	upload, del  net.Conn
	kept         net.Conn
	body         []byte
	sentHalf     int
	hold, drain  time.Duration
	deleteTarget string
}

func startDraining(t *testing.T, drain, hold time.Duration, cut <-chan struct{}) *draining {
	t.Helper()
	held := answer("DELETE", heldSession, 204, "")
	held.Respond.Delay = hold
	r := setup(t, script(held, answer("POST", uploadPath, 202, `{}`)))
	d := &draining{rig: r, timers: watchTimers(r), hold: hold, drain: drain, deleteTarget: heldSession}
	r.proxy.Drain, r.proxy.Cut = drain, cut
	r.start()
	var contentType string
	d.body, contentType, _ = multipart(256<<10, "FW")
	d.sentHalf = len(d.body) / 2
	d.upload = r.dial()
	head := fmt.Sprintf("POST %s HTTP/1.1\r\nHost: %s\r\nContent-Type: %s\r\nContent-Length: %d\r\n\r\n", uploadPath,
		r.run.Addr(), contentType, len(d.body))
	send(t, d.upload, head+string(d.body[:d.sentHalf]))
	r.bmc.waitLog(t, "the upload's first bytes", func(log []stubbmc.Entry) bool {
		return slices.ContainsFunc(log, func(e stubbmc.Entry) bool { return e.Method == "POST" && e.BodyLen > 0 })
	})
	d.del = r.dial()
	send(t, d.del, "DELETE "+d.deleteTarget+" HTTP/1.1\r\nHost: "+r.run.Addr()+"\r\n\r\n")
	r.bmc.held(t, hold)
	d.kept = r.dial()
	send(t, d.kept, keptGet("/redfish/v1/", r.run.Addr()))
	frameOne(t, bufio.NewReader(d.kept), "GET")
	return d
}

// signal stops the run as a first signal does, and waits for the idle client to be let go and the drain armed.
func (d *draining) signal(t *testing.T) {
	t.Helper()
	d.cancel()
	closedOn(t, d.kept, "the stop")
	armed(t, d.timers, d.drain)
	refusesNew(t, d.run.Addr())
}

// finishUpload sends the rest of the upload and returns its answer.
func (d *draining) finishUpload(t *testing.T) []byte {
	t.Helper()
	got, err := talk(t, d.upload, string(d.body[d.sentHalf:]))
	if err != nil {
		t.Fatalf("the upload: %v after %.60q", err, got)
	}
	return got
}

func (d *draining) ended(t *testing.T) (*trace.Trace, ended) {
	t.Helper()
	e, ok := d.wait()
	if !ok {
		t.Fatal("the run did not end")
	}
	atRest(t, d.out)
	return readTrace(t, d.out), e
}

func (d *draining) uploadArrived(t *testing.T) {
	t.Helper()
	for _, e := range d.bmc.Log() {
		if e.Method == "POST" && (e.BodyLen != len(d.body) || e.BodySHA256 != sum(d.body)) {
			t.Errorf("the upload reached the stub as %d bytes, hash %s; want %d, %s", e.BodyLen, e.BodySHA256, len(d.body),
				sum(d.body))
		}
	}
}

// seqOf is the seq of the one line for method and path.
func seqOf(t *testing.T, tr *trace.Trace, method, path string) int {
	t.Helper()
	return lineFor(t, tr, method, path).Seq
}

// keyMarks are what an EC private key holds however it is encoded, on any of the curves: PEM armour, the
// opening of a SEC 1 key's scalar for each curve size, and the EC key OID that opens a PKCS #8 key.
var keyMarks = [][]byte{
	[]byte("PRIVATE KEY"),
	{0x02, 0x01, 0x01, 0x04, 0x20},
	{0x02, 0x01, 0x01, 0x04, 0x30},
	{0x02, 0x01, 0x01, 0x04, 0x42},
	{0x06, 0x07, 0x2a, 0x86, 0x48, 0xce, 0x3d, 0x02, 0x01},
}

// keyFiles are the files under dirs that hold any key mark.
func keyFiles(t *testing.T, dirs ...string) []string {
	t.Helper()
	var found []string
	for _, dir := range dirs {
		err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			for _, m := range keyMarks {
				if bytes.Contains(data, m) {
					found = append(found, p)
					break
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return found
}

func TestLifecycle(t *testing.T) {
	t.Run("T-REC-210", func(t *testing.T) {
		t.Run("the run's key is never on disk; the fingerprint on its log is the presented certificate's and the header's",
			func(t *testing.T) {
				home, tmp := t.TempDir(), t.TempDir()
				t.Setenv("HOME", home)
				t.Setenv("TMPDIR", tmp)
				log := &bytes.Buffer{}
				r := newRig(t, script(), func(p *record.Proxy) { p.Log = log })
				c := r.dial()
				leaf := c.ConnectionState().PeerCertificates[0]
				if got, err := talk(t, c, get("/redfish/v1/", r.run.Addr())); err != nil {
					t.Fatalf("%v after %.60q", err, got)
				}
				tr := r.finish()
				if found := keyFiles(t, home, tmp, r.out); len(found) != 0 {
					t.Errorf("key material in %q", found)
				}
				for _, m := range keyMarks {
					if strings.Contains(log.String(), string(m)) {
						t.Errorf("the log holds key material %q", m)
					}
				}
				fp := fingerprint(leaf.Raw)
				if fp != r.run.Fingerprint() || fp != tr.Header.DownstreamSHA256 || !strings.Contains(log.String(), fp) {
					t.Errorf("presented %s; the run names %s, the header %s; the log %q", fp, r.run.Fingerprint(),
						tr.Header.DownstreamSHA256, log.String())
				}
			})
		t.Run("the certificate is P-256, valid from 5 minutes before the run's start to 24 h after it, new each run",
			func(t *testing.T) {
				var seen []string
				for range 2 {
					r := newRig(t, script(), nil)
					c := r.dial()
					leaf := c.ConnectionState().PeerCertificates[0]
					if !leaf.NotBefore.Equal(epoch.Add(-5*time.Minute)) || !leaf.NotAfter.Equal(epoch.Add(24*time.Hour)) {
						t.Errorf("valid %v to %v, want %v to %v", leaf.NotBefore, leaf.NotAfter, epoch.Add(-5*time.Minute),
							epoch.Add(24*time.Hour))
					}
					if key, ok := leaf.PublicKey.(*ecdsa.PublicKey); !ok || key.Curve != elliptic.P256() {
						t.Errorf("a %v key, want ECDSA on P-256", leaf.PublicKeyAlgorithm)
					}
					seen = append(seen, fingerprint(leaf.Raw))
					r.finish()
				}
				if seen[0] == seen[1] {
					t.Error("two runs presented the same certificate")
				}
			})
	})
	t.Run("T-REC-211", func(t *testing.T) {
		t.Run("a new leaf mid-run is refused as tls-pin, the request in flight and the idle client cut, exit 12",
			func(t *testing.T) {
				slow := answer("GET", "/redfish/v1/Slow", 200, `{}`)
				slow.Respond.Delay = time.Hour
				sc := script(slow)
				sc.TLS = &stubbmc.TLS{Swap: &stubbmc.Swap{Ordinal: 3}}
				log := &bytes.Buffer{}
				r := setup(t, sc)
				r.proxy.Log = log
				r.start()
				idle := r.sent(keptGet("/redfish/v1/", r.run.Addr()))
				frameOne(t, bufio.NewReader(idle), "GET")
				busy := r.sent(get("/redfish/v1/Slow", r.run.Addr()))
				r.bmc.held(t, time.Hour)
				if _, err := r.exchange(get("/redfish/v1/Systems", r.run.Addr())); !isReset(err) {
					t.Errorf("a request over the changed leaf: %v, want a reset", err)
				}
				closedOn(t, idle, "the pin broken")
				if got, err := talk(t, busy, ""); len(got) != 0 || err != nil && !isReset(err) {
					t.Errorf("the request in flight: %.60q (%v), want an end with no answer", got, err)
				}
				opened := len(r.bmc.Events())
				if _, err := r.exchange(get("/redfish/v1/Chassis", r.run.Addr())); !isReset(err) {
					t.Errorf("a request after the break: %v, want a reset", err)
				}
				tr, e := r.stop()
				if n := len(r.bmc.Log()); n != 2 {
					t.Errorf("%d requests reached the stub, want the two before the swap", n)
				}
				if got := r.bmc.Events()[opened:]; slices.ContainsFunc(got, func(e stubbmc.ConnEvent) bool {
					return e.Kind == stubbmc.EventOpen
				}) {
					t.Error("an upstream connection was opened after the break")
				}
				for _, path := range []string{"/redfish/v1/Systems", "/redfish/v1/Chassis"} {
					wantStatus(t, tr, "GET", path, trace.Status{Failure: trace.TLSPin})
				}
				wantStatus(t, tr, "GET", "/redfish/v1/Slow", trace.Status{Failure: trace.Reset})
				wantExit(t, e, 12)
				var pinned string
				for _, ev := range r.bmc.Events() {
					if ev.Kind == stubbmc.EventHandshake {
						pinned = ev.Fingerprint
						break
					}
				}
				if pinned == "" || !strings.Contains(log.String(), r.run.Fingerprint()) {
					t.Fatalf("no pinned leaf, or a log without the run's own fingerprint: %q", log.String())
				}
				for _, form := range []string{pinned, strings.ToUpper(pinned)} {
					if strings.Contains(log.String(), form) {
						t.Error("the log holds the pinned leaf's fingerprint")
					}
					nowhere(t, r.out, form)
				}
			})
		t.Run("a leaf that changes on the first connections is refused and the run exits 12", func(t *testing.T) {
			r := setup(t, script())
			other := newHostile(t, selfSigned(t), func(c net.Conn, _ *bufio.Reader, _ int) { _, _ = io.WriteString(c, okAnswer) })
			r.proxy.Dial = dials(r.bmc.Addr(), other.ln.Addr().String())
			r.start()
			kept := r.sent(keptGet("/redfish/v1/", r.run.Addr()))
			frameOne(t, bufio.NewReader(kept), "GET")
			if _, err := r.exchange(get("/redfish/v1/Systems", r.run.Addr())); !isReset(err) {
				t.Errorf("a request to the changed upstream: %v, want a reset", err)
			}
			closedOn(t, kept, "the pin broken")
			tr, e := r.stop()
			wantStatus(t, tr, "GET", "/redfish/v1/Systems", trace.Status{Failure: trace.TLSPin})
			wantExit(t, e, 12)
		})
		t.Run("two first handshakes with different leaves at once: at most one leaf is served, exit 12", func(t *testing.T) {
			r := setup(t, script())
			var heads atomic.Int64
			other := newHostile(t, selfSigned(t), func(c net.Conn, _ *bufio.Reader, _ int) {
				heads.Add(1)
				_, _ = io.WriteString(c, okAnswer)
			})
			addrs := []string{r.bmc.Addr(), other.ln.Addr().String()}
			arrived, release := make(chan struct{}, 2), make(chan struct{})
			var n atomic.Int64
			r.proxy.Dial = func(ctx context.Context, network, _ string) (net.Conn, error) {
				i := min(int(n.Add(1))-1, 1)
				arrived <- struct{}{}
				<-release
				return (&net.Dialer{}).DialContext(ctx, network, addrs[i])
			}
			r.start()
			done := make(chan struct{}, 2)
			for range 2 {
				c := r.dial()
				go func() {
					_, _ = converse(c, get("/redfish/v1/", r.run.Addr()))
					done <- struct{}{}
				}()
			}
			await(t, arrived, "the first dial")
			await(t, arrived, "the second dial")
			close(release)
			await(t, done, "the first client's end")
			await(t, done, "the second client's end")
			tr, e := r.stop()
			if served := int64(len(r.bmc.Log())) + heads.Load(); served > 1 {
				t.Errorf("%d requests were served across two leaves, want at most one", served)
			}
			pinned := 0
			for _, l := range tr.Lines {
				if l.Status == (trace.Status{Failure: trace.TLSPin}) {
					pinned++
				}
			}
			if pinned < 1 || e.code != 12 {
				t.Errorf("%d lines tls-pin, exit %d; want at least one and 12", pinned, e.code)
			}
		})
		t.Run("the same leaf on every connection is no change, and a pin is not kept between runs", func(t *testing.T) {
			sc := script()
			sc.TLS = &stubbmc.TLS{Swap: &stubbmc.Swap{Ordinal: 2}}
			first := newRig(t, sc, nil)
			okExchange(t, first, get("/redfish/v1/", first.run.Addr()))
			first.finish()
			// The stub now presents its second leaf: a new run pins that one and serves.
			second := &rig{t: t, clk: first.clk, bmc: first.bmc}
			second.proxy = second.newProxy("https://" + first.bmc.Addr())
			second.start()
			for range 3 {
				okExchange(t, second, get("/redfish/v1/", second.run.Addr()))
			}
			second.finish()
		})
	})
	t.Run("T-REC-212", func(t *testing.T) {
		sent := "GET /redfish/v1/ HTTP/1.1\r\nhost: evil.example:8443\r\nX-Dup: 1\r\nx-dup: 2\r\nAccept:  application/json \r\n" +
			"OData-Version: 4.0\r\nConnection: close\r\n\r\n"
		var others []string
		for _, l := range strings.Split(strings.TrimSuffix(sent, "\r\n\r\n"), "\r\n")[1:] {
			if !strings.HasPrefix(l, "host:") {
				others = append(others, l)
			}
		}
		check := func(t *testing.T, upstream string, dial bool, wantHost, wantSNI string) {
			t.Helper()
			r := setup(t, script())
			host, port, err := net.SplitHostPort(r.bmc.Addr())
			testkit.Must(t, err)
			at := strings.NewReplacer("HOST", host, "PORT", port)
			r.proxy.Upstream = &url.URL{Scheme: "https", Host: at.Replace(upstream)}
			if dial {
				r.proxy.Dial = dials(r.bmc.Addr())
			}
			r.start()
			answered(t, r, sent, 200)
			r.finish()
			log := r.bmc.Log()
			if len(log) != 1 {
				t.Fatalf("%d requests at the stub", len(log))
			}
			var hosts []string
			for _, h := range log[0].Headers {
				if strings.EqualFold(h.Name, "Host") {
					hosts = append(hosts, h.Raw)
				}
			}
			wantHost = at.Replace(wantHost)
			if len(hosts) != 1 || hosts[0] != "host: "+wantHost {
				t.Errorf("Host lines %q at the stub, want %q", hosts, "host: "+wantHost)
			}
			if got := withoutHost(log[0].Headers); !slices.Equal(got, others) {
				t.Errorf("header lines %q at the stub, want %q", got, others)
			}
			for _, e := range r.bmc.Events() {
				if e.Kind == stubbmc.EventHandshake && e.SNI != wantSNI {
					t.Errorf("SNI %q, want %q", e.SNI, wantSNI)
				}
			}
		}
		t.Run("by host name: Host is the upstream's authority and SNI its name; every other line as sent",
			func(t *testing.T) {
				check(t, "bmc.test:PORT", true, "bmc.test:PORT", "bmc.test")
			})
		t.Run("by IPv6 literal: Host is the bracketed literal and no SNI is sent", func(t *testing.T) {
			check(t, "[::1]:PORT", true, "[::1]:PORT", "")
		})
		t.Run("an upstream URL with user information is refused at start, nothing sent", func(t *testing.T) {
			for _, user := range []*url.Userinfo{url.UserPassword("admin", "secret"), url.User("admin")} {
				refusedStart(t, func(p *record.Proxy) { p.Upstream.User = user })
			}
		})
		t.Run("by host name on the default port: Host without a port", func(t *testing.T) {
			check(t, "bmc.test", true, "bmc.test", "bmc.test")
		})
		t.Run("by IP literal: Host is the literal and no SNI is sent", func(t *testing.T) {
			check(t, "HOST:PORT", false, "HOST:PORT", "")
		})
	})
	t.Run("T-REC-213", func(t *testing.T) {
		t.Run("a client that closes has its upstream closed with no time passing, the others kept; never more upstreams "+
			"than clients and the role read", func(t *testing.T) {
			held := answer("GET", "/redfish/v1/Held", 200, `{}`, jsonType)
			held.Respond.Delay = time.Hour
			r := newRig(t, authScript(held), nil)
			const clients = 3
			conns := make([]net.Conn, clients)
			for i := range conns {
				conns[i] = r.dial()
				held := get("/redfish/v1/Held", r.run.Addr(), basic(acctUser, acctPassword))
				send(t, conns[i], held)
			}
			for range clients {
				r.bmc.held(t, time.Hour)
			}
			at := r.clk.Now()
			conns[0].Close()
			byConn := map[int]bool{}
			for _, e := range r.bmc.Log() {
				byConn[e.ConnID] = true
			}
			r.bmc.waitEvents(t, "an upstream closed", func(ev []stubbmc.ConnEvent) bool {
				return slices.ContainsFunc(ev, func(e stubbmc.ConnEvent) bool { return e.Kind == stubbmc.EventClose })
			})
			var closed []stubbmc.ConnEvent
			for _, e := range r.bmc.Events() {
				if e.Kind == stubbmc.EventClose {
					closed = append(closed, e)
				}
			}
			if len(closed) != 1 || closed[0].By != stubbmc.SideClient || !byConn[closed[0].ConnID] {
				t.Fatalf("closes %+v, want one upstream closed by the proxy", closed)
			}
			verdict(t, stubbmc.ClosedWithin(r.bmc.Events(), closed[0].ConnID, at, 0))
			// The others' upstreams were kept: their held answers still reach them.
			r.clk.Advance(time.Hour)
			for _, c := range conns[1:] {
				if got, err := talk(t, c, ""); err != nil || !bytes.HasPrefix(got, []byte("HTTP/1.1 200 ")) {
					t.Errorf("a client that stayed: %.40q (%v), want the stub's 200", got, err)
				}
			}
			r.bmc.roleDone(t)
			r.stop()
			verdict(t, stubbmc.MaxConcurrent(r.bmc.Events(), clients+1))
		})
	})
	t.Run("T-REC-214", func(t *testing.T) {
		t.Run("a drain longer than the hold: both finish, the upload whole, new clients refused, the stop recorded, exit 0",
			func(t *testing.T) {
				d := startDraining(t, 10*time.Minute, time.Minute, nil)
				d.clk.Advance(5 * time.Second)
				d.signal(t)
				// A request the client sends behind the held one after the signal is never relayed.
				send(t, d.del, keptGet("/redfish/v1/Systems", d.run.Addr()))
				if got := d.finishUpload(t); !bytes.HasPrefix(got, []byte("HTTP/1.1 202 ")) {
					t.Errorf("the upload: %.60q", got)
				}
				d.clk.Advance(d.hold)
				if got, err := talk(t, d.del, ""); err != nil || !bytes.HasPrefix(got, []byte("HTTP/1.1 204 ")) ||
					bytes.Count(got, []byte("HTTP/1.1 ")) != 1 {
					t.Errorf("the DELETE: %.60q (%v), want the stub's 204 alone, then the end", got, err)
				}
				behind := stubbmc.Match{Method: "GET", Path: "/redfish/v1/Systems"}
				verdict(t, stubbmc.NoneMatched(d.bmc.Log(), behind))
				tr, e := d.ended(t)
				d.uploadArrived(t)
				if tr.Stop == nil || len(tr.Stop.Cut) != 0 || tr.Stop.T != 5 {
					t.Errorf("stop %+v, want one at 5s that cut nothing", tr.Stop)
				}
				wantStatus(t, tr, "DELETE", d.deleteTarget, trace.Status{Code: 204})
				wantExit(t, e, 0)
			})
		t.Run("a drain shorter than the hold: the DELETE cut at the deadline and named, new clients refused, exit 13",
			func(t *testing.T) {
				d := startDraining(t, time.Minute, 10*time.Minute, nil)
				d.signal(t)
				if got := d.finishUpload(t); !bytes.HasPrefix(got, []byte("HTTP/1.1 202 ")) {
					t.Errorf("the upload: %.60q", got)
				}
				d.clk.Advance(d.drain)
				if got, err := talk(t, d.del, ""); !isReset(err) || len(got) != 0 {
					t.Errorf("the DELETE: %.60q (%v), want a reset", got, err)
				}
				tr, e := d.ended(t)
				d.uploadArrived(t)
				if tr.Stop == nil || !slices.Equal(tr.Stop.Cut, []int{seqOf(t, tr, "DELETE", d.deleteTarget)}) ||
					tr.Stop.CutMore != 0 {
					t.Errorf("stop %+v, want it to name the DELETE", tr.Stop)
				}
				wantStatus(t, tr, "DELETE", d.deleteTarget, trace.Status{Failure: trace.Timeout})
				wantExit(t, e, 13)
			})
		t.Run("a second signal cuts what remains at once", func(t *testing.T) {
			cut := make(chan struct{})
			d := startDraining(t, 10*time.Minute, time.Hour, cut)
			d.signal(t)
			close(cut)
			if _, err := talk(t, d.del, ""); !isReset(err) {
				t.Errorf("the DELETE: %v, want a reset", err)
			}
			if _, err := talk(t, d.upload, ""); !isReset(err) {
				t.Errorf("the upload: %v, want a reset", err)
			}
			tr, e := d.ended(t)
			want := []int{seqOf(t, tr, "POST", uploadPath), seqOf(t, tr, "DELETE", d.deleteTarget)}
			if tr.Stop == nil || !sameSet(tr.Stop.Cut, want) {
				t.Errorf("stop %+v, want it to name the upload and the DELETE", tr.Stop)
			}
			cutRecorded(t, tr)
			wantExit(t, e, 13)
		})
		t.Run("a cut before any stop changes nothing: the run serves on, and its stop drains in full, exit 0",
			func(t *testing.T) {
				held := answer("GET", "/redfish/v1/Held", 200, `{}`)
				held.Respond.Delay = time.Minute
				cut := make(chan struct{})
				r := setup(t, script(held))
				timers := watchTimers(r)
				r.proxy.Drain, r.proxy.Cut = time.Hour, cut
				r.start()
				close(cut)
				answered(t, r, get("/redfish/v1/", r.run.Addr()), 200)
				c := r.sent(get("/redfish/v1/Held", r.run.Addr()))
				r.bmc.held(t, time.Minute)
				r.clk.Advance(2 * time.Second)
				r.cancel()
				armed(t, timers, time.Hour)
				r.clk.Advance(time.Minute)
				if got, err := talk(t, c, ""); err != nil || !bytes.HasPrefix(got, []byte("HTTP/1.1 200 ")) {
					t.Errorf("the held GET: %.40q (%v), want the stub's 200", got, err)
				}
				tr, e := r.runEnded()
				if tr.Stop == nil || tr.Stop.T != 2 || len(tr.Stop.Cut) != 0 || e.code != 0 {
					t.Errorf("stop %+v, exit %d; want one at 2s that cut nothing, and 0", tr.Stop, e.code)
				}
			})
		t.Run("tyto record: TERM drains, a second TERM cuts the held request: exit 13, the stop line names it; the "+
			"fingerprint on stderr is the one presented", commandCut)
		t.Run("tyto record: TERM with nothing in flight ends at once, exit 0, a stop line that cuts nothing", commandStop)
		t.Run("with no drain given the deadline is the default", func(t *testing.T) {
			d := startDraining(t, 0, time.Hour, nil)
			d.cancel()
			armed(t, d.timers, record.DefaultDrain)
		})
		t.Run("a stop with nothing in flight ends at once with an empty stop line, exit 0", func(t *testing.T) {
			r := newRig(t, script(), nil)
			okExchange(t, r, get("/redfish/v1/", r.run.Addr()))
			r.clk.Advance(7 * time.Second)
			tr := r.finish()
			if tr.Stop == nil || len(tr.Stop.Cut) != 0 || tr.Stop.T != 7 {
				t.Errorf("stop %+v, want one at 7s that cut nothing", tr.Stop)
			}
		})
		t.Run("slow peers are cut at the deadline: a client that stops reading, a trickling answer, a stalled upload",
			func(t *testing.T) {
				big := answer("GET", "/redfish/v1/Big", 200, strings.Repeat("b", 48<<20))
				trickle := answer("GET", "/redfish/v1/Trickle", 200, strings.Repeat("t", 100))
				trickle.Respond.Trickle = &stubbmc.Trickle{Bytes: 10, Every: time.Hour}
				r := setup(t, script(big, trickle, answer("POST", uploadPath, 202, `{}`)))
				timers := watchTimers(r)
				r.proxy.Drain = time.Minute
				r.start()
				r.sent(get("/redfish/v1/Big", r.run.Addr()))
				reading(r.sent(get("/redfish/v1/Trickle", r.run.Addr())))
				r.bmc.held(t, time.Hour)
				r.sent(fmt.Sprintf("POST %s HTTP/1.1\r\nHost: %s\r\nContent-Length: 1000\r\n\r\n%s", uploadPath, r.run.Addr(),
					strings.Repeat("u", 500)))
				r.bmc.waitLog(t, "every request at the stub", func(log []stubbmc.Entry) bool {
					return len(log) == 3 && slices.ContainsFunc(log, func(e stubbmc.Entry) bool { return e.BodyLen == 500 })
				})
				r.cancel()
				armed(t, timers, time.Minute)
				r.clk.Advance(time.Minute)
				tr, e := r.runEnded()
				want := []int{seqOf(t, tr, "GET", "/redfish/v1/Big"), seqOf(t, tr, "GET", "/redfish/v1/Trickle"),
					seqOf(t, tr, "POST", uploadPath)}
				if tr.Stop == nil || !sameSet(tr.Stop.Cut, want) {
					t.Errorf("stop %+v, want it to name all three", tr.Stop)
				}
				cutRecorded(t, tr)
				wantExit(t, e, 13)
				r.bmc.waitEvents(t, "every upstream closed", func(ev []stubbmc.ConnEvent) bool {
					n := 0
					for _, e := range ev {
						if e.Kind == stubbmc.EventClose {
							n++
						}
					}
					return n == 3
				})
			})
	})
}

// cutRecorded checks each request the stop names as cut has a line recorded timeout, and only those.
func cutRecorded(t *testing.T, tr *trace.Trace) {
	t.Helper()
	for _, l := range tr.Lines {
		timedOut := l.Status == (trace.Status{Failure: trace.Timeout})
		if named := slices.Contains(tr.Stop.Cut, l.Seq); named != timedOut {
			t.Errorf("%s %s recorded %+v, named as cut %v", l.Method, l.RawPath, l.Status, named)
		}
	}
}

func sameSet(a, b []int) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}
