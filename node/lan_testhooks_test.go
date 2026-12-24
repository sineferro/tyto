// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"bytes"
	"context"
	"errors"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/internal/rmcp"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/testing/ipmiclient"
	"github.com/sineferro/tyto/testing/machines"
	"github.com/sineferro/tyto/testing/testkit"
	surf "github.com/sineferro/tyto/view/life"
)

// wantSilent checks that the node reads whatever l sends and answers none of it: a ping, an Open Session and a command in the
// session s, or the first two where s is nil. The node's hook tells that each was dropped, and then the console that nothing
// came.
func (l *lan) wantSilent(what string, s *ipmiclient.Session) {
	l.t.Helper()
	l.wantSilentAt(what, s, "ipmi-dropped")
}

// wantSilentAt is wantSilent where what comes is dropped at unit.
func (l *lan) wantSilentAt(what string, s *ipmiclient.Session, at string) {
	l.t.Helper()
	dropped := make(chan struct{}, 8)
	faulting(l.t, func(_ int, unit string) {
		if unit == at {
			dropped <- struct{}{}
		}
	})
	defer onCrashPoint(nil)
	type call struct {
		name string
		do   func() error
	}
	calls := []call{{"a ping", func() error { _, err := l.c.Ping(l.ctx); return err }},
		{"an Open Session", func() error {
			u, err := l.c.Setup(ipmiclient.Login{Suite: cipherSuite(17), Role: 0x14, User: replayAccount.UserName,
				Password: replayAccount.Password})
			if err == nil {
				_, err = u.Open(l.ctx)
			}
			return err
		}}}
	if s != nil {
		calls = append(calls, call{"a command of a session",
			func() error { _, err := s.Command(l.ctx, 0x06, 0x3d, 0); return err }})
	}
	for _, c := range calls {
		if err := l.unanswered(func() { nodetest.Within(l.t, dropped) }, c.do); err != ipmiclient.ErrSilent {
			l.t.Errorf("%s: %s ends %v, want no answer", what, c.name, err)
		}
	}
}

// ipmiHolds checks how many IPMI sessions the node tells of, with no datagram sent to it.
func ipmiHolds(t *testing.T, what string, n *Node, want int) {
	t.Helper()
	if got := ipmiCounts(n).Sessions; got != want {
		t.Errorf("%s: the node holds %d IPMI sessions, want %d", what, got, want)
	}
}

// Sessions that ended are gone from what the node tells before anything comes after.
func TestIPMISessionsGone(t *testing.T) {
	r := modelServed(t, levelRig(t, "surface", append(switched("true"), ipmiLifed)...))
	snap := nodetest.AdminRead(t, r.n, "/admin/v1/snapshot")
	posts := func(path, body string) func() {
		return func() { t.Helper(); adminWant(t, r.n, 204, "POST", "/admin/v1/"+path, body) }
	}
	sets := func(state string) func() {
		return posts("surface/set", `{"controller":"bmc","surface":"ipmi","state":"`+state+`"}`)
	}
	for _, c := range []struct {
		name      string
		end, back func()
	}{
		{"a restore", posts("restore", snap), func() {}},
		{"a crash of the surface", sets("crashed"), sets("up")},
		{"a restart that the clock brings", func() {
			ipmiSet(t, r.n, "stuck", 204)
			ipmiHolds(t, "stuck", r.n, 1)
			posts("surface/set", `{"controller":"bmc","surface":"ipmi","state":"stuck","for":"1s"}`)()
			testkit.Must(t, r.n.clk.Advance(time.Second))
		}, sets("up")},
		{"a reset of the controller", posts("controller/reset", `{"controller":"bmc"}`),
			func() { testkit.Must(t, r.n.clk.Advance(r.n.model.bootTime("bmc"))) }},
		{"a turn off", func() { r.fetch(t, "PATCH", protocolsPath, `{"IPMI":{"ProtocolEnabled":false}}`) },
			func() { r.fetch(t, "PATCH", protocolsPath, `{"IPMI":{"ProtocolEnabled":true}}`) }},
	} {
		lanOf(t, r).in(replayAccount)
		ipmiHolds(t, "before "+c.name, r.n, 1)
		c.end()
		ipmiHolds(t, "after "+c.name, r.n, 0)
		c.back()
	}
}

