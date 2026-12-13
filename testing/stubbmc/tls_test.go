// SPDX-License-Identifier: BSD-3-Clause

package stubbmc_test

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/testing/stubbmc"
)

// writeCert writes name.crt and name.key into dir and returns the certificate's DER.
func writeCert(t *testing.T, dir, name string) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name},
		NotBefore: epoch.Add(-time.Hour), NotAfter: epoch.Add(24 * time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	for file, block := range map[string]*pem.Block{
		name + ".crt": {Type: "CERTIFICATE", Bytes: der},
		name + ".key": {Type: "PRIVATE KEY", Bytes: keyDER},
	} {
		if err := os.WriteFile(filepath.Join(dir, file), pem.EncodeToMemory(block), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return der
}

func sha256Hex(der []byte) string {
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:])
}

func cn(der []byte) string {
	c, err := x509.ParseCertificate(der)
	if err != nil {
		return "an unparseable certificate"
	}
	return "CN=" + c.Subject.CommonName
}

func dialSNI(t *testing.T, addr, sni string) *tls.Conn {
	t.Helper()
	cfg := insecure.Clone()
	cfg.ServerName = sni
	c, err := tls.DialWithDialer(&net.Dialer{Timeout: failsafe}, "tcp", addr, cfg)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { c.Close() })
	if err := c.SetDeadline(time.Now().Add(failsafe)); err != nil {
		t.Fatal(err)
	}
	return c
}

func presented(c *tls.Conn) []byte { return c.ConnectionState().PeerCertificates[0].Raw }

func handshakeOf(t *testing.T, events []stubbmc.ConnEvent, conn int) stubbmc.ConnEvent {
	t.Helper()
	i := slices.IndexFunc(events, func(e stubbmc.ConnEvent) bool { return e.ConnID == conn && e.Kind == stubbmc.EventHandshake })
	if i < 0 {
		t.Fatalf("connection %d has no handshake event in %+v", conn, events)
	}
	return events[i]
}

