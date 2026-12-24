// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	proto "github.com/sineferro/roost/ipmi"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/internal/rmcp"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/testing/ipmiclient"
	surf "github.com/sineferro/tyto/view/life"
)

// The payload commands, and the parameters of serial over LAN.
const (
	deactivatePayload = 0x49
	setSerial         = 0x21
	getSerial         = 0x22
)

// serialOf gives the IPMI of the surface machine's BMC a life and serial over LAN, as keys state it.
func serialOf(keys string) []machines.Change {
	return []machines.Change{ipmiWithLife, machines.Replace(surfaceSet, "\nipmi: {", "\nipmi: {sol: {"+keys+"}, ")}
}

// noticed is serialOf with the host's power and another's end of the payload told.
func noticed(keys string) []machines.Change {
	return append(serialOf(keys), machines.Replace("families/plain.yaml", "defaults:\n",
		"defaults:\n  ipmi: {solNotices: {value: true, from: manual}}\n"))
}

// terminal is a console of r with a session that serial over LAN is active in.
type terminal struct {
	*lan
	r *replay
	s *ipmiclient.Session
	p *ipmiclient.SOL
}

func terminalOf(t *testing.T, r *replay) *terminal {
	t.Helper()
	l := lanOf(t, r)
	s := l.as(replayAccount, proto.PrivilegeAdministrator)
	return &terminal{l, r, s, l.activates("as opened", s)}
}

func (l *lan) activates(what string, s *ipmiclient.Session) *ipmiclient.SOL {
	l.t.Helper()
	p, err := s.Activate(l.ctx)
	if err != nil {
		l.t.Fatalf("%s: Activate Payload: %v", what, err)
	}
	return p
}

func (l *lan) wantInactive(what string, s *ipmiclient.Session, code uint8) {
	l.t.Helper()
	var got ipmiclient.CompletionError
	if _, err := s.Activate(l.ctx); !errors.As(err, &got) || uint8(got) != code {
		l.t.Errorf("%s: Activate Payload: %v, want the completion code %02x", what, err, code)
	}
}

// waits runs f without the fence of the console, so that it waits for what comes.
func (c *terminal) waits(f func()) {
	c.c.Fence = false
	defer func() { c.c.Fence = true }()
	f()
}

// shows reads the output until it is want long, acknowledging each packet.
func (c *terminal) shows(what, want string) {
	c.t.Helper()
	c.waits(func() {
		var got string
		for len(got) < len(want) {
			text, err := c.p.Read(c.ctx)
			if err != nil {
				c.t.Fatalf("%s: after %d of %d characters: %v", what, len(got), len(want), err)
			}
			got += text
		}
		if got != want {
			c.t.Errorf("%s: the console shows %d characters, which are not the %d of the host", what, len(got), len(want))
		}
	})
}

// wantQuiet checks that the node is done with what came before and has sent the console nothing since.
func (c *terminal) wantQuiet(what string) {
	c.t.Helper()
	c.pings(what) // after which the node looks once at what is due
	if m, err := c.p.Next(c.ctx); !errors.Is(err, ipmiclient.ErrSilent) {
		c.t.Errorf("%s: a packet of the number %d, status %02x and %d characters, %v; want none", what, m.Sequence, m.Status,
			len(m.Data), err)
	}
}

// told is the status of the next packet, which has no output.
func (c *terminal) told(what string, want uint8) {
	c.t.Helper()
	c.waits(func() {
		if m, err := c.p.Next(c.ctx); err != nil || m.Sequence != 0 || m.Status != want {
			c.t.Errorf("%s: a packet of the number %d and status %02x, %v; want the status %02x", what, m.Sequence, m.Status, err,
				want)
		}
	})
}

// types types text, of which the host must take so many characters.
func (c *terminal) types(what, text string, taken int) {
	c.t.Helper()
	if m, err := c.p.Type(c.ctx, text); err != nil || int(m.Accepted) != taken ||
		m.Status&rmcp.SOLNACK != 0 != (taken < len(text)) {
		c.t.Errorf("%s: %d characters taken with the status %02x, %v; want %d", what, m.Accepted, m.Status, err, taken)
	}
}

// typed is types, with the status that answers it.
func (c *terminal) typed(what, text string, taken int, status uint8) {
	c.t.Helper()
	if m, err := c.p.Type(c.ctx, text); err != nil || int(m.Accepted) != taken || m.Status != status {
		c.t.Errorf("%s: %d characters taken with the status %02x, %v; want %d with %02x", what, m.Accepted, m.Status, err, taken,
			status)
	}
}