func TestIPMISilent(t *testing.T) {
	protocol := func(t *testing.T, r *replay, on string) {
		t.Helper()
		if got := r.fetch(t, "PATCH", protocolsPath, `{"IPMI":{"ProtocolEnabled":`+on+`}}`); got.Status/100 != 2 {
			t.Fatalf("PATCH of the setting to %s = %d %s", on, got.Status, got.Body)
		}
	}
	t.Run("turned off it answers nothing, and turned on again it opens sessions", func(t *testing.T) {
		r := modelServed(t, levelRig(t, "surface", switched("true")...))
		l := lanOf(t, r)
		s := l.in(replayAccount)
		protocol(t, r, "false")
		l.wantSilent("turned off", s)
		if got := r.fetch(t, "GET", protocolsPath); !bytes.Contains(got.Body, []byte(`"ProtocolEnabled":false`)) {
			t.Errorf("Redfish shows %s", got.Body)
		}
		protocol(t, r, "true")
		l.ended("turned on again", s)
		l.works("turned on again", l.in(replayAccount))
	})
	t.Run("a controller whose capture has it off serves none until it is turned on, over a reset too", func(t *testing.T) {
		r := modelServed(t, levelRig(t, "surface", switched("false")...))
		l := lanOf(t, r)
		l.wantSilent("captured off", nil)
		protocol(t, r, "true")
		s := l.in(replayAccount)
		adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
		l.wantSilent("as the controller boots", s)
		testkit.Must(t, r.n.clk.Advance(r.n.model.bootTime("bmc")))
		s = l.in(replayAccount)
		adminWant(t, r.n, 204, "POST", "/admin/v1/controller/factory-default", `{"controller":"bmc"}`)
		testkit.Must(t, r.n.clk.Advance(r.n.model.bootTime("bmc")))
		l.wantSilent("at its factory defaults", s)
	})
	t.Run("a loss of AC silences it and ends its sessions", func(t *testing.T) {
		r := modelServed(t, levelRig(t, "surface"))
		l := lanOf(t, r)
		s := l.in(replayAccount)
		feed := feedBody(t, machines.Named(t, "surface"))
		operated(t, r.n, "ac-loss", feed)
		l.wantSilent("without AC", s)
		operated(t, r.n, "ac-restore", feed)
		l.wantSilent("as the controller boots", s)
		testkit.Must(t, r.n.clk.Advance(r.n.model.bootTime("bmc")))
		l.ended("after the loss", s)
		l.in(replayAccount)
	})
	t.Run("a stuck surface reads and drops, and answers none of it once it is up", func(t *testing.T) {
		r := modelServed(t, levelRig(t, "surface", ipmiLifed))
		l := lanOf(t, r)
		s := l.in(replayAccount)
		ipmiSet(t, r.n, "stuck", 204)
		l.wantSilent("stuck", s)
		if got := r.redfish(t, replayAccount); got != 200 {
			t.Errorf("Redfish answers %d while IPMI is stuck", got)
		}
		ipmiSet(t, r.n, "up", 204)
		l.works("up again", s)
	})
	t.Run("a controller whose load left all of it stuck serves none, and one left so on its surface alone does",
		func(t *testing.T) {
			for _, scope := range []string{"controller", "surface"} {
				cfg := levelRig(t, "surface", machines.Replace(surfaceSet, "  surface-life:",
					"  load: {scope: "+scope+", last: {when: {requests: 2, within: 1h}, recovers: 0}}\n  surface-life:"))
				r := modelServed(t, cfg)
				l := lanOf(t, r)
				wantSet(t, r.n, "stuck", "")
				s := l.in(replayAccount) // the operator's set is of the Redfish service alone
				wantSet(t, r.n, "up", "")
				for range 2 {
					r.redfish(t, replayAccount)
				}
				c, _ := nodetest.Sent(t, r.n.RedfishAddr().String(), "/redfish/v1", "") // the one that finds it stuck
				defer c.Close()
				awaitSurface(t, r.n, surf.Stuck)
				if scope == "controller" {
					l.wantSilent(scope, s)
				} else {
					l.in(replayAccount)
				}
			}
		})
}

