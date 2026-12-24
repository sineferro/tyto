// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/ipmitable"
	proto "github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/testing/ipmiclient"
	"github.com/sineferro/tyto/testing/testkit"
)

// slow is a machine's hook that holds up each command until free is closed.
type slow struct{ taken, free chan struct{} }

func (s slow) Take(machine.Command, []machine.Change, []machine.Key, time.Time) bool {
	s.taken <- struct{}{}
	<-s.free
	return true
}

func (slow) Took(machine.Command, time.Time, []machine.Key, machine.Instant, func(machine.Command) machine.Result) {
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
	r.n.model.m.Hook("bmc", h)
	q.t.Cleanup(controller.OnWriteWait(func() {
		select {
		case q.waits <- struct{}{}:
		default:
		}
	}))
	login := base64.StdEncoding.EncodeToString([]byte(replayAccount.UserName + ":" + replayAccount.Password))
	q.held = r.n.current()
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
	s := l.as(replayAccount, proto.PrivilegeAdministrator)
	q.hold()
	return q.replay, q.free, q.behind(func() error {
		_, err := s.Command(l.ctx, proto.NetFnApp, setChannelAccess, 1, 0, 0x43)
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
			if got := q.fetch(q.t, method, accountsPath+"/2", body).Status; got/100 != 2 {
				return fmt.Errorf("%s = %d", method, got)
			}
			return nil
		}
	}
	table := func(q *turns) controller.IPMITable {
		return q.held.IPMITable(context.Background(), func() error { return nil })
	}
	lowers := func(q *turns) error { return table(q).SetAccess(secondID, nil, proto.PrivilegeOperator) }
	low := ipmiclient.CompletionError(0xd4)
	for _, c := range []struct {
		what    string
		first   func(q *turns) error // what waits before it
		command uint8
		data    []byte
		want    error
	}{
		{"its account deleted", over("DELETE", ""), setUserAccess, []byte{0x81, 2, 4}, ipmiclient.ErrSilent},
		{"its account deleted, and the channel's access", over("DELETE", ""), setChannelAccess, []byte{1, 0, 0x43},
			ipmiclient.ErrSilent},
		{"another password", over("PATCH", `{"Password":"other-pw-0123"}`), setUserAccess, []byte{0x81, 2, 4},
			ipmiclient.ErrSilent},
		{"its account disabled", func(q *turns) error { return table(q).Enable(secondID, false) }, setUserAccess,
			[]byte{0x81, 2, 4}, ipmiclient.ErrSilent},
		{"its account at a lower level", lowers, setUserAccess, []byte{0x81, 2, 4}, low},
		{"its own account at a lower level, which it raises", lowers, setUserAccess, []byte{0x01, secondID, 4}, low},
		{"the channel's limit lowered", func(q *turns) error {
			return table(q).SetChannel(func(active, _ *ipmitable.ChannelAccess) bool {
				active.Limit = proto.PrivilegeOperator
				return false
			})
		}, setUserAccess, []byte{0x81, 2, 4}, low},
		{"another account changed", func(q *turns) error { return table(q).Enable(2, true) }, setUserAccess,
			[]byte{0x81, 2, 4}, nil},
	} {
		t.Run(c.what, func(t *testing.T) {
			q := turnsOn(t)
			q.enrolled(t, second)
			l := lanOf(t, q.replay)
			s := l.as(second, proto.PrivilegeAdministrator)
			q.hold()
			first := q.behind(func() error { return c.first(q) })
			wrote := q.behind(func() error {
				_, err := s.Command(l.ctx, proto.NetFnApp, c.command, c.data...)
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
				changed = changed || u.ID == 2 && u.Access == 0 || u.ID == secondID && u.Limit == proto.PrivilegeAdministrator &&
					c.data[1] == secondID
			}
			if _, kept := table(q).Channel(); kept.Limit != proto.PrivilegeAdministrator {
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
	s := l.as(replayAccount, proto.PrivilegeAdministrator)
	l.runs("disabled", s, 0, setChannelAccess, 1, 0x80, 0)
	l.runs("a limit kept", s, 0, setChannelAccess, 1, 0, 0x43)
	panicsOnce(t, 1, "redfish")
	addr := r.n.RedfishAddr().String()
	tried(t, addr, "/redfish/v1")
	servingAgain(t, addr)
	got := l.runs("after the crash", l.in(replayAccount), 0, getChannelAccess, 1, 0x80)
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
	if got, _ := r.n.current().IPMITable(t.Context(), nil).Channel(); got.Limit != proto.PrivilegeOperator {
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
	if err := nodetest.Within(t, wrote); !errors.Is(err, ipmiclient.ErrSilent) {
		t.Errorf("the write: %v, want no answer", err)
	}
	lanOf(t, r).in(replayAccount)
	if _, kept := r.n.current().IPMITable(t.Context(), nil).Channel(); kept.Limit != proto.PrivilegeAdministrator {
		t.Errorf("after the crash the channel's limit is %d, though the write was not taken", kept.Limit)
	}
}
