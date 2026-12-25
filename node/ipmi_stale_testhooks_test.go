// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"bytes"
	"errors"
	"net"
	"testing"
	"time"

	proto "github.com/sineferro/roost/ipmi"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/testing/ipmiclient"
	surf "github.com/sineferro/tyto/view/life"
)

// ipmiTriggered gives the IPMI of the surface machine's BMC a life with triggers.
func ipmiTriggered(triggers string) machines.Change {
	return machines.Replace(surfaceSet, "stuck, for: 1m}\n",
		"stuck, for: 1m}\n    ipmi: {restart: 30s, triggers: ["+triggers+"]}\n")
}

// doneStuck returns once the node is done with what came before and its surface is stuck: it then drops what comes next.
func (l *lan) doneStuck(r *replay, changed <-chan struct{}) {
	l.T.Helper()
	nodetest.Within(l.T, changed)
	dropped := make(chan struct{}, 8)
	faulting(l.T, func(_ int, unit string) {
		if unit == "ipmi-dropped" {
			dropped <- struct{}{}
		}
	})
	defer onCrashPoint(nil)
	c := ipmiDialled(l.T, r.n)
	defer c.Close()
	_, err := c.Write([]byte("next"))
	testkit.Must(l.T, err)
	nodetest.Within(l.T, dropped)
}

func TestIPMISurfaceStates(t *testing.T) {
	t.Run("T-IPMI-082", func(t *testing.T) {
		t.Run("each step of Redfish's load ladder leaves IPMI answering", redfishClimbs)
		t.Run("each state of IPMI leaves Redfish answering, and ends as it is to", ipmiStatesByAct)
		t.Run("a load of requests or of sessions puts IPMI in its state", ipmiStatesByTrigger)
		t.Run("a request past its load crashes IPMI, which restarts by itself", ipmiCrashByTrigger)
		t.Run("a stale IPMI answers as it was while the accounts and the machine go on", ipmiStale)
		t.Run("a stale IPMI holds its sessions to the limit that it shows", ipmiStaleLimit)
	})
}

func redfishClimbs(t *testing.T) {
	r := modelServed(t, levelRig(t, "surface", machines.Replace(surfaceSet, "  surface-life:",
		"  load: {slow: {when: {requests: 1, within: 1h}, delay: 5s}, refusing: {when: {requests: 2, within: 1h}}, "+
			"silent: {when: {requests: 3, within: 1h}}, last: {when: {connections: 1}, recovers: 0}}\n  surface-life:")))
	l := lanOf(t, r)
	s := l.In(replayAccount)
	at := func(want surf.State) {
		t.Helper()
		if got := r.n.surfaceNow().Status(); got.State != want || want != surf.Up && got.Cause.By != surf.ByLoad {
			t.Fatalf("Redfish is %s by %q, want %s by its load", got.State, got.Cause.By, want)
		}
		l.Works("while Redfish is "+string(want), s)
		l.In(replayAccount)
	}
	at(surf.Up)
	for range 2 {
		if got := r.ReadsAs(t, replayAccount); got != 200 {
			t.Fatalf("Redfish answers %d, want 200", got)
		}
	}
	at(surf.Slow)
	waiters := r.clk.Waiters()
	late := r.Later(t, "GET", "/redfish/v1")
	testkit.Must(t, r.clk.BlockUntil(waiters+1, surfaceWait))
	at(surf.Slow)
	r.clk.Advance(5 * time.Second)
	if got := nodetest.Within(t, late); got != 200 {
		t.Fatalf("a slow answer is %d, want 200", got)
	}
	at(surf.Refusing)
	if got := r.ReadsAs(t, replayAccount); got != 503 {
		t.Fatalf("a refusal is %d, want 503", got)
	}
	at(surf.Silent)
	for range 2 {
		c, err := net.Dial("tcp", r.n.RedfishAddr().String()) // which a silent surface takes, and shakes no hands with
		testkit.Must(t, err)
		defer c.Close()
	}
	awaitSurface(t, r.n, surf.Stuck)
	at(surf.Stuck)
	adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
	advancedBy(t, r.n, "10m")
	if got := r.ReadsAs(t, replayAccount); got != 200 {
		t.Errorf("after a reset Redfish answers %d, want 200", got)
	}
	l.Ended("after the reset", s)
	l.Works("after the reset", l.In(replayAccount))
}