// playedLogin plays the login of an account to the node as the console that logs in first does, with each datagram of tape in
// turn, and gives what the node answers to each. A nil tape is one that is recorded.
func playedLogin(t *testing.T, r *replay, tape [][]byte) (out, in [][]byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	c := ipmiclient.New(dialled(t, r.n), clock.NewDriven(time.Unix(0, 0)), []byte("recorded"))
	t.Cleanup(func() { c.Close() }) // not before, as the node knows a console by its port, which another would then get
	if tape == nil {
		c.Outgoing = func(b []byte) [][]byte { out = append(out, slices.Clone(b)); return [][]byte{b} }
		c.Incoming = func(b []byte) { in = append(in, slices.Clone(b)) }
		if _, err := c.Login(ctx, ipmiclient.Login{Suite: cipherSuite(17), Role: 0x14, User: replayAccount.UserName,
			Password: replayAccount.Password}); err != nil {
			t.Fatalf("the login recorded: %v", err)
		}
		return out, in
	}
	for _, b := range tape {
		testkit.Must(t, c.Send(b))
		a, err := c.Receive(ctx)
		testkit.Must(t, err)
		in = append(in, slices.Clone(a))
	}
	return tape, in
}

// opens says whether the last answer of a login is one that opens a session.
func opens(t *testing.T, in [][]byte) bool {
	t.Helper()
	d, err := rmcp.Decode(in[len(in)-1], len(in[len(in)-1]))
	testkit.Must(t, err)
	p, ok := d.(rmcp.Packet)
	if !ok || p.Type != rmcp.PayloadRAKP4 {
		t.Fatalf("the last answer is %T, want a RAKP Message 4", d)
	}
	m, err := rmcp.ParseRAKP4(p.Payload)
	testkit.Must(t, err)
	return m.Status == rmcp.StatusOK
}

// history is something that happens to a node, after which its IPMI takes no login recorded before.
type history struct {
	name string
	act  func(t *testing.T, r *replay)
}

