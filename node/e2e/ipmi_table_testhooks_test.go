// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/net/rmcp"
	"github.com/sineferro/libhootl/net/rmcp/rmcptest"
	"github.com/sineferro/libhootl/net/wire"
	proto "github.com/sineferro/roost/ipmi"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/node/nodetest"
)

// slow is a machine's hook that holds up each command until free is closed.
type slow struct{ taken, free chan struct{} }

func (s slow) Take([]machine.Asked, time.Time) ([]int, func()) {
	s.taken <- struct{}{}
	<-s.free
	return nil, nil
}

func (slow) Took(machine.Command, time.Time, []statekey.Key, machine.Instant, func(machine.Command) machine.Result) {
}

func (slow) Shown() {}

// turns are those at a node of two levels who have writes of theirs wait behind one that is past the node's door, which goes
// on once free is closed.
type turns struct {
	*replay
	t     *testing.T
	free  chan struct{}
	waits chan struct{}
	held  *controller.Sim
}

func turnsOn(t *testing.T) *turns {
	t.Helper()
	return &turns{replay: modelServed(t, levelsAccounts(t, "L1", "L2")), t: t, free: make(chan struct{}),
		waits: make(chan struct{}, 1)}
}

// hold has the first write take its turn and keep it.
func (q *turns) hold() {
	q.t.Helper()
	r := q.replay
	h := slow{make(chan struct{}, 1), q.free}
	r.n.Machine().Hook("bmc", h)
	q.t.Cleanup(controller.OnWriteWait(func() {
		select {
		case q.waits <- struct{}{}:
		default:
		}
	}))
	login := base64.StdEncoding.EncodeToString([]byte(replayAccount.UserName + ":" + replayAccount.Password))
	q.held = r.n.Sim()
	go q.held.Do(context.Background(), &controller.Request{Method: "POST",
		Path:   "/redfish/v1/Systems/Self/Actions/ComputerSystem.Reset",
		Header: []wire.Header{{Name: "Authorization", Value: "Basic " + login}},
		Write:  &controller.Write{Props: []controller.Property{{Pointer: "/ResetType", Value: []byte(`"ForceOff"`)}}}})
	nodetest.Within(q.t, h.taken)
}

// behind has f write, and returns once that waits for its turn.
func (q *turns) behind(f func() error) chan error {
	q.t.Helper()
	wrote := make(chan error, 1)
	go func() { wrote <- f() }()
	nodetest.Within(q.t, q.waits)
	return wrote
}

// waitingWrite is a node of two levels where a write over IPMI waits for its turn behind one that is past the node's door,
// which goes on once free is closed, and how the write over IPMI ends.
func waitingWrite(t *testing.T) (r *replay, free chan struct{}, wrote chan error) {
	t.Helper()
	q := turnsOn(t)
	l := lanOf(t, q.replay)
	s := l.As(replayAccount, rmcp.PrivilegeAdministrator)
	q.hold()
	return q.replay, q.free, q.behind(func() error {
		_, err := s.Command(l.Ctx, proto.NetFnApp, setChannelAccess, 1, 0, 0x43)
		return err
	})
}

