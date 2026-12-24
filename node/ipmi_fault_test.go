// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	proto "github.com/sineferro/roost/ipmi"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/testing/ipmiclient"
	"github.com/sineferro/tyto/testing/stepclock"
)

// lastOf is the last row of the log of the requests over IPMI, checked by its fault, its command and its code, nil for none.
func lastOf(t *testing.T, n *Node, what, fault string, command uint8, code *uint8) controller.IPMILogEntry {
	t.Helper()
	rows := n.ipmiLog()
	if len(rows) == 0 {
		t.Fatalf("%s: the log is empty", what)
	}
	r := rows[len(rows)-1]
	if r.Fault != fault || r.Command != command || (r.Code == nil) != (code == nil) || code != nil && *r.Code != *code {
		t.Errorf("%s: logged as %+v, want the fault %q of command %#x", what, r, fault, command)
	}
	return r
}

// sentConn tells of each datagram once it is sent.
type sentConn struct {
	net.Conn
	sent chan struct{}
}

func (c sentConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	c.sent <- struct{}{}
	return n, err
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
			s := l.in(replayAccount)
			faultArmed(t, r.n, `{"kind":"ipmi-code","netFn":6,"command":59,"code":192,"count":2}`)
			l.works("a command of another number", s)
			for range 2 {
				if _, err := s.SetPrivilege(l.ctx, 4); !errors.Is(err, ipmiclient.CompletionError(0xc0)) {
					t.Errorf("under the fault: %v, want the code 0xc0", err)
				}
				lastOf(t, r.n, "under the fault", "ipmi-code", sessionLevel, new(uint8(0xc0)))
			}
			if got := l.level(s); got != 2 {
				t.Errorf("the session is at level %d, want 2: the command was not carried out", got)
			}
			if _, err := s.SetPrivilege(l.ctx, 4); err != nil {
				t.Errorf("past the count: %v", err)
			}
			lastOf(t, r.n, "past the count", "", sessionLevel, ok)
			wantFaultsApplied(t, r.n, "counted", 2)
			faultsCleared(t, r.n)
		})
		t.Run("a dropped answer is lost after the work", func(t *testing.T) {
			s := l.in(replayAccount)
			faultArmed(t, r.n, `{"kind":"ipmi-drop","netFn":6,"command":59,"count":1}`)
			_, err := s.SetPrivilege(l.ctx, 4)
			silent(t, "under the fault", err)
			lastOf(t, r.n, "under the fault", "ipmi-drop", sessionLevel, ok)
			if got := l.level(s); got != 4 {
				t.Errorf("the session is at level %d, want 4: the command was carried out", got)
			}
			faultsCleared(t, r.n)
		})
		t.Run("a truncated answer is short and sound, in a session and out of one", func(t *testing.T) {
			s := l.in(replayAccount)
			faultArmed(t, r.n, `{"kind":"ipmi-truncate","netFn":6,"bytes":2}`)
			if m, err := s.Command(l.ctx, 6, sessionInfo, 0); err != nil || len(m.Data) != 2 {
				t.Errorf("in a session: %d bytes, %v, want 2", len(m.Data), err)
			}
			if m, err := l.c.Command(l.ctx, 6, 0x38, 0x8e, 4); err != nil || len(m.Data) != 2 {
				t.Errorf("out of one: %d bytes, %v, want 2", len(m.Data), err)
			}
			lastOf(t, r.n, "out of a session", "ipmi-truncate", 0x38, ok)
			faultsCleared(t, r.n)
			l.works("once cleared", s)
		})
		t.Run("a session expires as a command comes in it, and no other does", func(t *testing.T) {
			s, other := l.in(replayAccount), l.in(replayAccount)
			faultArmed(t, r.n, `{"kind":"ipmi-expire","count":1}`)
			if _, err := l.c.Capabilities(l.ctx, proto.PrivilegeUser); err != nil {
				t.Errorf("a request outside a session: %v", err)
			}
			lastOf(t, r.n, "outside a session", "", 0x38, ok)
			wantFaultsApplied(t, r.n, "outside a session", 0)
			l.ended("under the fault", s)
			lastOf(t, r.n, "under the fault", "ipmi-expire", sessionInfo, nil)
			l.ended("past the count", s)
			l.works("another session", other)
			redfish(t, "a session of IPMI expired")
			faultsCleared(t, r.n)
		})
		t.Run("a command waits on the node's clock, and nothing else does", func(t *testing.T) {
			c := patientOf(t, r)
			s := l.in(replayAccount)
			faultArmed(t, r.n, `{"kind":"ipmi-latency","netFn":6,"command":59,"delay":"3s","count":1}`)
			logged := len(r.n.ipmiLog())
			done := c.asks(l, sessionLevel, 4)
			for _, state := range []string{"stuck", "up", "stale", "up"} { // which are one process, whatever it does
				ipmiSet(t, r.n, state, 204)
			}
			l.works("another session meanwhile", s)
			redfish(t, "a request of IPMI waits")
			clockAdvanced(t, r.n, "2s")
			l.works("another session short of the delay", s)
			if rows := len(r.n.ipmiLog()); len(done) != 0 || rows != logged+2 {
				t.Errorf("short of the delay %d requests are logged and %d done, want the other session's two",
					rows-logged, len(done))
			}
			redfish(t, "a request of IPMI waits still")
			clockAdvanced(t, r.n, "1s")
			if err := nodetest.Within(t, done); err != nil {
				t.Errorf("after the delay: %v", err)
			}
			lastOf(t, r.n, "after the delay", "ipmi-latency", sessionLevel, ok)
			if all := r.n.requests(); all[len(all)-1].IPMI == nil {
				t.Errorf("the last request of both surfaces is %+v, want the one that waited", all[len(all)-1])
			}
			faultsCleared(t, r.n)
		})
		t.Run("a window opens and shuts on the node's clock, of a fault that the schedule adds too", func(t *testing.T) {
			s := l.in(replayAccount)
			const drop = `{"kind":"ipmi-drop","netFn":6,"command":61,"window":{"after":"5s","for":"10s"}}`
			faultArmed(t, r.n, drop)
			l.works("before the window", s)
			clockAdvanced(t, r.n, "5s")
			_, err := s.Command(l.ctx, 6, sessionInfo, 0)
			silent(t, "in the window", err)
			clockAdvanced(t, r.n, "10s")
			l.works("after the window", s)
			faultsCleared(t, r.n)
			scheduled(t, r.n, "5s", "protocol-faults-add", `{"kind":"ipmi-code","code":193,"count":1}`)
			l.works("before the act", s)
			wantFaultsApplied(t, r.n, "before the act")
			clockAdvanced(t, r.n, "5s")
			if _, err := s.Command(l.ctx, 6, sessionInfo, 0); !errors.Is(err, ipmiclient.CompletionError(0xc1)) {
				t.Errorf("after the act: %v, want the code 0xc1", err)
			}
			faultsCleared(t, r.n)
		})
		t.Run("a fault applies to its own surface alone", func(t *testing.T) {
			s := l.in(replayAccount)
			faultArmed(t, r.n, `{"kind":"ipmi-code","code":192}`)
			faultArmed(t, r.n, `{"kind":"status","status":503}`)
			if got := tokenStatus(t, r.n, token); got != 503 {
				t.Errorf("Redfish under its fault = %d, want 503", got)
			}
			wantFaultsApplied(t, r.n, "after a read over Redfish", 0, 1)
			if _, err := s.Command(l.ctx, 6, sessionInfo, 0); !errors.Is(err, ipmiclient.CompletionError(0xc0)) {
				t.Errorf("IPMI under its fault: %v, want the code 0xc0", err)
			}
			wantFaultsApplied(t, r.n, "after a command over IPMI", 1, 1)
			log := r.n.redfishLog()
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
		faultArmed(t, r.n, `{"kind":"ipmi-drop"}`)
		l.in(replayAccount)
		l.pings("under a fault of every request")
		wantFaultsApplied(t, r.n, "after a login and a ping", 0)
	})
	t.Run("the faults of a surface that the node serves at no level are refused", func(t *testing.T) {
		r := modelServed(t, levelsRig(t))
		adminWant(t, r.n, 400, "POST", "/admin/v1/protocol/faults/add", `{"kind":"ipmi-drop"}`, "no-ipmi")
		adminWant(t, r.n, 200, "POST", "/admin/v1/protocol/faults/add", `{"kind":"reset"}`)
		wantFaultsApplied(t, r.n, "after both", 0)
	})
}