// A login recorded on one engine of a node opens no session on any that follows it, and does on the engine of another node
// of the seed that has the same history.
func TestIPMIRecordedLogin(t *testing.T) {
	posts := func(path, body string) func(*testing.T, *replay) {
		return func(t *testing.T, r *replay) {
			t.Helper()
			adminWant(t, r.n, 204, "POST", "/admin/v1/"+path, body)
		}
	}
	sets := func(state string) func(*testing.T, *replay) {
		return posts("surface/set", `{"controller":"bmc","surface":"ipmi","state":"`+state+`"}`)
	}
	moves := func(t *testing.T, r *replay, bundle string) {
		t.Helper()
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"`+bundle+`"}`)
	}
	crashes := func(t *testing.T, r *replay) {
		t.Helper()
		lives := r.n.Lives()
		panicsOnce(t, 1, "redfish")
		addr := r.n.RedfishAddr().String()
		tried(t, addr, "/redfish/v1")
		servingAgain(t, addr)
		onCrashPoint(nil)
		if r.n.Lives() == lives {
			t.Fatal("the node did not restart")
		}
	}
	var snap string
	ofNode := []history{
		{"the first engine", func(t *testing.T, r *replay) { snap = snapshotOf(t, r.n) }},
		{"a restore", func(t *testing.T, r *replay) { adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap) }},
		{"a crash", crashes},
		{"a move", func(t *testing.T, r *replay) { moves(t, r, "b2") }},
		{"a move back", func(t *testing.T, r *replay) { moves(t, r, "b1") }},
		{"a restore after it", func(t *testing.T, r *replay) { adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap) }},
		{"a second crash", crashes},
	}
	ofSurface := []history{
		{"the first engine", func(*testing.T, *replay) {}},
		{"a restart of the surface", func(t *testing.T, r *replay) { sets("crashed")(t, r); sets("up")(t, r) }},
		{"a reset of the controller", func(t *testing.T, r *replay) {
			posts("controller/reset", `{"controller":"bmc"}`)(t, r)
			testkit.Must(t, r.n.clk.Advance(r.n.model.bootTime("bmc")))
		}},
		{"a turn off and on", func(t *testing.T, r *replay) {
			for _, on := range []string{"false", "true"} {
				r.fetch(t, "PATCH", protocolsPath, `{"IPMI":{"ProtocolEnabled":`+on+`}}`)
			}
		}},
		{"a second restart", func(t *testing.T, r *replay) { sets("crashed")(t, r); sets("up")(t, r) }},
	}
	t.Run("of the node's lives", func(t *testing.T) { wantFresh(t, levelsAccounts(t, "L1", "L2"), ofNode) })
	t.Run("of the surface's", func(t *testing.T) {
		wantFresh(t, levelRig(t, "surface", append(switched("true"), ipmiLifed)...), ofSurface)
	})
}

// wantFresh checks a login recorded after each of histories in turn, made one after another on a node of cfg.
func wantFresh(t *testing.T, cfg rig, histories []history) {
	t.Helper()
	one, two := modelServed(t, cfg), modelServed(t, cfg)
	var tapes [][][]byte
	for _, h := range histories {
		h.act(t, one)
		for i, tape := range tapes {
			if _, in := playedLogin(t, one, tape); opens(t, in) {
				t.Errorf("after %s, the login recorded after %s opens a session", h.name, histories[i].name)
			}
		}
		out, in := playedLogin(t, one, nil)
		if !opens(t, in) {
			t.Fatalf("after %s: the login recorded opens no session", h.name)
		}
		h.act(t, two)
		for _, tape := range tapes {
			playedLogin(t, two, tape)
		}
		if _, again := playedLogin(t, two, out); !slices.EqualFunc(again, in, bytes.Equal) {
			t.Errorf("after %s: a node of the same seed and history answers the login otherwise", h.name)
		}
		tapes = append(tapes, out)
	}
}

// Whatever ends in the IPMI service is the node's crash: both surfaces' sessions end, and both serve again.
func TestIPMICrash(t *testing.T) {
	cfg := levelRig(t, "surface")
	cfg.Accounts = append(cfg.Accounts, nodeAdmin)
	for _, unit := range []string{"ipmi", "ipmi-lookup", "redfish"} {
		t.Run("a panic in "+unit, func(t *testing.T) {
			r := modelServed(t, cfg)
			l := lanOf(t, r)
			s, token := l.in(replayAccount), loginToken(t, r.n)
			l.works("before the crash", s)
			addr, at := r.n.RedfishAddr().String(), r.n.IPMIAddr().String()
			panicsOnce(t, 1, unit)
			if unit == "redfish" {
				tried(t, addr, "/redfish/v1")
			} else {
				u, err := lanOf(t, r).c.Setup(ipmiclient.Login{Suite: cipherSuite(17), Role: 0x14, User: "x"})
				testkit.Must(t, err)
				_, _ = u.Open(l.ctx)
				_, _ = u.RAKP1(l.ctx)
			}
			want := "ipmi"
			if unit == "redfish" {
				want = unit
			}
			servingAgain(t, addr)
			if got := tokened(t, r.n, token); got != 401 {
				t.Errorf("a read in the Redfish session from before the crash = %d, want 401", got)
			}
			if f := r.n.Validity().Failures; len(f) != 1 || f[0].Unit != want || f[0].Marker != "crash-1" {
				t.Errorf("failures %+v, want one panic in the %s", f, want)
			}
			if v, held := r.n.Validity(), len(r.n.ipmiLog()); held != 0 || v.IPMIDropped != 1 {
				t.Errorf("the log of IPMI holds %d after the crash and gave way %d, want 0 and 1", held, v.IPMIDropped)
			}
			l.ended("after the crash", s)
			l.works("after the crash", l.in(replayAccount))
			if got := r.n.IPMIAddr().String(); got != at {
				t.Errorf("IPMI is at %s after the crash, want %s", got, at)
			}
		})
	}
}

// A crash of the node is a restart of its IPMI service too, so one that was restarting serves again, and leaves no timer.
func TestIPMICrashedNode(t *testing.T) {
	r := modelServed(t, levelRig(t, "surface", ipmiLifed))
	l := lanOf(t, r)
	waiting := r.clk.Waiters()
	ipmiSet(t, r.n, "restarting", 204)
	panicsOnce(t, 1, "redfish")
	addr := r.n.RedfishAddr().String()
	tried(t, addr, "/redfish/v1")
	servingAgain(t, addr)
	r.n.suitNow()
	l.in(replayAccount)
	if got := r.clk.Waiters(); got != waiting {
		t.Errorf("the clock holds %d timers after the crash, want the %d before", got, waiting)
	}
}

// An act that changes what the IPMI port does is answered once the port does it.
func TestIPMIPortSuits(t *testing.T) {
	r := modelServed(t, levelRig(t, "surface", ipmiLifed))
	l := lanOf(t, r)
	l.in(replayAccount)
	snap := snapshotOf(t, r.n)
	post := func(path, body string) func() int {
		return func() int {
			code, _ := adminSend(t, r.n, "POST", "/admin/v1/"+path, body)
			return code
		}
	}
	crash := post("surface/set", `{"controller":"bmc","surface":"ipmi","state":"crashed"}`)
	for _, act := range []struct {
		name   string
		do     func() int
		leaves string
	}{
		{"a crash", crash, "crashed"},
		{"a restore", post("restore", snap), "up"},
		{"a crash again", crash, "crashed"},
		{"a reset of the controller", post("controller/reset", `{"controller":"bmc"}`), "up"},
		{"a restart", post("surface/set", `{"controller":"bmc","surface":"ipmi","state":"restarting"}`), "restarting"},
		{"its end, as the clock crosses it", post("clock/advance", `{"by":"30s"}`), "up"},
	} {
		waits, free := make(chan struct{}), make(chan struct{})
		settling, release := sync.OnceFunc(func() { close(waits) }), sync.OnceFunc(func() { close(free) })
		faulting(t, func(_ int, unit string) {
			switch unit {
			case "ipmi-suiting":
				<-free
			case "ipmi-settling":
				settling()
			}
		})
		t.Cleanup(release)
		done := make(chan int, 1)
		go func() { done <- act.do() }()
		nodetest.Within(t, waits)
		release()
		if code := nodetest.Within(t, done); code/100 != 2 {
			t.Errorf("%s = %d", act.name, code)
		}
		onCrashPoint(nil)
		if rows := nodetest.SurfaceRows(t, r.n); rows[1].State != act.leaves {
			t.Errorf("%s leaves the surface %s, want %s", act.name, rows[1].State, act.leaves)
		}
	}
}

// The port of a level that serves no IPMI refuses from the start: the node waits for its socket to suit before it serves.
func TestIPMIPortFirst(t *testing.T) {
	waits, suited := make(chan struct{}, 1), make(chan struct{})
	release := sync.OnceFunc(func() { close(suited) })
	faulting(t, func(_ int, unit string) {
		switch unit {
		case "ipmi-suiting":
			<-suited
		case "ipmi-settling":
			select {
			case waits <- struct{}{}:
			default:
			}
		}
	})
	r := modelServed(t, levelsAccounts(t, "L2"))
	t.Cleanup(release)
	l := lanOf(t, r)
	nodetest.Within(t, waits)
	release()
	nodetest.SurfaceRows(t, r.n) // which answers once the port refuses
	wantUnreachable(t, "where none is served", l, r.n.IPMIAddr())
}

// A node that cannot keep the port of a crashed surface drops each datagram, and says so.
func TestIPMIPortUnkept(t *testing.T) {
	was := holdPackets
	holdPackets = func(*net.UDPConn) (*held, error) { return nil, errHold }
	t.Cleanup(func() { holdPackets = was })
	log := &guardedBuffer{}
	cfg := levelRig(t, "surface", ipmiLifed)
	cfg.Log = log
	r := modelServed(t, cfg)
	l := lanOf(t, r)
	s := l.in(replayAccount)
	ipmiSet(t, r.n, "crashed", 204)
	l.wantSilentAt("crashed, its port not kept", s, "ipmi-taken")
	if got := strings.Count(log.String(), "the IPMI port could not be kept"); got != 1 {
		t.Errorf("the log tells %d times of the port it could not keep, want once: %q", got, log.String())
	}
	ipmiSet(t, r.n, "up", 204)
	l.in(replayAccount)
}

// One node's accounts, as its IPMI asks for them, are those of the controller it has now.
func TestIPMIAccountsNow(t *testing.T) {
	r, made, _, paths := ipmiWritten(t, &guardedBuffer{}, "L1", "L2")
	a := ipmiAccounts{r.n}
	for _, c := range []struct {
		what string
		act  func()
	}{
		{"a crash", func() {
			panicsOnce(t, 1, "redfish")
			addr := r.n.RedfishAddr().String()
			tried(t, addr, "/redfish/v1")
			servingAgain(t, addr)
			onCrashPoint(nil)
		}},
		{"a move", func() { adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`) }},
	} {
		u, _ := a.User(made.UserName)
		if u.Login == nil || u.Standing == nil {
			t.Fatalf("before %s the account is unknown", c.what)
		}
		c.act()
		if !u.Login(true) || u.Standing() != ipmi.PrivilegeOperator {
			t.Errorf("after %s the account has no login or not the level of its role", c.what)
		}
		if got := r.fetch(t, "DELETE", paths[1], ""); got.Status/100 != 2 {
			t.Fatalf("DELETE = %d", got.Status)
		}
		if u.Login(true) || u.Standing() != 0 {
			t.Errorf("after %s a deleted account logs in or keeps its level", c.what)
		}
		r.enrolled(t, made)
		if u.Login(true) || u.Standing() != 0 {
			t.Errorf("after %s the account that took its name and user id passes for it", c.what)
		}
		paths[1] = accountsPath + "/3"
		if c.what == "a move" {
			break
		}
	}
	u, _ := a.User(made.UserName)
	if u.Standing == nil || u.Standing() != ipmi.PrivilegeOperator {
		t.Fatal("the account made again has not the level of its role")
	}
	snap := snapshotOf(t, r.n)
	lowered := strings.Replace(snap, `"roleId":"Operator"`, `"roleId":"ReadOnly"`, 1)
	if lowered == snap {
		t.Fatal("the snapshot holds no operator")
	}
	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", lowered)
	if got := u.Standing(); got != ipmi.PrivilegeUser {
		t.Errorf("an account of a lower role stands at level %d, want that of a user", got)
	}
}

