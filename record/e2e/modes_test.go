// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"context"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/record"
	"github.com/sineferro/tyto/testing/stubbmc"
	"github.com/sineferro/tyto/testing/testkit"
)

// refusedStart checks a proxy edit leaves is refused at start as a usage error, writing and sending nothing.
func refusedStart(t *testing.T, edit func(*record.Proxy)) {
	t.Helper()
	r := setup(t, script())
	edit(r.proxy)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	run, err := r.proxy.Start(ctx)
	if err == nil {
		cancel()
		run.Wait()
		t.Fatal("Start took it")
	}
	if code := exit.Code(err); code != int(exit.Usage) {
		t.Errorf("the refusal exits %d (%v), want %d", code, err, exit.Usage)
	}
	if entries, err := os.ReadDir(r.out); err != nil || len(entries) != 0 {
		t.Errorf("the refused start left %d entries in the output (%v)", len(entries), err)
	}
	if events := r.bmc.Events(); len(events) != 0 {
		t.Errorf("the refused start opened %d upstream connections", len(events))
	}
}

// patched sends a PATCH through the run and checks the stub got it.
func patched(t *testing.T, r *rig) {
	t.Helper()
	okExchange(t, r, request("PATCH", system, r.run.Addr(), `{"AssetTag":"x"}`, "Content-Type: application/json"))
	verdict(t, stubbmc.Exactly(r.bmc.Log(), []stubbmc.Req{{Method: "PATCH", Target: system}}))
}

// commandTrace reads the trace a command run left at out.
func commandTrace(t *testing.T, out string) *trace.Trace {
	t.Helper()
	atRest(t, out)
	return readTrace(t, out)
}