func hostWrites(t *testing.T, r *replay, text string) {
	t.Helper()
	b, err := json.Marshal(map[string]string{"computer": "host", "text": text})
	testkit.Must(t, err)
	operated(t, r.n, "console-write", string(b))
}

// wantTyped checks what the host reads that was typed to it.
func wantTyped(t *testing.T, r *replay, what, want string) {
	t.Helper()
	var got struct{ Text string }
	testkit.Must(t, json.Unmarshal([]byte(adminWant(t, r.n, 200, "POST", "/admin/v1/machine/console",
		`{"computer":"host"}`)), &got))
	if got.Text != want {
		t.Errorf("%s: the host reads %d characters, which are not the %d typed", what, len(got.Text), len(want))
	}
}

// streaming gives a word each time the node has armed the wait for what is next due of serial over LAN, the last alone if
// more came.
func streaming(t *testing.T) <-chan struct{} {
	t.Helper()
	armed := make(chan struct{}, 1)
	faulting(t, func(_ int, unit string) {
		if unit == "ipmi-streaming" {
			select {
			case armed <- struct{}{}:
			default:
			}
		}
	})
	return armed
}

func TestIPMISerial(t *testing.T) {
	t.Run("T-IPMI-062", serialChannel)
	t.Run("T-IPMI-063", serialSwitched)
	t.Run("T-IPMI-070", serialFlows)
	t.Run("T-IPMI-071", serialOnce)
	t.Run("T-IPMI-072", serialLives)
	t.Run("T-IPMI-073", serialBounded)
}

func serialChannel(t *testing.T) {
	r := modelServed(t, levelRig(t, "surface", serialOf("")...))
	c := terminalOf(t, r)
	if got := c.runs("the channel", c.s, 0, 0x42, 0x0e); len(got) != 9 || got[0] != 1 || got[1] != 4 || got[2] != 1 ||
		got[3]&0xc0 != 0x80 {
		t.Errorf("Get Channel Info: %x, want the LAN channel 1 with sessions", got)
	}
	for _, which := range []byte{0x40, 0x80} {
		if got := c.runs("the channel's access", c.s, 0, getChannelAccess, 1, which); len(got) != 2 || got[0]&7 != 2 ||
			got[1] != 4 {
			t.Errorf("Get Channel Access of %#x: %x, want it always available, up to an administrator", which, got)
		}
	}
	c.walks(c.s, 1, 2, map[uint8]tableUser{2: {replayAccount.UserName, 0x14}})

	// The kept setting stays, which the reset of the system puts in force again. A payload that is active goes on.
	other := lanOf(t, r)
	other.runs("no messages for now", other.as(replayAccount, proto.PrivilegeAdministrator), 0, setChannelAccess, 1, 0x80, 0)
	hostWrites(t, r, "goes on")
	c.shows("while the channel takes no messages", "goes on")
	if _, err := lanOf(t, r).login(replayAccount); !errors.Is(err, ipmiclient.ErrSilent) {
		t.Errorf("while the channel takes no messages a login ends %v, want no answer", err)
	}
	testkit.Must(t, c.p.Deactivate(c.ctx))
	c.wantInactive("while the channel takes no messages", c.s, 0x81)
	c.runs("messages again", c.s, 0, setChannelAccess, 1, 0x82, 0)
	c.in(replayAccount)
	c.p = c.activates("with messages again", c.s)
	hostWrites(t, r, "seen")
	c.shows("with messages again", "seen")

	c.runs("no messages, kept", c.s, 0, setChannelAccess, 1, 0x40, 0)
	hostWrites(t, r, "still")
	c.shows("with messages in force", "still")
	resetAs(t, r, "PowerCycle")
	clockAdvanced(t, r.n, "10s")
	if _, err := lanOf(t, r).login(replayAccount); !errors.Is(err, ipmiclient.ErrSilent) {
		t.Errorf("as the host's reset puts what is kept in force a login ends %v, want no answer", err)
	}
	hostWrites(t, r, "POST")
	c.shows("after the host's reset", "POST")
}

func serialSwitched(t *testing.T) {
	changes := append(ipmiSwitchable("true"), ipmiWithLife,
		machines.Replace(surfaceSet, "\nipmi: {", "\nipmi: {sol: {}, "))
	r := modelServed(t, levelRig(t, "surface", changes...))
	c := terminalOf(t, r)
	patch := func(on bool) {
		t.Helper()
		if got := r.Fetch(t, "PATCH", protocolsPath, fmt.Sprintf(`{"IPMI":{"ProtocolEnabled":%v}}`, on)); got.Status/100 != 2 {
			t.Fatalf("the PATCH = %d", got.Status)
		}
	}
	patch(false)
	hostWrites(t, r, "unseen")
	c.wantSilent("off", c.s)
	patch(true)
	c.wantQuiet("on again")
	c.ended("on again", c.s)
	c = terminalOf(t, r)
	hostWrites(t, r, "seen")
	c.shows("on again", "seen")
}