// A node stuck in its IPMI service goes on serving Redfish and its operator, and reads nothing of what comes meanwhile beyond
// the two datagrams that its socket's goroutines hold.
func TestIPMIHeldUp(t *testing.T) {
	r, other := surfaceAccounts(t), surfaceAccounts(t)
	l, beside := lanOf(t, r), lanOf(t, other)
	s := l.in(replayAccount)
	entered, free := make(chan struct{}, 1), make(chan struct{})
	var first atomic.Bool
	var read atomic.Int32
	faulting(t, func(_ int, unit string) {
		switch unit {
		case "ipmi":
			if first.CompareAndSwap(false, true) {
				entered <- struct{}{}
				<-free
			}
		case "ipmi-accepted":
			read.Add(1)
		}
	})
	release := sync.OnceFunc(func() { close(free) })
	defer release()
	c := dialled(t, r.n)
	defer c.Close()
	ping := []byte{6, 0, 0xff, 6, 0, 0, 0x11, 0xbe, 0x80, 1, 0, 0}
	for range 100 { // as few as a socket's buffer surely holds
		_, err := c.Write(ping)
		testkit.Must(t, err)
	}
	nodetest.Within(t, entered)
	for _, n := range []*replay{r, other} {
		if got := n.redfish(t, replayAccount); got != 200 {
			t.Errorf("Redfish answers %d while IPMI is held up", got)
		}
		adminWant(t, n.n, 200, "GET", "/admin/v1/status", "")
	}
	if got := read.Load(); got > 3 {
		t.Errorf("the node read %d datagrams as it answered the first, want 3 at most", got)
	}
	beside.in(replayAccount)
	release()
	l.works("open before the node was held up", s) // whose command waits behind the pings
	if got := read.Load(); got < 101 {
		t.Errorf("the node read %d datagrams in all, want the 100 and the session's", got)
	}
}