// A write over IPMI whose session ended, or was lowered, as it waited for its turn changes nothing, and is answered as such a
// session is.
func TestIPMIWriteJudgedInTurn(t *testing.T) {
	second := controller.Account{UserName: "second", Password: "second-pw-012", RoleID: "Administrator"}
	const secondID = 3
	over := func(method, body string) func(q *turns) error {
		return func(q *turns) error {
			if got := q.Fetch(q.t, method, accountsPath+"/2", body).Status; got/100 != 2 {
				return fmt.Errorf("%s = %d", method, got)
			}
			return nil
		}
	}
	table := func(q *turns) controller.IPMITable {
		return q.held.IPMITable(context.Background(), func() error { return nil })
	}
	lowers := func(q *turns) error { return table(q).SetAccess(secondID, nil, rmcp.PrivilegeOperator) }
	low := rmcptest.CompletionError(0xd4)
	for _, c := range []struct {
		what    string
		first   func(q *turns) error // what waits before it
		command uint8
		data    []byte
		want    error
	}{
		{"its account deleted", over("DELETE", ""), setUserAccess, []byte{0x81, 2, 4}, rmcptest.ErrSilent},
		{"its account deleted, and the channel's access", over("DELETE", ""), setChannelAccess, []byte{1, 0, 0x43},
			rmcptest.ErrSilent},
		{"another password", over("PATCH", `{"Password":"other-pw-0123"}`), setUserAccess, []byte{0x81, 2, 4},
			rmcptest.ErrSilent},
		{"its account disabled", func(q *turns) error { return table(q).Enable(secondID, false) }, setUserAccess,
			[]byte{0x81, 2, 4}, rmcptest.ErrSilent},
		{"its account at a lower level", lowers, setUserAccess, []byte{0x81, 2, 4}, low},
		{"its own account at a lower level, which it raises", lowers, setUserAccess, []byte{0x01, secondID, 4}, low},
		{"the channel's limit lowered", func(q *turns) error {
			return table(q).SetChannel(func(active, _ *ipmitable.ChannelAccess) bool {
				active.Limit = rmcp.PrivilegeOperator
				return false
			})
		}, setUserAccess, []byte{0x81, 2, 4}, low},
		{"another account changed", func(q *turns) error { return table(q).Enable(2, true) }, setUserAccess,
			[]byte{0x81, 2, 4}, nil},
	} {
		t.Run(c.what, func(t *testing.T) {
			q := turnsOn(t)
			q.Enrolled(t, second)
			l := lanOf(t, q.replay)
			s := l.As(second, rmcp.PrivilegeAdministrator)
			q.hold()
			first := q.behind(func() error { return c.first(q) })
			wrote := q.behind(func() error {
				_, err := s.Command(l.Ctx, proto.NetFnApp, c.command, c.data...)
				return err
			})
			close(q.free)
			testkit.Must(t, nodetest.Within(t, first))
			if err := nodetest.Within(t, wrote); !errors.Is(err, c.want) {
				t.Errorf("the write: %v, want %v", err, c.want)
			}
			changed := false
			users := table(q).Users().Users
			for _, u := range users {
				changed = changed || u.ID == 2 && u.Access == 0 || u.ID == secondID && u.Limit == rmcp.PrivilegeAdministrator &&
					c.data[1] == secondID
			}
			if _, kept := table(q).Channel(); kept.Limit != rmcp.PrivilegeAdministrator {
				changed = true
			}
			if changed != (c.want == nil) {
				t.Errorf("the write changes something: %v, of %+v", changed, users)
			}
		})
	}
}

// A crash puts the channel's kept setting in force, as a restart of the controller does.
func TestIPMIChannelCrash(t *testing.T) {
	r := surfaceAccounts(t)
	l := lanOf(t, r)
	s := l.As(replayAccount, rmcp.PrivilegeAdministrator)
	l.Runs("disabled", s, 0, setChannelAccess, 1, 0x80, 0)
	l.Runs("a limit kept", s, 0, setChannelAccess, 1, 0, 0x43)
	panicsOnce(t, 1, "redfish")
	addr := r.n.RedfishAddr().String()
	tried(t, addr, "/redfish/v1")
	servingAgain(t, addr)
	got := l.Runs("after the crash", l.In(replayAccount), 0, getChannelAccess, 1, 0x80)
	if !bytes.Equal(got, []byte{0x22, 3}) {
		t.Errorf("after the crash the channel's access is %x, want what is kept", got)
	}
}

// A move waits for a write over IPMI that waits for its turn, and takes what it wrote.
func TestIPMIWriteMoves(t *testing.T) {
	r, free, wrote := waitingWrite(t)
	draining := make(chan struct{}, 1)
	faulting(t, func(_ int, unit string) {
		if unit == "drain" {
			draining <- struct{}{}
		}
	})
	moved := levelLater(r.n, "b2")
	nodetest.Within(t, draining)
	close(free)
	if err := nodetest.Within(t, wrote); err != nil {
		t.Errorf("the write: %v", err)
	}
	if code := nodetest.Within(t, moved); code != 204 {
		t.Errorf("the move = %d, want 204", code)
	}
	if got, _ := r.n.Sim().IPMITable(t.Context(), nil).Channel(); got.Limit != rmcp.PrivilegeOperator {
		t.Errorf("at the other level the channel's limit is %d, want what was written", got.Limit)
	}
}

