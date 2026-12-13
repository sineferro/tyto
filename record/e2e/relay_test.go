// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/testing/stubbmc"
	"github.com/sineferro/tyto/testing/testkit"
)

const otherHost = "other-host.example"

// refusedRelay checks raw is answered 400 on the client's connection, which then ends, and returns the answer.
func refusedRelay(t *testing.T, r *rig, raw string) []byte {
	t.Helper()
	got, err := r.exchange(raw)
	if err != nil || !bytes.HasPrefix(got, []byte("HTTP/1.1 400 ")) {
		t.Errorf("%q: %q (%v), want a 400", firstLine(raw), firstLine(string(got)), err)
	}
	if bytes.Contains(got, []byte(otherHost)) || bytes.Contains(got, []byte(r.run.Addr())) {
		t.Errorf("the refusal quotes the request: %q", got)
	}
	return got
}

// relayLines are the trace's lines recorded as refused relays, by method and raw target.
func relayLines(tr *trace.Trace) []string {
	var out []string
	for _, l := range tr.Lines {
		if l.Status == (trace.Status{Failure: trace.RefusedRelay}) {
			out = append(out, string(l.Method))
		}
	}
	return out
}

func TestRelay(t *testing.T) {
	t.Run("T-REC-204", func(t *testing.T) {
		t.Run("CONNECT and another authority in absolute form are refused 400 and never sent; Host is rewritten; exit 4",
			func(t *testing.T) {
				r := newRig(t, script(), nil)
				refusedRelay(t, r, "CONNECT "+otherHost+":443 HTTP/1.1\r\nHost: "+otherHost+":443\r\n\r\n")
				refusedRelay(t, r, get("https://"+otherHost+"/redfish/v1/", otherHost))
				if n := len(r.bmc.Events()); n != 0 {
					t.Errorf("the refused relays opened %d upstream connections", n)
				}
				okExchange(t, r, get("/redfish/v1/", otherHost))
				tr, e := r.stop()
				log := r.bmc.Log()
				testkit.Must(t, stubbmc.Exactly(log, []stubbmc.Req{{Method: "GET", Target: "/redfish/v1/"}}))
				if host, _ := valueOf(log[0].Headers, "Host"); host != r.bmc.Addr() {
					t.Errorf("Host %q at the stub, want %s", host, r.bmc.Addr())
				}
				if got := relayLines(tr); strings.Join(got, " ") != "CONNECT GET" {
					t.Errorf("refused-relay lines %q, want the CONNECT and the absolute GET", got)
				}
				wantExit(t, e, 4)
			})
		t.Run("an absolute target that is not the proxy's own authority is refused", func(t *testing.T) {
			r := newRig(t, script(), nil)
			own := r.run.Addr()
			targets := []string{
				"https://" + own + "@" + otherHost + "/redfish/v1/",
				"http://" + otherHost + "/redfish/v1/",
				otherHost + ":443",
			}
			var bodies [][]byte
			for _, target := range targets {
				got := refusedRelay(t, r, get(target, own))
				_, body, _ := bytes.Cut(got, []byte("\r\n\r\n"))
				bodies = append(bodies, body)
			}
			refusedRelay(t, r, "CONNECT "+own+" HTTP/1.1\r\nHost: "+own+"\r\n\r\n")
			for i, b := range bodies {
				if !bytes.Equal(b, bodies[0]) {
					t.Errorf("the refusal of %q has a body of its own: %q, the first %q", targets[i], b, bodies[0])
				}
			}
			tr, e := r.stop()
			if n := len(r.bmc.Events()); n != 0 {
				t.Errorf("the refusals opened %d upstream connections", n)
			}
			if got := relayLines(tr); len(got) != len(targets)+1 {
				t.Errorf("%d refused-relay lines, want %d", len(got), len(targets)+1)
			}
			if e.code != 4 {
				t.Errorf("the run ended %d, want 4", e.code)
			}
		})
		t.Run("a request pipelined after a refused relay is never read", func(t *testing.T) {
			r := newRig(t, script(), nil)
			c := r.dial()
			got, err := talk(t, c, "CONNECT "+otherHost+":443 HTTP/1.1\r\nHost: "+otherHost+":443\r\n\r\n"+
				get("/redfish/v1/", r.run.Addr()))
			if err != nil || !bytes.HasPrefix(got, []byte("HTTP/1.1 400 ")) || bytes.Count(got, []byte("HTTP/1.1 ")) != 1 {
				t.Errorf("the pipelined pair: %d answers, the first %q (%v); want one 400", bytes.Count(got, []byte("HTTP/1.1 ")),
					firstLine(string(got)), err)
			}
			tr, _ := r.stop()
			if n := len(r.bmc.Log()); n != 0 {
				t.Errorf("%d requests reached the stub", n)
			}
			if len(tr.Lines) != 1 {
				t.Errorf("%d lines, want the CONNECT's alone", len(tr.Lines))
			}
		})
		t.Run("an absolute target naming the proxy's own authority, and OPTIONS *, are forwarded as sent, exit 0",
			func(t *testing.T) {
				r := newRig(t, script(), nil)
				target := "https://" + r.run.Addr() + "/redfish/v1/"
				upper := "HTTPS://" + r.run.Addr() + "/redfish/v1/Systems"
				okExchange(t, r, get(target, r.run.Addr()))
				okExchange(t, r, get(upper, r.run.Addr()))
				okExchange(t, r, request("OPTIONS", "*", r.run.Addr(), ""))
				tr := r.finish()
				want := []stubbmc.Req{{Method: "GET", Target: target}, {Method: "GET", Target: upper},
					{Method: "OPTIONS", Target: "*"}}
				verdict(t, stubbmc.Exactly(r.bmc.Log(), want))
				if got := relayLines(tr); len(got) != 0 {
					t.Errorf("refused-relay lines %q", got)
				}
			})
		t.Run("refused relays carrying credentials never count toward the auth-failure stop", func(t *testing.T) {
			r := newRig(t, authScript(), maxFailures(1))
			bad := basic(acctUser, "wrong")
			refusedRelay(t, r, get("https://"+otherHost+"/redfish/v1/Systems", r.run.Addr(), bad))
			refusedRelay(t, r, "CONNECT "+otherHost+":443 HTTP/1.1\r\nHost: "+otherHost+":443\r\n"+bad+"\r\n\r\n")
			answered(t, r, get(system, r.run.Addr(), basic(acctUser, acctPassword)), 200)
			tr, e := r.stop()
			if got := limitLines(tr); len(got) != 0 || len(relayLines(tr)) != 2 || e.code != 4 {
				t.Errorf("refused-auth-limit lines %q, %d refused relays, exit %d; want none, 2 and 4", got, len(relayLines(tr)),
					e.code)
			}
		})
	})
}