func ipmiStatesByAct(t *testing.T) {
	cfg := levelRig(t, "surface", ipmiWithLife)
	cfg.Accounts = append(cfg.Accounts, nodeAdmin)
	r := modelServed(t, cfg)
	l := lanOf(t, r)
	token := loginToken(t, r.n)
	redfish := func(what string) {
		t.Helper()
		if got := tokenStatus(t, r.n, token); got != 200 {
			t.Errorf("%s: a read in the Redfish session = %d, want 200", what, got)
		}
		if got := r.n.surfaceNow().Status().State; got != surf.Up {
			t.Errorf("%s: Redfish is %s, want it up", what, got)
		}
	}
	set := func(state string) {
		t.Helper()
		adminWant(t, r.n, 204, "POST", "/admin/v1/surface/set",
			`{"controller":"bmc","surface":"ipmi","state":"`+state+`","for":"1m"}`)
		wantIPMI(t, r.n, "set", state, "act", 0)
		redfish("IPMI " + state)
	}
	for _, state := range []string{"stuck", "crashed"} {
		s := l.In(replayAccount)
		set(state)
		if state == "stuck" {
			l.wantSilent(state, s)
		} else {
			wantUnreachable(t, state, l, r.n.IPMIAddr())
		}
		advancedBy(t, r.n, "59s")
		wantIPMI(t, r.n, "short of its end", state, "act", 0)
		advancedBy(t, r.n, "1s")
		wantIPMI(t, r.n, "at its end", "restarting", "act", 0)
		redfish("IPMI restarting")
		advancedBy(t, r.n, "30s")
		wantIPMI(t, r.n, "restarted", "up", "", 0)
		l.Ended("after "+state, s)
	}
	s := l.In(replayAccount)
	set("stale")
	l.Works("stale", s)
	advancedBy(t, r.n, "59s")
	l.Works("stale still", s)
	wantIPMI(t, r.n, "short of its end", "stale", "act", 0)
	advancedBy(t, r.n, "1s")
	wantIPMI(t, r.n, "at its end", "up", "", 0)
	l.Works("caught up", s)
	ipmiSet(t, r.n, "stale", 204)
	adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
	wantIPMI(t, r.n, "reset with the controller", "up", "", 0)
}

func ipmiStatesByTrigger(t *testing.T) {
	r := modelServed(t, levelRig(t, "surface", ipmiTriggered("{when: {requests: 5, within: 10s}, state: stale, for: 1m}, "+
		"{when: {sessions: 2}, state: stuck, for: 1m}")))
	l := lanOf(t, r)
	s := l.In(replayAccount)
	commands := func(n int) {
		t.Helper()
		for range n {
			l.Works("a command", s)
		}
	}
	commands(5)
	l.Pings("which is no request")
	second := l.In(replayAccount)
	wantIPMI(t, r.n, "at both loads", "up", "", 0)
	advancedBy(t, r.n, "10s")
	commands(5)
	wantIPMI(t, r.n, "at the load of requests once more", "up", "", 0)
	commands(1)
	wantIPMI(t, r.n, "past the load of requests", "stale", "trigger", 0)
	commands(6)
	l.Works("the other session", second)
	if got := r.ReadsAs(t, replayAccount); got != 200 {
		t.Errorf("Redfish answers %d while IPMI is stale", got)
	}
	advancedBy(t, r.n, "50s") // a session may be idle for a minute at most
	commands(1)
	l.Works("the other session, late", second)
	advancedBy(t, r.n, "10s")
	wantIPMI(t, r.n, "the state over", "up", "", 0)

	changed := r.n.ipmiSurfaceNow().Changed()
	err := l.Unanswered(func() { l.doneStuck(r, changed) }, func() error {
		_, err := l.Login(replayAccount)
		return err
	})
	if err != ipmiclient.ErrSilent {
		t.Errorf("the login past the load of sessions: %v, want no answer", err)
	}
	wantIPMI(t, r.n, "past the load of sessions", "stuck", "trigger", 1)
	if got := r.ReadsAs(t, replayAccount); got != 200 {
		t.Errorf("Redfish answers %d while IPMI is stuck", got)
	}
	advancedBy(t, r.n, "90s")
	wantIPMI(t, r.n, "restarted", "up", "", 0)
	ipmiHolds(t, "restarted", r.n, 0)
	s = l.In(replayAccount)
	commands(6)
	wantIPMI(t, r.n, "past the load of requests once more", "stale", "trigger", 0)
}