func TestCertificateSwap(t *testing.T) {
	t.Run("T-STUB-200", func(t *testing.T) {
		t.Run("at a request ordinal, from files", func(t *testing.T) {
			dir := t.TempDir()
			a, b := writeCert(t, dir, "a"), writeCert(t, dir, "b")
			pairs := make([]*tls.Certificate, 2)
			for i, name := range []string{"a", "b"} {
				pair, err := tls.LoadX509KeyPair(filepath.Join(dir, name+".crt"), filepath.Join(dir, name+".key"))
				if err != nil {
					t.Fatal(err)
				}
				pairs[i] = &pair
			}
			sc := &stubbmc.Script{TLS: &stubbmc.TLS{Cert: pairs[0], Swap: &stubbmc.Swap{Ordinal: 4, Cert: pairs[1]}}}
			s := startScript(t, sc, clock.NewDriven(epoch))

			// Requests 1 to 3 share the first connection and the second opens after request 2, so the
			// swap at request 4 counts requests, not connections, with a handshake on either side of it.
			first := dial(t, s.Addr())
			br := bufio.NewReader(first)
			keepAlive := func() {
				t.Helper()
				send(t, first, "GET /redfish/v1 HTTP/1.1\r\nHost: stub\r\n\r\n")
				resp, err := http.ReadResponse(br, nil)
				if err != nil {
					t.Fatal(err)
				}
				resp.Body.Close()
			}
			keepAlive()
			keepAlive()
			seen := map[int][]byte{1: presented(first), 2: presented(dial(t, s.Addr()))}
			keepAlive()
			for conn := 3; conn <= 4; conn++ {
				c := dial(t, s.Addr())
				seen[conn] = presented(c)
				send(t, c, request("GET", "/redfish/v1", ""))
				if _, err := io.ReadAll(c); err != nil {
					t.Fatalf("connection %d: %v", conn, err)
				}
			}
			// A TLS 1.3 client finishes its handshake before the stub reads its Finished, so the stub's
			// record of a handshake can trail the client's view of it.
			events := waitEvents(t, s, "four handshakes", func(e []stubbmc.ConnEvent) bool {
				return sawEvent(1, stubbmc.EventHandshake)(e) && sawEvent(2, stubbmc.EventHandshake)(e) &&
					sawEvent(3, stubbmc.EventHandshake)(e) && sawEvent(4, stubbmc.EventHandshake)(e)
			})
			for conn, want := range map[int][]byte{1: a, 2: a, 3: b, 4: b} {
				if !slices.Equal(seen[conn], want) {
					t.Errorf("connection %d's handshake presented %s, want %s", conn, cn(seen[conn]), cn(want))
				}
				if got := handshakeOf(t, events, conn).Fingerprint; got != sha256Hex(seen[conn]) {
					t.Errorf("connection %d's handshake event has fingerprint %s, want %s", conn, got, sha256Hex(seen[conn]))
				}
			}
		})

		t.Run("at a driven time, to a file", func(t *testing.T) {
			dir := t.TempDir()
			b := writeCert(t, dir, "b")
			pair, err := tls.LoadX509KeyPair(filepath.Join(dir, "b.crt"), filepath.Join(dir, "b.key"))
			if err != nil {
				t.Fatal(err)
			}
			d := clock.NewDriven(epoch)
			s := startScript(t, &stubbmc.Script{TLS: &stubbmc.TLS{Swap: &stubbmc.Swap{At: 10 * time.Second, Cert: &pair}}}, d)
			d.Advance(10*time.Second - time.Nanosecond)
			if got := presented(dialSNI(t, s.Addr(), "")); slices.Equal(got, b) {
				t.Fatal("a nanosecond before the swap time, the swap's certificate")
			}
			d.Advance(time.Nanosecond)
			if got := presented(dialSNI(t, s.Addr(), "")); !slices.Equal(got, b) {
				t.Fatalf("at the swap time: %s, want %s", cn(got), cn(b))
			}
		})

		t.Run("at a driven time, generated", func(t *testing.T) {
			// Far from the wall clock, so a certificate dated from it would show.
			start := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
			d := clock.NewDriven(start.Add(-time.Minute))
			s := stubbmc.New(&stubbmc.Script{TLS: &stubbmc.TLS{Swap: &stubbmc.Swap{At: 10 * time.Second}}}, d)
			d.Advance(time.Minute) // at runs from Start, not New
			if err := s.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { s.Close() })
			initial := presented(dialSNI(t, s.Addr(), ""))
			d.Advance(10*time.Second - time.Nanosecond)
			if before := presented(dialSNI(t, s.Addr(), "")); !slices.Equal(before, initial) {
				t.Fatalf("a nanosecond before the swap: %s, want the certificate presented at the start", cn(before))
			}

			raw, err := net.DialTimeout("tcp", s.Addr(), failsafe)
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Close()
			waitEvents(t, s, "the third open", sawEvent(3, stubbmc.EventOpen))
			d.Advance(time.Nanosecond)
			late := tls.Client(raw, insecure)
			if err := late.SetDeadline(time.Now().Add(failsafe)); err != nil {
				t.Fatal(err)
			}
			if err := late.Handshake(); err != nil {
				t.Fatal(err)
			}
			swapped := presented(late)
			if slices.Equal(swapped, initial) {
				t.Fatal("a connection accepted before the swap time but handshaking at it saw the first certificate")
			}
			if after := presented(dialSNI(t, s.Addr(), "")); !slices.Equal(after, swapped) {
				t.Fatalf("after the swap: %s, then %s", cn(swapped), cn(after))
			}
			for name, der := range map[string][]byte{"first": initial, "second": swapped} {
				c, err := x509.ParseCertificate(der)
				if err != nil {
					t.Fatal(err)
				}
				if c.NotBefore.After(start) || !c.NotAfter.After(start) || c.NotAfter.After(start.AddDate(1, 0, 0)) {
					t.Errorf("%s certificate valid %v to %v, want a span around the driven start %v", name, c.NotBefore,
						c.NotAfter, start)
				}
			}
			got := eventsOf(waitEvents(t, s, "the third handshake", sawEvent(3, stubbmc.EventHandshake)), 3)
			if len(got) < 2 || !got[0].At.Equal(start.Add(10*time.Second-time.Nanosecond)) ||
				!got[1].At.Equal(start.Add(10*time.Second)) {
				t.Fatalf("connection 3: %+v, want its open a nanosecond before the swap and its handshake at it", got)
			}
		})
	})
}