func serialFlows(t *testing.T) {
	r := modelServed(t, levelRig(t, "surface", serialOf("sendThreshold: 4, accumulate: 50ms, retryInterval: 200ms")...))
	hostWrites(t, r, "before")
	c := terminalOf(t, r)
	if _, port, _ := net.SplitHostPort(r.n.IPMIAddr().String()); strconv.Itoa(int(c.p.Port)) != port {
		t.Errorf("the payload is at the port %d, want %s", c.p.Port, port)
	}
	logged := len(r.n.ipmiLog())
	hostWrites(t, r, "login: ")
	c.shows("at the threshold", "login: ")
	c.wantQuiet("once all is acknowledged")

	armed := streaming(t)
	hostWrites(t, r, "ok")
	nodetest.Within(t, armed)
	c.wantQuiet("under the threshold")
	clockAdvanced(t, r.n, "50ms")
	c.shows("once it waited for long enough", "ok")

	c.types("in a packet", "ro", 2)
	c.types("in another", "ot\r", 3)
	wantTyped(t, r, "typed", "root\r")

	// A console that does not say so has a packet again, as it was.
	c.wantQuiet("once all is acknowledged")
	hostWrites(t, r, "lost")
	c.waits(func() {
		first, err := c.p.Next(c.ctx)
		testkit.Must(t, err)
		nodetest.Within(t, armed)
		c.c.Fence = true
		c.wantQuiet("before the retry")
		c.c.Fence = false
		clockAdvanced(t, r.n, "200ms")
		if again, err := c.p.Next(c.ctx); err != nil || string(first.Data) != "lost" || again.Sequence != first.Sequence ||
			string(again.Data) != "lost" {
			t.Errorf("a packet lost comes again as the number %d of %d characters, %v", again.Sequence, len(again.Data), err)
		}
	})
	if got := len(r.n.ipmiLog()); got != logged {
		t.Errorf("the packets are logged as %d requests", got-logged)
	}
}

func serialOnce(t *testing.T) {
	r := modelServed(t, levelRig(t, "surface", serialOf("")...))
	c, other := terminalOf(t, r), lanOf(t, r)
	s := other.as(replayAccount, proto.PrivilegeAdministrator)
	other.wantInactive("from another session", s, 0x80)
	hostWrites(t, r, "goes on")
	c.shows("refused to another", "goes on")
	testkit.Must(t, c.p.Deactivate(c.ctx))
	other.activates("once it is deactivated", s)
}

func serialLives(t *testing.T) {
	r := modelServed(t, levelRig(t, "surface", serialOf("")...))
	c := terminalOf(t, r)
	testkit.Must(t, c.p.Deactivate(c.ctx))
	hostWrites(t, r, "unseen")
	c.wantQuiet("deactivated")
	c.p = c.activates("again", c.s)

	resetAs(t, r, "ForceOff")
	clockAdvanced(t, r.n, "10s")
	c.wantQuiet("as the host goes off")
	c.typed("to a host that is off", "lost", 4, 0)
	resetAs(t, r, "On")
	clockAdvanced(t, r.n, "10s")
	c.wantQuiet("as the host comes on")
	wantTyped(t, r, "typed while it was off", "")
	hostWrites(t, r, "POST")
	c.shows("after the power cycle", "POST")
	c.wantQuiet("once it is acknowledged")

	adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
	hostWrites(t, r, "as it boots")
	bmcBooted(t, r.n)
	c.wantQuiet("after the reset of the controller")
	c.ended("after the reset of the controller", c.s)
	terminalOf(t, r)
}