func ipmiCrashByTrigger(t *testing.T) {
	r := modelServed(t, levelRig(t, "surface", ipmiTriggered("{when: {requests: 1, within: 1h}, state: crashed, for: 1m}")))
	l := lanOf(t, r)
	s := l.In(replayAccount)
	l.Works("the first", s)
	changed := r.n.ipmiSurfaceNow().Changed()
	err := l.Unanswered(func() { nodetest.Within(t, changed) }, func() error {
		_, err := s.Command(l.Ctx, 6, sessionInfo, 0)
		return err
	})
	if err != ipmiclient.ErrSilent {
		t.Errorf("the second: %v, want no answer", err)
	}
	wantIPMI(t, r.n, "past the load", "crashed", "trigger", 0)
	r.n.suitNow()
	wantUnreachable(t, "crashed", l, r.n.IPMIAddr())
	if got := r.ReadsAs(t, replayAccount); got != 200 {
		t.Errorf("Redfish answers %d while IPMI is crashed", got)
	}
	advancedBy(t, r.n, "1m")
	wantIPMI(t, r.n, "at its end", "restarting", "trigger", 0)
	advancedBy(t, r.n, "30s")
	wantIPMI(t, r.n, "restarted", "up", "", 0)
	l.Ended("restarted", s)
	l.In(replayAccount)
}

// ipmiStale has each surface write while IPMI is stale, and a reset of the system put the kept limit of the channel in force
// again, which the one level that IPMI shows is of.
func ipmiStale(t *testing.T) {
	cfg := levelRig(t, "surface", ipmiWithLife)
	r := modelServed(t, cfg)
	l := lanOf(t, r)
	kept := controller.Account{UserName: "kept", Password: "kept-pw-0123", RoleID: "Operator"}
	made := controller.Account{UserName: "made", Password: "made-pw-0123", RoleID: "Operator"}
	r.Enrolled(t, kept)
	s := l.As(replayAccount, proto.PrivilegeOperator)
	admin := l.As(replayAccount, proto.PrivilegeAdministrator)
	name := func(id uint8) string {
		t.Helper()
		return string(bytes.TrimRight(l.Runs("a name", admin, 0, getUserName, id), "\x00"))
	}
	limit := func() byte {
		t.Helper()
		return l.Runs("the channel's access", admin, 0, getChannelAccess, 1, 0x80)[1] & 0x0f
	}
	shows := func(what, third, fourth string, most byte) {
		t.Helper()
		if a, b, c := name(3), name(4), limit(); a != third || b != fourth || c != most {
			t.Errorf("%s: IPMI shows users %q and %q and the limit %d, want %q, %q and %d", what, a, b, c, third, fourth, most)
		}
	}
	// Kept is the limit of an operator, and in force for now that of an administrator.
	l.Runs("a limit kept", admin, 0, setChannelAccess, 1, 0, 0x43)
	shows("up", "kept", "", 4)
	was := l.In(kept)
	ipmiSet(t, r.n, "stale", 204)
	r.Enrolled(t, made)
	l.Runs("a name written while stale", admin, 0, setUserName, nameRequest(3, "renamed")...)
	if got := r.ReadsAs(t, withPassword(controller.Account{UserName: "renamed"}, kept.Password)); got != 200 {
		t.Errorf("the account renamed over a stale IPMI reads over Redfish with %d, want 200", got)
	}
	l.Works("a login of an account made since", l.In(made))
	l.Ended("the session of an account renamed since", was)
	if _, err := l.Login(kept); err == nil {
		t.Error("an account renamed since logs in by the name it had")
	}
	got := r.Fetch(t, "POST", "/redfish/v1/Systems/1/Actions/ComputerSystem.Reset", `{"ResetType":"PowerCycle"}`)
	if got.Status/100 != 2 {
		t.Fatalf("the reset = %d", got.Status)
	}
	shows("stale", "kept", "", 4)
	if got := l.Runs("the access kept", admin, 0, getChannelAccess, 1, 0x40); len(got) != 2 || got[1]&0x0f != 3 {
		t.Errorf("stale: the channel's access that is kept is %x, want the limit 3", got)
	}
	l.Works("the session from before", s)
	ipmiSet(t, r.n, "stale", 204)
	shows("set stale again", "kept", "", 4)
	ipmiSet(t, r.n, "up", 204)
	l.Runs("a write over the limit in force again", admin, 0xd4, setUserName, nameRequest(3, "again")...)
	shows("up again", "renamed", "made", 3)
}