func TestTLSFacts(t *testing.T) {
	t.Run("T-STUB-201", func(t *testing.T) {
		s, _ := start(t, mockupScript())
		named := presented(dialSNI(t, s.Addr(), "bmc.example"))
		unnamed := presented(dialSNI(t, s.Addr(), "")) // an IP literal, so no SNI
		events := waitEvents(t, s, "both handshakes", func(e []stubbmc.ConnEvent) bool {
			return sawEvent(1, stubbmc.EventHandshake)(e) && sawEvent(2, stubbmc.EventHandshake)(e)
		})
		if e := handshakeOf(t, events, 1); e.SNI != "bmc.example" || e.Fingerprint != sha256Hex(named) {
			t.Errorf("with SNI: %q, %s; want bmc.example and %s", e.SNI, e.Fingerprint, sha256Hex(named))
		}
		if e := handshakeOf(t, events, 2); e.SNI != "" || e.Fingerprint != sha256Hex(unnamed) {
			t.Errorf("without SNI: %q, %s; want none and %s", e.SNI, e.Fingerprint, sha256Hex(unnamed))
		}
	})
}

func TestConnectionEvents(t *testing.T) {
	t.Parallel()
	t.Run("T-STUB-202", func(t *testing.T) {
		t.Run("each kind of connection", func(t *testing.T) {
			sc := timingScript()
			sc.Connections = []stubbmc.ConnRule{{Ordinal: 6, Fault: stubbmc.ConnReset}, {Ordinal: 7, Fault: stubbmc.ConnTLSFail},
				{Ordinal: 8, Fault: stubbmc.ConnSilent}}
			d := clock.NewDriven(epoch)
			s := startScript(t, sc, d)

			c := dial(t, s.Addr())
			send(t, c, "GET /redfish/v1 HTTP/1.1\r\nHost: stub\r\n\r\n")
			resp, err := http.ReadResponse(bufio.NewReader(c), nil)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			d.Advance(7 * time.Second)
			c.Close()
			want := []stubbmc.ConnEvent{
				{ConnID: 1, Kind: stubbmc.EventOpen, At: epoch},
				{ConnID: 1, Kind: stubbmc.EventHandshake, At: epoch, Fingerprint: sha256Hex(presented(c))},
				{ConnID: 1, Kind: stubbmc.EventClose, At: epoch.Add(7 * time.Second), By: stubbmc.SideClient},
			}
			if got := closed(t, s, 1); !slices.Equal(got, want) {
				t.Fatalf("connection 1: %+v, want %+v", got, want)
			}
			if l := s.Log(); len(l) != 1 || l[0].ConnID != 1 || !l[0].Arrived.Equal(epoch) {
				t.Fatalf("log %+v, want the one request on connection 1 between its open and close", l)
			}

			rawExchange(t, s.Addr(), get("/redfish/v1")) // Connection: close, so the stub ends it
			if got := closed(t, s, 2); len(got) != 3 || got[2].By != stubbmc.SideStub {
				t.Fatalf("connection 2: %+v, want open, handshake and a close by the stub", got)
			}

			c = dial(t, s.Addr())
			send(t, c, get("/redfish/v1/Delayed"))
			armed(t, d, 1)
			c.Close()
			if got := closed(t, s, 3); len(got) != 3 || got[2].By != stubbmc.SideClient {
				t.Fatalf("connection 3, left mid-response: %+v, want a close by the client", got)
			}

			raw, err := net.DialTimeout("tcp", s.Addr(), failsafe)
			if err != nil {
				t.Fatal(err)
			}
			waitEvents(t, s, "the plain TCP open", sawEvent(4, stubbmc.EventOpen))
			raw.Close()
			noTLS := []stubbmc.ConnEvent{
				{ConnID: 4, Kind: stubbmc.EventOpen, At: d.Now()},
				{ConnID: 4, Kind: stubbmc.EventClose, At: d.Now(), By: stubbmc.SideClient},
			}
			if got := closed(t, s, 4); !slices.Equal(got, noTLS) {
				t.Fatalf("connection 4, without TLS: %+v, want %+v", got, noTLS)
			}

			// A client that verifies refuses the self-signed certificate, so it hangs up mid-handshake.
			if _, err := tls.DialWithDialer(&net.Dialer{Timeout: failsafe}, "tcp", s.Addr(), &tls.Config{}); err == nil {
				t.Fatal("a verifying client accepted the self-signed certificate")
			}
			aborted := []stubbmc.ConnEvent{
				{ConnID: 5, Kind: stubbmc.EventOpen, At: d.Now()},
				{ConnID: 5, Kind: stubbmc.EventClose, At: d.Now(), By: stubbmc.SideClient},
			}
			if got := closed(t, s, 5); !slices.Equal(got, aborted) {
				t.Fatalf("connection 5, aborted mid-handshake: %+v, want %+v", got, aborted)
			}

			// reset, tls-fail, silent
			for i, by := range []stubbmc.Side{stubbmc.SideStub, stubbmc.SideClient, stubbmc.SideClient} {
				conn := 6 + i
				// silent never answers, so its dial is held only briefly.
				if dialErr(s.Addr(), 200*time.Millisecond) == nil {
					t.Fatalf("connection %d, under a fault, completed a handshake", conn)
				}
				want := []stubbmc.ConnEvent{
					{ConnID: conn, Kind: stubbmc.EventOpen, At: d.Now()},
					{ConnID: conn, Kind: stubbmc.EventClose, At: d.Now(), By: by},
				}
				if got := closed(t, s, conn); !slices.Equal(got, want) {
					t.Errorf("connection %d: %+v, want %+v", conn, got, want)
				}
			}
		})

		t.Run("refused handshakes", func(t *testing.T) {
			s, _ := start(t, mockupScript())
			raw, err := net.DialTimeout("tcp", s.Addr(), failsafe)
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Close()
			if err := raw.SetDeadline(time.Now().Add(failsafe)); err != nil {
				t.Fatal(err)
			}
			if _, err := io.WriteString(raw, "GET /redfish/v1 HTTP/1.1\r\nHost: stub\r\n\r\n"); err != nil {
				t.Fatal(err)
			}
			if _, err := io.ReadAll(raw); isTimeout(err) {
				t.Fatal("a plain-HTTP client waiting on the stub was never let go")
			}
			old := insecure.Clone()
			old.MinVersion, old.MaxVersion = tls.VersionTLS10, tls.VersionTLS10
			if _, err := tls.DialWithDialer(&net.Dialer{Timeout: failsafe}, "tcp", s.Addr(), old); err == nil {
				t.Fatal("a TLS 1.0 client completed a handshake")
			}
			for conn := 1; conn <= 2; conn++ {
				if got := closed(t, s, conn); len(got) != 2 || got[1].By != stubbmc.SideStub {
					t.Errorf("connection %d: %+v, want open and a close by the stub, no handshake", conn, got)
				}
			}
		})

		t.Run("the side that ends each", func(t *testing.T) {
			const (
				readsToEnd    = iota // the client waits for the stub to end it
				leaves               // the client hangs up once the request is logged
				leavesWaiting        // the client hangs up while a wait is armed
			)
			req := func(method, path, extra string) string {
				return method + " " + path + " HTTP/1.1\r\nHost: stub\r\n" + extra + "\r\n"
			}
			for _, c := range []struct {
				name   string
				req    string
				logged int
				how    int
				by     stubbmc.Side
			}{
				{"a malformed request", "NOT HTTP\r\n\r\n", 1, readsToEnd, stubbmc.SideStub},
				{"reset", req("GET", "/reset", ""), 1, readsToEnd, stubbmc.SideStub},
				{"reset-mid-body", req("GET", "/mid", ""), 1, readsToEnd, stubbmc.SideStub},
				{"close-after-headers", req("GET", "/cut", ""), 1, readsToEnd, stubbmc.SideStub},
				{"an unframed response", req("GET", "/unframed", ""), 1, readsToEnd, stubbmc.SideStub},
				{"HTTP/1.0", "GET /framed HTTP/1.0\r\n\r\n", 1, readsToEnd, stubbmc.SideStub},
				{"a hung request", req("GET", "/hang", ""), 1, leaves, stubbmc.SideClient},
				{"a keep-alive request", req("GET", "/framed", ""), 1, leaves, stubbmc.SideClient},
				{"a body cut short", req("POST", "/framed", "Content-Length: 100\r\n") + "abc", 1, leaves, stubbmc.SideClient},
				{"100-continue, then leaving", req("POST", "/framed", "Expect: 100-continue\r\nContent-Length: 100\r\n"), 1,
					leaves, stubbmc.SideClient},
				{"a delay", req("GET", "/delay", ""), 1, leavesWaiting, stubbmc.SideClient},
				{"a trickle", req("GET", "/trickle", ""), 1, leavesWaiting, stubbmc.SideClient},
				{"a repeat", req("GET", "/repeat", ""), 1, leavesWaiting, stubbmc.SideClient},
				{"a delay before reset-mid-body", req("GET", "/late-mid", ""), 1, leavesWaiting, stubbmc.SideClient},
				{"a delay with a request pipelined behind it", req("GET", "/delay", "") + req("GET", "/framed", ""), 2,
					leavesWaiting, stubbmc.SideClient},
			} {
				t.Run(c.name, func(t *testing.T) {
					s, d := start(t, sidesScript())
					conn := dial(t, s.Addr())
					send(t, conn, c.req)
					waitLog(t, s, c.logged)
					switch c.how {
					case readsToEnd:
						_, _ = io.ReadAll(conn)
					case leavesWaiting:
						armed(t, d, 1)
						conn.Close()
					case leaves:
						conn.Close()
					}
					got := closed(t, s, 1)
					if last := got[len(got)-1]; last.By != c.by {
						t.Errorf("closed by %s, want %s", last.By, c.by)
					}
					if n := d.Waiters(); n != 0 {
						t.Errorf("%d timers pending once the connection closed", n)
					}
				})
			}
		})
	})
}