// A flood of requests that a fault holds back takes no goroutine each, and no more room than the bound, which is free again
// once the process that held them is gone.
func TestIPMIDelayedFlood(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "surface", ipmiWithLife))
	l := lanOf(t, r)
	var command []byte
	l.c.Outgoing = func(b []byte) [][]byte { command = b; return [][]byte{b} }
	if _, err := l.c.Command(l.ctx, 6, 0x38, 0x8e, 4); err != nil {
		t.Fatal(err)
	}
	l.c.Outgoing = nil
	logged := len(r.n.ipmiLog())
	faultArmed(t, r.n, `{"kind":"ipmi-latency","delay":"1h"}`)
	flood := dialled(t, r.n)
	defer flood.Close()
	for round := range 2 {
		for i := range maxDelayed + 40 {
			if _, err := flood.Write(command); err != nil {
				t.Fatal(err)
			}
			if i%32 == 0 {
				l.pings("during the flood") // the socket's own buffer holds no more than a few hundred
			}
		}
		l.pings("after the flood")
		wantFaultsApplied(t, r.n, "flooded", (round+1)*maxDelayed)
		if rows := len(r.n.ipmiLog()); rows != logged {
			t.Errorf("%d requests are logged as they wait, want none", rows-logged)
		}
		if round == 0 {
			ipmiSet(t, r.n, "restarting", 204)
			clockAdvanced(t, r.n, "30s")
			l.pings("restarted")
			logged += maxDelayed
			if rows := len(r.n.ipmiLog()); rows != logged {
				t.Errorf("%d requests are logged after the restart, want %d", rows, logged)
			}
		}
	}
	faultsCleared(t, r.n)
	if _, err := l.c.Command(l.ctx, 6, 0x38, 0x8e, 4); err != nil {
		t.Errorf("a command after the flood: %v", err)
	}
	clockAdvanced(t, r.n, "1h")
	l.pings("after the delay")
	if rows := len(r.n.ipmiLog()); rows != logged+1+maxDelayed {
		t.Errorf("%d requests are logged, want %d after the one before", rows-logged-1, maxDelayed)
	}
}