// A request over IPMI is listed where it came, though others came and were answered before it was.
func TestIPMIRequestOrder(t *testing.T) {
	r := surfaceAccounts(t)
	l := lanOf(t, r)
	s := l.in(replayAccount)
	entered, free := make(chan struct{}, 1), make(chan struct{})
	var first atomic.Bool
	faulting(t, func(_ int, unit string) {
		if unit == "ipmi" && first.CompareAndSwap(false, true) {
			entered <- struct{}{}
			<-free
		}
	})
	release := sync.OnceFunc(func() { close(free) })
	defer release()
	done := make(chan error, 1)
	go func() { _, err := s.Command(l.ctx, 0x06, 0x3d, 0); done <- err }()
	nodetest.Within(t, entered)
	r.redfish(t, replayAccount)
	if got := r.n.requests(); len(got) != 1 || got[0].IPMI != nil {
		t.Errorf("with the command not answered yet, the requests are %+v", got)
	}
	release()
	testkit.Must(t, nodetest.Within(t, done))
	if got := r.n.requests(); len(got) != 2 || got[0].IPMI == nil || got[1].IPMI != nil {
		t.Errorf("the requests are %+v, want the command and then the read that came as it ran", got)
	}
}

// The sessions from before a BMC's part was replaced are never answered: not in the instant between the part's change and the
// boot that ends them either.
func TestIPMIPartReplacedAtOnce(t *testing.T) {
	r := replaceable(t)
	l := lanOf(t, r)
	s := l.in(replayAccount)
	brick(t, r)
	at := stopping(t, "act")
	done := make(chan int, 1)
	go func() {
		code, _ := adminSend(t, r.n, "POST", "/admin/v1/machine/replace", `{"component":"bmc","serial":"SN-0002"}`)
		done <- code
	}()
	nodetest.Within(t, at.at["act"])
	if !r.n.current().Down() {
		t.Error("the BMC answers before its boot")
	}
	l.wantSilent("the part replaced, its boot to come", s)
	at.letAll()
	if code := nodetest.Within(t, done); code != 204 {
		t.Errorf("the replace = %d, want 204", code)
	}
	testkit.Must(t, r.n.clk.Advance(r.n.model.bootTime("bmc")))
	l.ended("once it has booted", s)
}