func ipmiStaleLimit(t *testing.T) {
	r := modelServed(t, levelRig(t, "surface", ipmiWithLife))
	l := lanOf(t, r)
	admin, other := l.As(replayAccount, proto.PrivilegeAdministrator), l.As(replayAccount, proto.PrivilegeAdministrator)
	shows := func(what string, active, kept byte) {
		t.Helper()
		for which, want := range map[byte]byte{0x80: active, 0x40: kept} {
			if got := l.Runs(what, other, 0, getChannelAccess, 1, which)[1] & 0x0f; got != want {
				t.Errorf("%s: the limit under %#x is %d, want %d", what, which, got, want)
			}
		}
	}
	ipmiSet(t, r.n, "stale", 204)
	l.Runs("a limit in force lowered", admin, 0, setChannelAccess, 1, 0, 0x83)
	l.Runs("a limit kept", admin, 0, setChannelAccess, 1, 0, 0x42)
	shows("stale", 4, 4)
	for what, s := range map[string]*ipmiclient.Session{"that wrote": admin, "beside it": other,
		"opened since": l.As(replayAccount, proto.PrivilegeAdministrator)} {
		if got := l.Level(s); got != proto.PrivilegeAdministrator {
			t.Errorf("stale: the session %s is at level %d, want 4", what, got)
		}
	}
	ipmiSet(t, r.n, "up", 204)
	shows("up", 3, 2)
	for what, s := range map[string]*ipmiclient.Session{"that wrote": admin, "beside it": other,
		"opened since": l.In(replayAccount)} {
		if got := l.Level(s); got > proto.PrivilegeOperator {
			t.Errorf("up: the session %s is at level %d, want 3 at most", what, got)
		}
		if _, err := s.SetPrivilege(l.Ctx, proto.PrivilegeAdministrator); !errors.Is(err, ipmiclient.CompletionError(0x81)) {
			t.Errorf("up: the session %s raised: %v, want the code 0x81", what, err)
		}
	}
}

// The request that takes a load over its count meets the state which that brings on: it is not served, so that it is in no
// log and no fault counts it.
func TestIPMITriggeringRequest(t *testing.T) {
	r := modelServed(t, levelRig(t, "surface", ipmiTriggered("{when: {requests: 1, within: 1h}, state: stuck}")))
	l := lanOf(t, r)
	s := l.In(replayAccount)
	l.Works("the first", s)
	armed(t, r.n, `{"kind":"ipmi-code","code":192}`)
	changed := r.n.ipmiSurfaceNow().Changed()
	err := l.Unanswered(func() { l.doneStuck(r, changed) }, func() error {
		_, err := s.Command(l.Ctx, 6, sessionInfo, 0)
		return err
	})
	if err != ipmiclient.ErrSilent {
		t.Errorf("the second: %v, want no answer", err)
	}
	l.wantSilent("stuck", s)
	wantFaultsApplied(t, r.n, "stuck", 0)
	if rows := r.n.ipmiLog(); len(rows) != 1 {
		t.Errorf("the log holds %d requests, want the first alone", len(rows))
	}
}