func serialBounded(t *testing.T) {
	r := modelServed(t, levelRig(t, "surface", serialOf("")...))
	c := terminalOf(t, r)
	const line, kept = 4000, 64 << 10
	var (
		wrote, got strings.Builder
		first      int
		cut        []int
		m          rmcp.SOL
	)
	takes := func() {
		var err error
		m, err = c.p.Next(c.ctx)
		testkit.Must(t, err)
		if m.Status&rmcp.SOLOverrun != 0 {
			first, cut = got.Len(), append(cut, got.Len())
		}
		got.Write(m.Data)
	}
	acks := func() {
		testkit.Must(t, c.p.Send(c.ctx, rmcp.SOL{Acked: m.Sequence, Accepted: uint8(len(m.Data))}))
	}
	c.waits(func() {
		for i := range 2 * kept / line {
			text := strings.Repeat(string(rune('a'+i%26)), line)
			hostWrites(t, r, text)
			wrote.WriteString(text)
			if i == 0 {
				takes() // now, or the host may pass the bound before the node has sent anything
			}
		}
		for !strings.HasSuffix(wrote.String(), got.String()[first:]) || got.Len() < first+kept {
			acks()
			takes()
		}
		acks()
	})
	if len(cut) != 1 || got.String()[:first] != wrote.String()[:first] || got.Len() != first+kept {
		t.Errorf("the console shows %d characters, cut at %d, want the first that went and the last %d", got.Len(), cut, kept)
	}
	if lost := r.n.Validity().SOLLost; lost != uint64(wrote.Len()-got.Len()) {
		t.Errorf("the status tells of %d characters lost, want %d", lost, wrote.Len()-got.Len())
	}

	const room = 4 << 10
	text := strings.Repeat("0123456789", room/10+20)
	const fits = room / 200 * 200
	for at := 0; at < fits; at += 200 {
		c.types(fmt.Sprintf("after %d", at), text[at:at+200], 200)
	}
	c.types("to a host that has no room for it all", text[fits:fits+200], 0)
	c.types("what it has room for", text[fits:room], room-fits)
	c.types("to a host that has no room", "x", 0)
	wantTyped(t, r, "as far as it had room", text[:room])
	c.types("once it has read", "x", 1)
}

// What ends the surface or its sessions ends serial over LAN, and nothing of it is sent after.
func TestIPMISerialEnds(t *testing.T) {
	r := modelServed(t, levelRig(t, "surface", serialOf("")...))
	made := controller.Account{UserName: "made", Password: "made-pw-0123", RoleID: "Administrator"}
	again := func(what string, c *terminal) {
		t.Helper()
		hostWrites(t, r, "unseen")
		c.wantQuiet(what)
		testkit.Must(t, terminalOf(t, r).p.Deactivate(c.ctx))
	}
	for _, state := range []string{"crashed", "restarting"} {
		c := terminalOf(t, r)
		ipmiSet(t, r.n, state, 204)
		hostWrites(t, r, "unseen")
		ipmiSet(t, r.n, "up", 204)
		again(state, c)
	}
	c := terminalOf(t, r)
	ipmiSet(t, r.n, "stuck", 204)
	hostWrites(t, r, "late")
	c.wantSilent("stuck", nil)
	if err := c.unanswered(func() {}, func() error { _, err := c.p.Next(c.ctx); return err }); err != ipmiclient.ErrSilent {
		t.Errorf("stuck: %v, want no packet", err)
	}
	ipmiSet(t, r.n, "up", 204)
	c.shows("stuck no more", "late")
	testkit.Must(t, c.p.Deactivate(c.ctx))

	c = terminalOf(t, r)
	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snapshotOf(t, r.n))
	again("restored", c)

	c = terminalOf(t, r)
	clockAdvanced(t, r.n, "2m")
	again("its session timed out", c)

	r.enrolled(t, made)
	c = &terminal{lan: lanOf(t, r), r: r}
	c.s = c.as(made, proto.PrivilegeAdministrator)
	c.p = c.activates("of an account made", c.s)
	if got := r.Fetch(t, "DELETE", accountsPath+"/2", ""); got.Status/100 != 2 {
		t.Fatalf("a delete = %d", got.Status)
	}
	again("its account gone", c)

	c = terminalOf(t, r)
	restarts := make(chan struct{})
	var once sync.Once
	faulting(t, func(_ int, unit string) {
		switch unit {
		case "ipmi-streaming":
			once.Do(func() { panic("a bug as it streams") })
		case "restart":
			close(restarts)
		}
	})
	hostWrites(t, r, "unseen")
	nodetest.Within(t, restarts)
	servingAgain(t, r.n.RedfishAddr().String())
	onCrashPoint(nil)
	c = terminalOf(t, r)
	hostWrites(t, r, "seen")
	c.shows("after a crash of the node", "seen")
}