// A datagram that a life took as it crashed is answered by the next, which has none of its sessions. Here it waits behind a
// move, which the crash undoes.
func TestIPMIEndedLife(t *testing.T) {
	r := modelServed(t, levelsAccounts(t, "L1", "L2"))
	l := lanOf(t, r)
	s := l.in(replayAccount)
	inside, draining := make(chan struct{}, 1), make(chan struct{}, 1)
	barred, crash := make(chan struct{}, 1), make(chan struct{})
	release := sync.OnceFunc(func() { close(crash) })
	defer release()
	var first atomic.Bool
	faulting(t, func(_ int, unit string) {
		switch unit {
		case "redfish":
			if first.CompareAndSwap(false, true) {
				inside <- struct{}{}
				<-crash
				panic("a bug in the request under way")
			}
		case "drain":
			draining <- struct{}{}
		case "barred":
			barred <- struct{}{}
		}
	})
	addr := r.n.RedfishAddr().String()
	go tried(t, addr, "/redfish/v1")
	nodetest.Within(t, inside)
	moved := levelLater(r.n, "b2")
	nodetest.Within(t, draining)
	answered := make(chan error, 1)
	go func() { _, err := s.Command(l.ctx, 0x06, 0x3d, 0); answered <- err }()
	nodetest.Within(t, barred)
	release()
	if err := nodetest.Within(t, answered); !errors.Is(err, ipmiclient.ErrSilent) {
		t.Errorf("a command in a session of the life that crashed: %v, want no answer", err)
	}
	if code := nodetest.Within(t, moved); code == 204 {
		t.Error("the move went on past the crash")
	}
	servingAgain(t, addr)
	l.works("after the crash", l.in(replayAccount))
}

// A datagram that comes while the node moves to another level is answered by that level, and one under way ends first.
func TestIPMIMoving(t *testing.T) {
	r := modelServed(t, levelsAccounts(t, "L1", "L2"))
	inside, draining, free := make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{})
	taken, barred := make(chan struct{}, 8), make(chan struct{})
	bar := sync.OnceFunc(func() { close(barred) })
	t.Cleanup(bar)
	var first atomic.Bool
	faulting(t, func(_ int, unit string) {
		switch unit {
		case "ipmi":
			if first.CompareAndSwap(false, true) {
				inside <- struct{}{}
				<-free
			}
		case "ipmi-taken":
			taken <- struct{}{}
		case "barred":
			bar()
		case "saved": // the door is shut until the datagram that came meanwhile is at it
			<-barred
		case "drain":
			draining <- struct{}{}
		}
	})
	pings := func() chan error {
		l := lanOf(t, r)
		l.c.Fence = false
		out := make(chan error, 1)
		go func() {
			_, err := l.c.Ping(l.ctx)
			out <- err
		}()
		return out
	}
	under := pings()
	nodetest.Within(t, inside)
	nodetest.Within(t, taken)
	moved := levelLater(r.n, "b2")
	nodetest.Within(t, draining)
	select {
	case code := <-moved:
		t.Fatalf("the move was answered %d with a datagram under way", code)
	default:
	}
	after := pings()
	nodetest.Within(t, taken)
	close(free)
	for what, got := range map[string]chan error{"under way": under, "that came meanwhile": after} {
		if err := nodetest.Within(t, got); err != nil {
			t.Errorf("the ping %s: %v", what, err)
		}
	}
	if code := nodetest.Within(t, moved); code != 204 {
		t.Errorf("the move = %d, want 204", code)
	}
	if r.n.Bundle() != "b2" {
		t.Errorf("the node is at %s", r.n.Bundle())
	}
}
