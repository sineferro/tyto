// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"errors"
	"testing"

	proto "github.com/sineferro/roost/ipmi"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/node"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/testing/ipmiclient"
)

// lastLogged is the last row of the log of the requests over IPMI, checked by its fault, its command and its code, nil for none.
func lastLogged(t *testing.T, n *node.Node, what, fault string, command uint8, code *uint8) controller.IPMILogEntry {
	t.Helper()
	rows := ipmiLog(t, n)
	if len(rows) == 0 {
		t.Fatalf("%s: the log is empty", what)
	}
	r := rows[len(rows)-1]
	if r.Fault != fault || r.Command != command || (r.Code == nil) != (code == nil) || code != nil && *r.Code != *code {
		t.Errorf("%s: logged as %+v, want the fault %q of command %#x", what, r, fault, command)
	}
	return r
}

func TestIPMIFaults(t *testing.T) {
	t.Parallel()
	cfg := levelRig(t, "surface", ipmiWithLife)
	cfg.Accounts = append(cfg.Accounts, nodeAdmin)
	ok := new(uint8)
	t.Run("T-IPMI-080", func(t *testing.T) {
		r := modelServed(t, cfg)
		l := lanOf(t, r)
		token := loginToken(t, r.n)
		redfish := func(t *testing.T, what string) {
			t.Helper()
			if got := tokenStatus(t, r.n, token); got != 200 {
				t.Errorf("%s: a read over Redfish = %d, want 200", what, got)
			}
		}
		silent := func(t *testing.T, what string, err error) {
			t.Helper()
			if !errors.Is(err, ipmiclient.ErrSilent) {
				t.Errorf("%s: %v, want no answer", what, err)
			}
		}
		t.Run("a code stands in the place of a command, as often as counted", func(t *testing.T) {
			s := l.In(replayAccount)
			armed(t, r.n, `{"kind":"ipmi-code","netFn":6,"command":59,"code":192,"count":2}`)
			l.Works("a command of another number", s)
			for range 2 {
				if _, err := s.SetPrivilege(l.Ctx, 4); !errors.Is(err, ipmiclient.CompletionError(0xc0)) {
					t.Errorf("under the fault: %v, want the code 0xc0", err)
				}
				lastLogged(t, r.n, "under the fault", "ipmi-code", sessionLevel, new(uint8(0xc0)))
			}
			if got := l.Level(s); got != 2 {
				t.Errorf("the session is at level %d, want 2: the command was not carried out", got)
			}
			if _, err := s.SetPrivilege(l.Ctx, 4); err != nil {
				t.Errorf("past the count: %v", err)
			}
			lastLogged(t, r.n, "past the count", "", sessionLevel, ok)
			wantFaultsApplied(t, r.n, "counted", 2)
			faultsCleared(t, r.n)
		})
		t.Run("a dropped answer is lost after the work", func(t *testing.T) {
			s := l.In(replayAccount)
			armed(t, r.n, `{"kind":"ipmi-drop","netFn":6,"command":59,"count":1}`)
			_, err := s.SetPrivilege(l.Ctx, 4)
			silent(t, "under the fault", err)
			lastLogged(t, r.n, "under the fault", "ipmi-drop", sessionLevel, ok)
			if got := l.Level(s); got != 4 {
				t.Errorf("the session is at level %d, want 4: the command was carried out", got)
			}
			faultsCleared(t, r.n)
		})
		t.Run("a truncated answer is short and sound, in a session and out of one", func(t *testing.T) {
			s := l.In(replayAccount)
			armed(t, r.n, `{"kind":"ipmi-truncate","netFn":6,"bytes":2}`)
			if m, err := s.Command(l.Ctx, 6, sessionInfo, 0); err != nil || len(m.Data) != 2 {
				t.Errorf("in a session: %d bytes, %v, want 2", len(m.Data), err)
			}
			if m, err := l.C.Command(l.Ctx, 6, 0x38, 0x8e, 4); err != nil || len(m.Data) != 2 {
				t.Errorf("out of one: %d bytes, %v, want 2", len(m.Data), err)
			}
			lastLogged(t, r.n, "out of a session", "ipmi-truncate", 0x38, ok)
			faultsCleared(t, r.n)
			l.Works("once cleared", s)
		})
		t.Run("a session expires as a command comes in it, and no other does", func(t *testing.T) {
			s, other := l.In(replayAccount), l.In(replayAccount)
			armed(t, r.n, `{"kind":"ipmi-expire","count":1}`)
			if _, err := l.C.Capabilities(l.Ctx, proto.PrivilegeUser); err != nil {
				t.Errorf("a request outside a session: %v", err)
			}
			lastLogged(t, r.n, "outside a session", "", 0x38, ok)
			wantFaultsApplied(t, r.n, "outside a session", 0)
			l.Ended("under the fault", s)
			lastLogged(t, r.n, "under the fault", "ipmi-expire", sessionInfo, nil)
			l.Ended("past the count", s)
			l.Works("another session", other)
			redfish(t, "a session of IPMI expired")
			faultsCleared(t, r.n)
		})
		t.Run("a command waits on the node's clock, and nothing else does", func(t *testing.T) {
			c := patientOf(t, r)
			s := l.In(replayAccount)
			armed(t, r.n, `{"kind":"ipmi-latency","netFn":6,"command":59,"delay":"3s","count":1}`)
			logged := len(ipmiLog(t, r.n))
			done := c.Asks(l, sessionLevel, 4)
			for _, state := range []string{"stuck", "up", "stale", "up"} { // which are one process, whatever it does
				ipmiSet(t, r.n, state, 204)
			}
			l.Works("another session meanwhile", s)
			redfish(t, "a request of IPMI waits")
			advancedBy(t, r.n, "2s")
			l.Works("another session short of the delay", s)
			if rows := len(ipmiLog(t, r.n)); len(done) != 0 || rows != logged+2 {
				t.Errorf("short of the delay %d requests are logged and %d done, want the other session's two",
					rows-logged, len(done))
			}
			redfish(t, "a request of IPMI waits still")
			advancedBy(t, r.n, "1s")
			if err := nodetest.Within(t, done); err != nil {
				t.Errorf("after the delay: %v", err)
			}
			lastLogged(t, r.n, "after the delay", "ipmi-latency", sessionLevel, ok)
			if all := requestLog(t, r.n); all[len(all)-1].IPMI == nil {
				t.Errorf("the last request of both surfaces is %+v, want the one that waited", all[len(all)-1])
			}
			faultsCleared(t, r.n)
		})
		t.Run("a window opens and shuts on the node's clock, of a fault that the schedule adds too", func(t *testing.T) {
			s := l.In(replayAccount)
			const drop = `{"kind":"ipmi-drop","netFn":6,"command":61,"window":{"after":"5s","for":"10s"}}`
			armed(t, r.n, drop)
			l.Works("before the window", s)
			advancedBy(t, r.n, "5s")
			_, err := s.Command(l.Ctx, 6, sessionInfo, 0)
			silent(t, "in the window", err)
			advancedBy(t, r.n, "10s")
			l.Works("after the window", s)
			faultsCleared(t, r.n)
			scheduled(t, r.n, "5s", "protocol-faults-add", `{"kind":"ipmi-code","code":193,"count":1}`)
			l.Works("before the act", s)
			wantFaultsApplied(t, r.n, "before the act")
			advancedBy(t, r.n, "5s")
			if _, err := s.Command(l.Ctx, 6, sessionInfo, 0); !errors.Is(err, ipmiclient.CompletionError(0xc1)) {
				t.Errorf("after the act: %v, want the code 0xc1", err)
			}
			faultsCleared(t, r.n)
		})
		t.Run("a fault applies to its own surface alone", func(t *testing.T) {
			s := l.In(replayAccount)
			armed(t, r.n, `{"kind":"ipmi-code","code":192}`)
			armed(t, r.n, `{"kind":"status","status":503}`)
			if got := tokenStatus(t, r.n, token); got != 503 {
				t.Errorf("Redfish under its fault = %d, want 503", got)
			}
			wantFaultsApplied(t, r.n, "after a read over Redfish", 0, 1)
			if _, err := s.Command(l.Ctx, 6, sessionInfo, 0); !errors.Is(err, ipmiclient.CompletionError(0xc0)) {
				t.Errorf("IPMI under its fault: %v, want the code 0xc0", err)
			}
			wantFaultsApplied(t, r.n, "after a command over IPMI", 1, 1)
			log := redfishLog(t, r.n)
			if got := log[len(log)-1].Fault; got != "status" {
				t.Errorf("Redfish's log marks its request %q, want \"status\"", got)
			}
			faultsCleared(t, r.n)
			redfish(t, "with the faults cleared")
		})
	})
	t.Run("a login, a ping and noise meet no fault", func(t *testing.T) {
		r := modelServed(t, cfg)
		l := lanOf(t, r)
		armed(t, r.n, `{"kind":"ipmi-drop"}`)
		l.In(replayAccount)
		l.Pings("under a fault of every request")
		wantFaultsApplied(t, r.n, "after a login and a ping", 0)
	})
	t.Run("the faults of a surface that the node serves at no level are refused", func(t *testing.T) {
		r := modelServed(t, levelsRig(t))
		adminWant(t, r.n, 400, "POST", "/admin/v1/protocol/faults/add", `{"kind":"ipmi-drop"}`, "no-ipmi")
		adminWant(t, r.n, 200, "POST", "/admin/v1/protocol/faults/add", `{"kind":"reset"}`)
		wantFaultsApplied(t, r.n, "after both", 0)
	})
}

// A life that ends with a request that waits leaves no timer behind.
func TestIPMIDelayedLeft(t *testing.T) {
	t.Parallel()
	left := func(waits bool) int {
		r := modelServed(t, levelsAccounts(t, "L1"))
		l := lanOf(t, r)
		if waits {
			c := patientOf(t, r)
			armed(t, r.n, `{"kind":"ipmi-latency","netFn":6,"command":59,"delay":"1h"}`)
			c.Asks(l, sessionLevel, 4)
		}
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
		return r.clk.Waiters()
	}
	if with, without := left(true), left(false); with != without {
		t.Errorf("%d timers are armed after a level move, want %d as where nothing waited", with, without)
	}
}