// Output goes to where the session last spoke from, whoever spoke to the node since.
func TestIPMISerialPeer(t *testing.T) {
	// speaks has the session speak from a socket of its own, and gives that.
	speaks := func(t *testing.T, r *replay, beside *lan, s *ipmiclient.Session) net.Conn {
		t.Helper()
		conn := dialled(t, r.n)
		t.Cleanup(func() { conn.Close() })
		text, err := rmcp.SOL{Acked: 1}.MarshalBinary()
		testkit.Must(t, err)
		b, err := s.Seal(rmcp.PayloadSOL, text)
		testkit.Must(t, err)
		_, err = conn.Write(b)
		testkit.Must(t, err)
		beside.pings("after it moved")
		return conn
	}
	for name, moves := range map[string]struct{ held, active bool }{
		"that activated it":            {},
		"that it moved to as it waits": {held: true},
		"that it moved to since":       {active: true},
	} {
		t.Run(name, func(t *testing.T) {
			r := modelServed(t, levelRig(t, "surface", serialOf("")...))
			beside, a, b := lanOf(t, r), patientOf(t, r), patientOf(t, r)
			faultArmed(t, r.n, `{"kind":"ipmi-latency","netFn":6,"delay":"3s","count":2}`)
			done := make(chan *ipmiclient.SOL, 1)
			go func() {
				p, err := a.s.Activate(a.ctx)
				if err != nil {
					t.Error(err)
				}
				done <- p
			}()
			nodetest.Within(t, a.sent)
			beside.pings("as the activation waits")
			var moved net.Conn
			if moves.held {
				moved = speaks(t, r, beside, a.s)
			}
			other := b.asks(beside, sessionLevel, 4)
			clockAdvanced(t, r.n, "3s") // at which both are due, the other console's last
			c := &terminal{a.lan, r, a.s, nodetest.Within(t, done)}
			testkit.Must(t, nodetest.Within(t, other))
			faultsCleared(t, r.n)
			if moves.active {
				moved = speaks(t, r, beside, a.s)
			}
			hostWrites(t, r, "seen")
			if moved == nil {
				c.shows("at the one that activated it", "seen")
			} else {
				testkit.Must(t, moved.SetReadDeadline(time.Now().Add(surfaceWait)))
				got := make([]byte, 1024)
				const kind = 5 // the place of the payload's type, beside two flags
				if n, err := moved.Read(got); err != nil || n <= kind || got[kind]&0x3f != rmcp.PayloadSOL {
					t.Errorf("where it moved to %d bytes, %v, want the output", n, err)
				}
			}
		})
	}
}

// Output goes out of the socket that the node listens on now, whatever the console that it last streamed to had spoken to
// before its surface restarted.
func TestIPMISerialRestarted(t *testing.T) {
	r := modelServed(t, levelRig(t, "surface", serialOf("")...))
	conn := dialled(t, r.n)
	from := conn.LocalAddr() // the console goes, and a socket bound to its address has no client to read what comes
	first := lanOn(t, conn)
	first.activates("before the restart", first.as(replayAccount, proto.PrivilegeAdministrator))
	testkit.Must(t, first.c.Close())
	old, err := net.DialUDP("udp", from.(*net.UDPAddr), r.n.IPMIAddr().(*net.UDPAddr))
	testkit.Must(t, err)
	t.Cleanup(func() { old.Close() })
	ipmiSet(t, r.n, "restarting", 204)
	ipmiSet(t, r.n, "up", 204)

	beside, a := lanOf(t, r), patientOf(t, r)
	faultArmed(t, r.n, `{"kind":"ipmi-latency","netFn":6,"delay":"3s","count":1}`)
	done := make(chan *ipmiclient.SOL, 1)
	go func() {
		p, err := a.s.Activate(a.ctx)
		if err != nil {
			t.Error(err)
		}
		done <- p
	}()
	nodetest.Within(t, a.sent)
	beside.pings("as the activation waits")
	text, err := rmcp.SOL{Acked: 1}.MarshalBinary()
	testkit.Must(t, err)
	b, err := a.s.Seal(rmcp.PayloadSOL, text)
	testkit.Must(t, err)
	_, err = old.Write(b) // the session moves to the address that the node streamed to before
	testkit.Must(t, err)
	beside.pings("after it moved")
	clockAdvanced(t, r.n, "3s")
	nodetest.Within(t, done)
	faultsCleared(t, r.n)
	hostWrites(t, r, "seen")
	testkit.Must(t, old.SetReadDeadline(time.Now().Add(surfaceWait)))
	got := make([]byte, 1024)
	const kind = 5 // the place of the payload's type, beside two flags
	if n, err := old.Read(got); err != nil || n <= kind || got[kind]&0x3f != rmcp.PayloadSOL {
		t.Errorf("at the address of before the restart %d bytes, %v, want the output", n, err)
	}
}