// A crash does not wait for a write over IPMI that waits for its turn, which is then not taken.
func TestIPMIWriteCrashes(t *testing.T) {
	r, free, wrote := waitingWrite(t)
	defer close(free)
	panicsOnce(t, 1, "redfish")
	addr := r.n.RedfishAddr().String()
	tried(t, addr, "/redfish/v1")
	servingAgain(t, addr)
	if err := nodetest.Within(t, wrote); !errors.Is(err, rmcptest.ErrSilent) {
		t.Errorf("the write: %v, want no answer", err)
	}
	lanOf(t, r).In(replayAccount)
	if _, kept := r.n.Sim().IPMITable(t.Context(), nil).Channel(); kept.Limit != rmcp.PrivilegeAdministrator {
		t.Errorf("after the crash the channel's limit is %d, though the write was not taken", kept.Limit)
	}
}

func TestIPMIChannelAccess(t *testing.T) {
	t.Parallel()
	const always = 0x22
	// The channel off for now, and the limit of an operator from the next reset on.
	disabled, limited := []byte{1, 0x80, 0}, []byte{1, 0, 0x43}
	silent := func(t *testing.T, what string, l *lan) {
		t.Helper()
		if _, err := l.Login(replayAccount); !errors.Is(err, rmcptest.ErrSilent) {
			t.Errorf("%s: a login: %v, want no answer", what, err)
		}
	}
	shows := func(t *testing.T, what string, l *lan, limit byte) {
		t.Helper()
		if got := l.Runs(what, l.In(replayAccount), 0, getChannelAccess, 1, 0x80); !bytes.Equal(got, []byte{always, limit}) {
			t.Errorf("%s: the channel's access is %x, want %02x%02x", what, got, always, limit)
		}
	}
	t.Run("disabled it takes no login, and an open session enables it", func(t *testing.T) {
		t.Parallel()
		r := surfaceAccounts(t)
		l := lanOf(t, r)
		shows(t, "as stated", l, 4)
		s := l.As(replayAccount, rmcp.PrivilegeAdministrator)
		l.Runs("disabled", s, 0, setChannelAccess, disabled...)
		silent(t, "disabled", l)
		l.Works("the session that is open", s)
		if got := r.ReadsAs(t, replayAccount); got != 200 {
			t.Errorf("Redfish answers %d", got)
		}
		l.Runs("enabled", s, 0, setChannelAccess, 1, 0x80|always, 0)
		l.Works("enabled", l.In(replayAccount))
	})
	minute := func(t *testing.T, r *replay) { t.Helper(); advanced(t, r.n, time.Minute) }
	resets := func(kind string) func(t *testing.T, r *replay) {
		return func(t *testing.T, r *replay) {
			t.Helper()
			got := r.Fetch(t, "POST", "/redfish/v1/Systems/1/Actions/ComputerSystem.Reset", `{"ResetType":"`+kind+`"}`)
			if got.Status/100 != 2 {
				t.Fatalf("the reset = %d", got.Status)
			}
		}
	}
	acts := func(from machine.Source, act machine.Act) func(t *testing.T, r *replay) {
		return func(t *testing.T, r *replay) {
			t.Helper()
			if got := r.n.Machine().Do(machine.Command{From: from, Act: act}); got.Outcome != machine.Applied {
				t.Fatalf("the act is %+v", got)
			}
		}
	}
	bmc, by := machine.Source{Kind: machine.Controller, ID: "bmc"}, machine.Source{Kind: machine.Operator}
	for what, c := range map[string]struct {
		reset func(t *testing.T, r *replay)
		late  bool // it comes some time after it was asked for
	}{
		"a restart that the OS takes time over":  {resets("ForceRestart"), true},
		"a power cycle over Redfish":             {resets("PowerCycle"), false},
		"the power off, after its delay":         {resets("ForceOff"), true},
		"a reset by the operator":                {acts(by, machine.Reset{Target: "host", Class: machine.HostReset}), false},
		"a shutdown that the OS takes time over": {acts(bmc, machine.Power{Computer: "host", Op: machine.Shutdown}), true},
		"a reset of the controller": {func(t *testing.T, r *replay) {
			adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
			advanced(t, r.n, time.Second*time.Duration(r.bootTime(t)/time.Second+1))
		}, false},
		"a restore": {func(t *testing.T, r *replay) {
			adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snapshotOf(t, r.n))
		}, false},
	} {
		t.Run(what+" has in force what is kept", func(t *testing.T) {
			t.Parallel()
			r := surfaceAccounts(t)
			l := lanOf(t, r)
			s := l.As(replayAccount, rmcp.PrivilegeAdministrator)
			l.Runs("disabled", s, 0, setChannelAccess, disabled...)
			l.Runs("a limit kept", s, 0, setChannelAccess, limited...)
			silent(t, "before it", l)
			c.reset(t, r)
			if c.late {
				silent(t, "until it comes", l)
				minute(t, r)
			}
			shows(t, "after it", l, 3)
		})
	}
	t.Run("a limit set lowers the open sessions, though a reset puts it back before they ask again", func(t *testing.T) {
		t.Parallel()
		r := surfaceAccounts(t)
		l := lanOf(t, r)
		s := l.As(replayAccount, rmcp.PrivilegeAdministrator)
		l.C.Fence = false // whose ping would be a datagram before the limit is put back
		l.Runs("a limit in force", s, 0, setChannelAccess, 1, 0, 0x83)
		resets("PowerCycle")(t, r)
		if got := l.Level(s); got != rmcp.PrivilegeOperator {
			t.Errorf("the session is at level %d, want %d", got, rmcp.PrivilegeOperator)
		}
		shows(t, "put back", l, 4)
	})
	t.Run("the host on again, and its POST, leave in force what was set while it was off", func(t *testing.T) {
		t.Parallel()
		r := surfaceAccounts(t)
		l := lanOf(t, r)
		resets("ForceOff")(t, r)
		minute(t, r)
		l.Runs("disabled", l.As(replayAccount, rmcp.PrivilegeAdministrator), 0, setChannelAccess, disabled...)
		resets("On")(t, r)
		minute(t, r)
		silent(t, "once it is on", l)
	})
	t.Run("a move has in force what is kept, through a level without IPMI too", func(t *testing.T) {
		t.Parallel()
		r := modelServed(t, levelsAccounts(t, "L1"))
		l := lanOf(t, r)
		if snap := snapshotOf(t, r.n); strings.Contains(snap, "ipmiChannel") {
			t.Error("nothing set, the snapshot holds a channel")
		}
		l.Runs("a limit kept", l.As(replayAccount, rmcp.PrivilegeAdministrator), 0, setChannelAccess, limited...)
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
		adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snapshotOf(t, r.n))
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b1"}`)
		if !strings.Contains(snapshotOf(t, r.n), `"ipmiChannel":{"mode":34,"limit":3}`) {
			t.Error("the snapshot does not hold the channel")
		}
		adminWant(t, r.n, 204, "POST", "/admin/v1/controller/factory-default", `{"controller":"bmc"}`)
		if strings.Contains(snapshotOf(t, r.n), "ipmiChannel") {
			t.Error("a factory default leaves the channel as it was set")
		}
	})
	t.Run("a platform's limit and a family's logins are its first access", func(t *testing.T) {
		t.Parallel()
		r := modelServed(t, levelRig(t, "counted"))
		active, kept := r.n.Sim().IPMITable(t.Context(), nil).Channel()
		if want := (ipmitable.ChannelAccess{Mode: 0x32, Limit: rmcp.PrivilegeOperator}); active != want || kept != want {
			t.Errorf("the channel is %+v and %+v, want %+v", active, kept, want)
		}
	})
}