func TestCloseEndsConnectionsOnTheStubSide(t *testing.T) {
	s, _ := start(t, mockupScript())
	dial(t, s.Addr())
	waitEvents(t, s, "the handshake", sawEvent(1, stubbmc.EventHandshake))
	s.Close()
	if got := eventsOf(s.Events(), 1); len(got) != 3 || got[2].Kind != stubbmc.EventClose || got[2].By != stubbmc.SideStub {
		t.Fatalf("after Close: %+v, want open, handshake and a close by the stub", got)
	}
}

func TestConnectionAssertions(t *testing.T) {
	t.Run("T-STUB-207", func(t *testing.T) {
		s, d := start(t, mockupScript())
		var held []*tls.Conn
		for conn := 1; conn <= 3; conn++ {
			held = append(held, dial(t, s.Addr()))
			waitEvents(t, s, "an open", sawEvent(conn, stubbmc.EventOpen))
		}
		d.Advance(5 * time.Second)
		held[1].Close()
		waitEvents(t, s, "the close", sawEvent(2, stubbmc.EventClose))
		dial(t, s.Addr())
		events := waitEvents(t, s, "a fourth open", sawEvent(4, stubbmc.EventOpen))

		mustHold(t, "MaxConcurrent(3), the fourth opened after a close", stubbmc.MaxConcurrent(events, 3))
		mustBreak(t, "MaxConcurrent(2)", stubbmc.MaxConcurrent(events, 2))
		mustHold(t, "ClosedWithin 5s of the start", stubbmc.ClosedWithin(events, 2, epoch, 5*time.Second))
		mustBreak(t, "ClosedWithin a nanosecond less", stubbmc.ClosedWithin(events, 2, epoch, 5*time.Second-time.Nanosecond))
		mustBreak(t, "ClosedWithin from after the close",
			stubbmc.ClosedWithin(events, 2, epoch.Add(5*time.Second+time.Nanosecond), time.Hour))
		mustBreak(t, "ClosedWithin for a connection still open", stubbmc.ClosedWithin(events, 1, epoch, time.Hour))
	})

	t.Run("on a built log", func(t *testing.T) {
		at := func(s int) time.Time { return epoch.Add(time.Duration(s) * time.Second) }
		events := []stubbmc.ConnEvent{
			{ConnID: 1, Kind: stubbmc.EventOpen, At: at(0)},
			{ConnID: 2, Kind: stubbmc.EventOpen, At: at(0)},
			{ConnID: 2, Kind: stubbmc.EventClose, At: at(1), By: stubbmc.SideStub},
			{ConnID: 3, Kind: stubbmc.EventOpen, At: at(2)},
			{ConnID: 1, Kind: stubbmc.EventClose, At: at(3), By: stubbmc.SideClient},
		}
		mustHold(t, "MaxConcurrent(2), a stub-side close freeing a place", stubbmc.MaxConcurrent(events, 2))
		mustBreak(t, "MaxConcurrent(1) over connections that never handshake", stubbmc.MaxConcurrent(events, 1))
		mustHold(t, "ClosedWithin 0 from the close itself", stubbmc.ClosedWithin(events, 2, at(1), 0))
	})
}

func TestWaitEventsTimesOut(t *testing.T) {
	s, _ := start(t, mockupScript())
	if err := s.WaitEvents(sawEvent(1, stubbmc.EventOpen), 100*time.Millisecond); err == nil {
		t.Fatal("WaitEvents with no connection returned nil, want a timeout")
	}
}