// A life that ended sends nothing more and waits for nothing, whether its context or its door says so.
func TestIPMISerialLeft(t *testing.T) {
	r := modelServed(t, levelRig(t, "levels", append(nodetest.WithAccounts("levels"), machines.Replace(
		"platforms/levels/controllers/bmc/L1.yaml", "stated:", "ipmi: {sol: {}}\nstated:"))...))
	terminalOf(t, r)
	l := r.n.lifeNow()
	left := func(what string, ctx context.Context) {
		t.Helper()
		if !l.ipmi.engine.Streaming().IsValid() {
			t.Fatalf("%s: no console is active, so that nothing is told", what)
		}
		if next, on, served := r.n.stream(ctx, l); served || !next.IsZero() || on[1] != nil || on[2] != nil {
			t.Errorf("%s: served: %v, with the next at %v", what, served, next)
		}
	}
	over, cancel := context.WithCancel(t.Context())
	cancel()
	left("its context over", over)
	adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
	hostWrites(t, r, "unseen")
	left("its door moved", t.Context())
}

// A family that has its controllers tell of the host tells of it as it goes off and as it comes on, and takes nothing between.
func TestIPMISerialNotices(t *testing.T) {
	r := modelServed(t, levelRig(t, "surface", noticed("")...))
	c := terminalOf(t, r)
	resetAs(t, r, "ForceOff")
	c.types("to a host that is going off", "x", 1)
	c.wantQuiet("as the host is going off")
	clockAdvanced(t, r.n, "10s")
	c.told("as the host goes off", rmcp.SOLNACK|rmcp.SOLUnavailable)
	c.typed("to a host that is off", "x", 0, rmcp.SOLNACK|rmcp.SOLUnavailable)
	resetAs(t, r, "On")
	clockAdvanced(t, r.n, "10s")
	c.told("as the host comes on", rmcp.SOLNACK)
	other := lanOf(t, r)
	other.runs("a deactivation by another", other.as(replayAccount, proto.PrivilegeAdministrator), 0, deactivatePayload,
		1, 1, 0, 0, 0, 0)
	c.told("as another ends it", rmcp.SOLNACK|rmcp.SOLDeactivating)
}

// A stale surface shows the console as it was, and catches up. What is typed is the host's at once.
func TestIPMISerialStale(t *testing.T) {
	r := modelServed(t, levelRig(t, "surface", noticed("")...))
	c := terminalOf(t, r)
	hostWrites(t, r, "before")
	c.shows("up", "before")
	hostWrites(t, r, "sent,")
	c.pings("as the first is sent")
	hostWrites(t, r, "waits")
	ipmiSet(t, r.n, "stale", 204)
	hostWrites(t, r, "after")
	c.shows("stale", "sent,waits")
	c.types("to a stale surface", "x", 1)
	wantTyped(t, r, "typed to a stale surface", "x")
	testkit.Must(t, c.p.Deactivate(c.ctx))
	c.p = c.activates("stale", c.s)
	hostWrites(t, r, " and more")
	resetAs(t, r, "ForceOff")
	clockAdvanced(t, r.n, "10s")
	c.typed("to a host that has gone off since", "x", 0, rmcp.SOLNACK)
	c.typed("nothing to it", "", 0, 0)
	c.answers("a setting", c.s, 0, ipmitable.NetFnTransport, setSerial, 1, 1, 0)
	if got := c.answers("the setting", c.s, 0, ipmitable.NetFnTransport, getSerial, 1, 1, 0, 0); len(got) != 2 || got[1] != 1 {
		t.Errorf("stale: serial over LAN is %x, want it enabled as it was", got)
	}
	c.wantQuiet("stale")
	ipmiSet(t, r.n, "up", 204)
	c.told("up again, whose host is off", rmcp.SOLNACK|rmcp.SOLUnavailable)
	c.shows("up again, what was written before it was activated too", "after and more")
	if got := c.answers("the setting", c.s, 0, ipmitable.NetFnTransport, getSerial, 1, 1, 0, 0); len(got) != 2 || got[1] != 0 {
		t.Errorf("up again: serial over LAN is %x, want it disabled", got)
	}

	ipmiSet(t, r.n, "stale", 204)
	resetAs(t, r, "On")
	clockAdvanced(t, r.n, "10s")
	c.typed("to a host that has come on since", "x", 1, rmcp.SOLUnavailable)
	c.typed("nothing to it", "", 0, rmcp.SOLUnavailable)
	wantTyped(t, r, "typed to a host that has come on since", "x")
	c.wantQuiet("stale, as the host comes on")
	ipmiSet(t, r.n, "up", 204)
	c.told("up again, whose host is on", rmcp.SOLNACK)
	ipmiSet(t, r.n, "stale", 204)
	const kept = 64 << 10
	text := strings.Repeat("0123456", kept/7+1)
	for at := 0; at < len(text); at += 3000 {
		hostWrites(t, r, text[at:min(at+3000, len(text))])
	}
	c.wantQuiet("stale, as the console drops what it had")
	ipmiSet(t, r.n, "up", 204)
	c.shows("up again, past the bound", text[len(text)-kept:])
}