func TestModes(t *testing.T) {
	t.Run("T-REC-200", func(t *testing.T) {
		t.Run("no mode is local: a PATCH reaches the stub and the header says local", func(t *testing.T) {
			for _, m := range []record.Mode{"", record.ModeLocal} {
				r := newRig(t, script(), func(p *record.Proxy) { p.Mode = m })
				patched(t, r)
				if tr := r.finish(); tr.Header.Mode != "local" {
					t.Errorf("mode %q recorded as %q", m, tr.Header.Mode)
				}
			}
		})
		t.Run("service on the same loopback address is refused at start: not built, nothing written or sent",
			func(t *testing.T) {
				refusedStart(t, func(p *record.Proxy) { p.Mode = record.ModeService })
			})
		t.Run("a mode that is neither is refused at start", func(t *testing.T) {
			for _, m := range []record.Mode{"Local", "both", "local ", "observe"} {
				refusedStart(t, func(p *record.Proxy) { p.Mode = m })
			}
		})
		t.Run("tyto record with no --mode runs local and forwards a PATCH", func(t *testing.T) {
			b, out := serveStub(t, script(answer("PATCH", system, 200, `{}`)), newDriven()), outPath(t)
			inv, at := serveCommand(t, recordArgs(b.Addr(), out, "--intent", "write")...)
			got := sendTo(t, at, request("PATCH", system, at, `{"AssetTag":"x"}`, "Content-Type: application/json"))
			if !strings.HasPrefix(string(got), "HTTP/1.1 200 ") {
				t.Errorf("the PATCH: %q", firstLine(string(got)))
			}
			verdict(t, stubbmc.Exactly(b.Log(), []stubbmc.Req{{Method: "PATCH", Target: system}}))
			inv.stopped(t, 0)
			if tr := commandTrace(t, out); tr.Header.Mode != "local" || tr.Header.Intent != "write" {
				t.Errorf("header mode %q intent %q, want local and write", tr.Header.Mode, tr.Header.Intent)
			}
		})
		t.Run("tyto record --mode service, or a mode it does not know, exits 2 and writes and sends nothing",
			func(t *testing.T) {
				for _, mode := range []string{"service", "Service", "bogus", ""} {
					refusedCommand(t, serveStub(t, script(), newDriven()), outPath(t), "--mode", mode)
				}
			})
	})
	t.Run("T-REC-201", func(t *testing.T) {
		// A port free on every address, so a refusal cannot be a bind that failed for another reason.
		l, err := net.Listen("tcp", ":0")
		testkit.Must(t, err)
		port := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
		l.Close()
		elsewhere := []string{"0.0.0.0:" + port, "[::]:" + port, ":" + port, "192.0.2.1:" + port, "localhost:" + port,
			"bmc.example:" + port, "[::ffff:192.0.2.1]:" + port, "[::ffff:0.0.0.0]:" + port}
		t.Run("a listen address that is not loopback is refused at start with nothing bound, written or sent",
			func(t *testing.T) {
				// localhost resolves to loopback alone here, so its refusal is for being a name.
				addrs, err := net.LookupHost("localhost")
				if err != nil || len(addrs) == 0 {
					t.Fatalf("localhost resolves to %q (%v)", addrs, err)
				}
				for _, a := range addrs {
					if ip := net.ParseIP(a); ip == nil || !ip.IsLoopback() {
						t.Fatalf("localhost resolves to %s, not loopback", a)
					}
				}
				// Binds are counted rather than the freed port probed afterwards, which another process may take.
				binds := bindCounter(t)
				for _, at := range elsewhere {
					refusedStart(t, func(p *record.Proxy) { p.Listen = at })
				}
				if n := binds(); n > 0 {
					t.Errorf("%d binds attempted for refused listen addresses, want none", n)
				}
			})
		t.Run("any loopback address is taken", func(t *testing.T) {
			binds := bindCounter(t)
			loopback := []string{"127.0.0.1:0", "127.0.0.2:0", "127.255.255.254:0", "[::1]:0"}
			for _, at := range loopback {
				r := newRig(t, script(), func(p *record.Proxy) { p.Listen = at })
				okExchange(t, r, get("/redfish/v1/", r.run.Addr()))
				r.finish()
			}
			if n := binds(); n >= 0 && n != len(loopback) {
				t.Errorf("%d binds for %d loopback listen addresses", n, len(loopback))
			}
		})
		t.Run("tyto record --listen not on loopback exits 2 and writes and sends nothing", func(t *testing.T) {
			for _, at := range elsewhere {
				refusedCommand(t, serveStub(t, script(), newDriven()), outPath(t), "--listen", at)
			}
		})
	})
	t.Run("T-REC-203", func(t *testing.T) {
		t.Run("in local mode every request of the read-only script reaches the stub in order, exit 0", func(t *testing.T) {
			body, contentType, _ := multipart(64<<10, "FW")
			creds := basic(acctUser, acctPassword)
			r := newRig(t, authScript(accounts(accountsPath+"/1"), account(accountsPath+"/1", acctUser, acctRole)), nil)
			status, token := login(t, r, acctUser, acctPassword)
			if status != 201 {
				t.Fatalf("the create: %d", status)
			}
			r.bmc.roleDone(t)
			sends := []struct{ method, target, body string }{
				{"GET", system, ""},
				{"HEAD", system, ""},
				{"PATCH", system, `{"AssetTag":"x"}`},
				{"PUT", system, `{"AssetTag":"y"}`},
				{"OPTIONS", system, ""},
				{"POST", system + "/Actions/ComputerSystem.Reset", `{"ResetType":"On"}`},
				{"POST", uploadPath, string(body)},
				{"POST", "/redfish/v1/Systems", `{}`},
				{"DELETE", sessionsPath + "/99", ""},
				{"BREW", system, ""},
				{"DELETE", sessionsPath + "/1", ""},
			}
			want := []stubbmc.Req{{Method: "POST", Target: sessionsPath}}
			seen := map[string]int{}
			for _, s := range sends {
				extra := []string{creds, "X-Auth-Token: " + token}
				if s.target == uploadPath {
					extra = append(extra, "Content-Type: "+contentType)
				}
				got := okExchange(t, r, request(s.method, s.target, r.run.Addr(), s.body, extra...))
				seen[s.method+" "+s.target] = statusOf(t, got)
				want = append(want, stubbmc.Req{Method: s.method, Target: s.target})
			}
			tr := r.finish()
			var clients []stubbmc.Entry
			for _, e := range r.bmc.Log() {
				if !strings.HasPrefix(e.Target, accountsPath) {
					clients = append(clients, e)
				}
				if e.Target == uploadPath && (e.BodyLen != len(body) || e.BodySHA256 != sum(body)) {
					t.Errorf("the upload reached the stub as %d bytes, hash %s", e.BodyLen, e.BodySHA256)
				}
			}
			verdict(t, stubbmc.Exactly(clients, want))
			if own := len(proxyLines(tr)); len(tr.Lines) != 1+len(sends)+own || own != 2 {
				t.Errorf("%d lines, %d of them the role read's; want the create, %d sends and 2", len(tr.Lines), own, len(sends))
			}
			for _, s := range sends {
				if l := lineFor(t, tr, s.method, s.target); l.Status != (trace.Status{Code: seen[s.method+" "+s.target]}) {
					t.Errorf("%s %s recorded %+v, the client saw %d", s.method, s.target, l.Status, seen[s.method+" "+s.target])
				}
			}
		})
	})
}

func TestIntent(t *testing.T) {
	t.Run("an intent is required: none, or one not declared, is refused at start", func(t *testing.T) {
		for _, in := range []record.Intent{"", "readonly", "Write", "read-write"} {
			refusedStart(t, func(p *record.Proxy) { p.Intent = in })
		}
	})
	t.Run("tyto record --intent read-only records it", func(t *testing.T) {
		b, out := serveStub(t, script(), newDriven()), outPath(t)
		inv, at := serveCommand(t, recordArgs(b.Addr(), out, "--intent", "read-only")...)
		sendTo(t, at, get("/redfish/v1/", at))
		inv.stopped(t, 0)
		if tr := commandTrace(t, out); tr.Header.Intent != "read-only" {
			t.Errorf("intent %q, want read-only", tr.Header.Intent)
		}
	})
}