// What waits is answered in the order it is due, and of those due at once in the order it came. What a process held that has
// ended goes first, whenever it is due.
func TestIPMIDelays(t *testing.T) {
	clk := clock.NewDriven(epoch)
	d := delays{clk: clk}
	var got strings.Builder
	for _, w := range []struct {
		name    string
		after   time.Duration
		process uint64
	}{{"c", 3 * time.Second, 1}, {"a", time.Second, 1}, {"d", 3 * time.Second, 1}, {"b", 2 * time.Second, 1},
		{"ended ", 4 * time.Second, 0}} {
		if !d.add(w.after, w.process, &datagram{}, func(bool) []byte { got.WriteString(w.name); return nil }) {
			t.Fatal("there is no room")
		}
	}
	takes := func(by time.Duration, want string) {
		t.Helper()
		clk.Advance(by)
		select {
		case <-d.due(time.Time{}):
		default:
			if want != "" {
				t.Errorf("nothing is due, want %q", want)
			}
		}
		got.Reset()
		for w, ok := d.next(1); ok; w, ok = d.next(1) {
			w.answer(true)
		}
		if got.String() != want {
			t.Errorf("answered %q, want %q", got.String(), want)
		}
	}
	takes(time.Second, "ended a")
	takes(time.Second-1, "")
	takes(1, "b")
	takes(time.Second/2, "")
	takes(5*time.Second, "cd")
	if d.due(time.Time{}) != nil {
		t.Error("a timer is armed with nothing that waits")
	}
}

// The one timer is for the sooner of what a latency holds back and of what else is next.
func TestIPMIDelaysNext(t *testing.T) {
	for held, next := range map[time.Duration]time.Duration{time.Second: 2 * time.Second, 2 * time.Second: time.Second} {
		clk := clock.NewDriven(epoch)
		d := delays{clk: clk}
		d.add(held, 1, &datagram{}, nil)
		due := d.due(epoch.Add(next))
		for at, want := range []int{0, 1} {
			if len(due) != want {
				t.Errorf("held back for %v with %v the next, after %d s there are %d words, want %d", held, next, at,
					len(due), want)
			}
			clk.Advance(time.Second)
		}
	}
}

// What waits is due at its instant, whatever the clock is advanced by while the timer is armed: all of the wait, or some.
func TestIPMIDelaysArmedAsTheClockMoves(t *testing.T) {
	for _, during := range []time.Duration{3 * time.Second, time.Second} {
		clk := stepclock.New(epoch)
		d := delays{clk: clk}
		d.add(3*time.Second, 1, &datagram{}, nil)
		clk.Next(during)
		due := d.due(time.Time{})
		clk.Advance(3*time.Second - during)
		if len(due) != 1 {
			t.Errorf("advanced by %v as it was armed, and to 3s, there is no word", during)
		}
	}
}

// A life that ends with a request that waits leaves no timer behind.
func TestIPMIDelayedLeft(t *testing.T) {
	t.Parallel()
	left := func(waits bool) int {
		r := modelServed(t, levelsAccounts(t, "L1"))
		l := lanOf(t, r)
		if waits {
			c := patientOf(t, r)
			faultArmed(t, r.n, `{"kind":"ipmi-latency","netFn":6,"command":59,"delay":"1h"}`)
			c.asks(l, sessionLevel, 4)
		}
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
		return r.clk.Waiters()
	}
	if with, without := left(true), left(false); with != without {
		t.Errorf("%d timers are armed after a level move, want %d as where nothing waited", with, without)
	}
}