// A stale console shows as much of what it had as the machine still keeps, from where that starts, and never what came after.
func TestIPMIStaleConsole(t *testing.T) {
	r := modelServed(t, levelRig(t, "surface", serialOf("")...))
	const kept, end = 64 << 10, 1000
	text := strings.Repeat("0123456", (end+kept)/7+1)
	at := 0
	writes := func(to int) {
		for ; at < to; at = min(at+3000, to) {
			hostWrites(t, r, text[at:min(at+3000, to)])
		}
	}
	writes(end)
	stale := console{r.n.model.m, "host"}.frozen()
	for _, c := range []struct {
		name            string
		wrote           int
		after, from, to uint64
	}{
		{"all that it had", end, 0, 0, end},
		{"what came after it left out", end + 500, 400, 400, end},
		{"and past its end", end + 500, end + 100, end, end},
		{"part of it dropped", kept + 600, 400, 600, end},
		{"all of it dropped, which is none that it can tell of", kept + end, 400, 400, 400},
	} {
		writes(c.wrote)
		b, from, more := stale.Output(c.after)
		if from != c.from || string(b) != text[c.from:c.to] || more != nil {
			t.Errorf("%s: %d characters from %d, want %d from %d", c.name, len(b), from, c.to-c.from, c.from)
		}
	}
}

// A load that leaves the whole controller stuck holds the output back, until Redfish is up again.
func TestIPMISerialLoad(t *testing.T) {
	r := modelServed(t, levelRig(t, "surface", append(serialOf(""), machines.Replace(surfaceSet, "  surface-life:",
		"  load: {scope: controller, last: {when: {requests: 2, within: 1h}, recovers: 0}}\n  surface-life:"))...))
	c := terminalOf(t, r)
	r.redfish(t, replayAccount)
	nodetest.Answered(t, r.n)
	nodetest.Sent(t, r.n.RedfishAddr().String(), "/redfish/v1", "") // the one that finds it stuck
	awaitSurface(t, r.n, surf.Stuck)
	hostWrites(t, r, "late")
	c.wantSilent("stuck by a load of the controller", nil)
	wantSet(t, r.n, "up", "")
	c.shows("stuck no more", "late")
}

// The commands are requests that faults meet. The packets are none.
func TestIPMISerialFaults(t *testing.T) {
	r := modelServed(t, levelRig(t, "surface", serialOf("")...))
	l := lanOf(t, r)
	s := l.as(replayAccount, proto.PrivilegeAdministrator)
	faultArmed(t, r.n, `{"kind":"ipmi-latency","netFn":6,"command":72,"delay":"3s","count":1}`)
	done := make(chan *ipmiclient.SOL, 1)
	l.c.Fence = false
	beside := lanOf(t, r)
	waiting := r.clk.Waiters()
	go func() {
		p, err := s.Activate(l.ctx)
		if err != nil {
			t.Error(err)
		}
		done <- p
	}()
	testkit.Must(t, r.clk.BlockUntil(waiting+1, surfaceWait))
	hostWrites(t, r, "unseen")
	beside.pings("as the activation waits")
	clockAdvanced(t, r.n, "3s")
	c := &terminal{l, r, s, nodetest.Within(t, done)}
	l.c.Fence = true
	faultsCleared(t, r.n)

	faultArmed(t, r.n, `{"kind":"ipmi-drop"}`)
	hostWrites(t, r, "seen")
	c.shows("while each request is dropped", "seen")
	c.types("while each request is dropped", "x", 1)
	wantFaultsApplied(t, r.n, "after the packets", 0)
}

// roamer is a socket that asks at any address of the node, and knows where what it read last came from.
type roamer struct {
	*net.UDPConn
	to   netip.AddrPort
	from atomic.Pointer[netip.AddrPort]
}

func (a *roamer) Write(b []byte) (int, error) { return a.WriteToUDPAddrPort(b, a.to) }

func (a *roamer) Read(b []byte) (int, error) {
	n, from, err := a.ReadFromUDPAddrPort(b)
	from = netip.AddrPortFrom(from.Addr().Unmap(), from.Port())
	a.from.Store(&from)
	return n, err
}

// Output comes from the address that the console asked, at a node of every address.
func TestIPMISerialFrom(t *testing.T) {
	cfg := levelRig(t, "surface", serialOf("")...)
	res, err := cfg.Resolved(t)
	testkit.Must(t, err)
	made := cfg.config()
	made.IPMIAddr = "0.0.0.0:0"
	n, err := New(res, made, clock.NewDriven(epoch))
	testkit.Must(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- n.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		testkit.Must(t, nodetest.Within(t, served))
	})
	r := &replay{n: n}
	hosts := loopbacks4()
	conn, err := net.Dial("udp", net.JoinHostPort(hosts[len(hosts)-1], strconv.Itoa(n.IPMIAddr().(*net.UDPAddr).Port)))
	testkit.Must(t, err)
	l := lanOn(t, conn)
	s := l.as(replayAccount, proto.PrivilegeAdministrator)
	c := &terminal{l, r, s, l.activates("at another address", s)}
	other := lanOn(t, dialled(t, n))
	other.pings("from another console")
	hostWrites(t, r, "seen")
	c.shows("at another address", "seen")
	other.runs("from another console", other.as(replayAccount, proto.PrivilegeAdministrator), 0, deactivatePayload,
		1, 1, 0, 0, 0, 0)
	c.wantQuiet("as the other ends it")

	port := netip.MustParseAddrPort(n.IPMIAddr().String()).Port()
	at := func(host string) netip.AddrPort { return netip.AddrPortFrom(netip.MustParseAddr(host), port) }
	socket, err := net.ListenUDP("udp4", nil)
	testkit.Must(t, err)
	asks := &roamer{UDPConn: socket, to: at(hosts[0])}
	l = lanOn(t, asks)
	s = l.as(replayAccount, proto.PrivilegeAdministrator)
	c = &terminal{l, r, s, l.activates("at the first address", s)}
	asks.to = at(hosts[len(hosts)-1])
	c.types("at another since", "x", 1)
	hostWrites(t, r, "seen")
	c.shows("at another since", "seen")
	if from := *asks.from.Load(); from != asks.to {
		t.Errorf("the output comes from %v, want the address asked last, %v", from, asks.to)
	}
}

// Serial over LAN needs no life of either surface.
func TestIPMISerialAlone(t *testing.T) {
	r := modelServed(t, levelRig(t, "counted"))
	l := lanOf(t, r)
	s := l.as(replayAccount, proto.PrivilegeOperator)
	c := &terminal{l, r, s, l.activates("with no surface-life", s)}
	text := strings.Repeat("seen", 24)
	hostWrites(t, r, text)
	c.shows("with no surface-life", text)
}

// The status says what serial over LAN is served with, and whose that is.
func TestIPMISerialRows(t *testing.T) {
	rows := func(n *Node) (out []string) {
		for _, s := range n.Validity().Source {
			if name, ok := strings.CutPrefix(s.Name, "IPMI SOL "); ok {
				out = append(out, fmt.Sprint(name, "=", s.Value, " ", s.From))
			}
		}
		return out
	}
	want := func(n *Node, what string, want ...string) {
		t.Helper()
		if got := rows(n); !slices.Equal(got, want) {
			t.Errorf("%s: the status has\n%q\nwant\n%q", what, got, want)
		}
	}
	want(modelServed(t, levelRig(t, "counted")).n, "stated", "computer=host manual", "bit rate=115200 manual",
		"enabled=true manual", "level=operator manual", "accumulate interval=50ms manual", "send threshold=96 manual",
		"retries=3 manual", "retry interval=200ms manual")
	none := modelServed(t, levelRig(t, "surface")).n
	want(none, "none served")
	r := modelServed(t, levelRig(t, "surface", serialOf("level: operator")...))
	defaults := []string{"computer=host provisional", "bit rate=not told provisional", "enabled=true provisional",
		"level=operator manual", "accumulate interval=100ms provisional", "send threshold=1 provisional",
		"retries=7 provisional", "retry interval=100ms provisional"}
	want(r.n, "by default", defaults...)
	before := r.n.Validity().Source
	after := slices.Clone(before)
	r.n.model.solNow(after, none.current())
	if !reflect.DeepEqual(after, before) {
		t.Error("a controller that serves none changes the rows")
	}
	snap := snapshotOf(t, r.n)
	l := lanOf(t, r)
	s := l.as(replayAccount, proto.PrivilegeAdministrator)
	l.answers("the retries", s, 0, ipmitable.NetFnTransport, setSerial, 1, 4, 2, 10)
	changed := slices.Clone(defaults)
	changed[6] = "retries=2 client"
	want(r.n, "set by a client", changed...)
	adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
	bmcBooted(t, r.n)
	want(r.n, "after a reset of the controller", changed...)
	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
	want(r.n, "restored", defaults...)
}
