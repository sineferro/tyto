// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/netip"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/node/board"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/operator"
)

// firmware is the firmware's forwarded services as a test plays them, at the addresses the controller forwards from: a TCP
// service that echoes, and a UDP one that answers each datagram with it after "re:".
type firmware struct {
	conns   chan net.Conn // the connections the TCP service took, which it echoes on
	packets chan []byte   // the datagrams the UDP service took
}

func playFirmware(t *testing.T, e *emuNode) *firmware {
	t.Helper()
	c := e.n.bmc.(*emulatedBMC).Emulator()
	ln, err := net.Listen("unix", c.Addr().String())
	testkit.Must(t, err)
	pc, err := net.ListenUDP("udp", c.PacketAddr().(*net.UDPAddr))
	testkit.Must(t, err)
	fw := &firmware{conns: make(chan net.Conn, 16), packets: make(chan []byte, 16)}
	t.Cleanup(func() { ln.Close(); pc.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			fw.conns <- conn
			go func() { _, _ = io.Copy(conn, conn); conn.Close() }()
		}
	}()
	go func() {
		buf := make([]byte, 2048)
		for {
			n, from, err := pc.ReadFromUDPAddrPort(buf)
			if err != nil {
				return
			}
			fw.packets <- append([]byte(nil), buf[:n]...)
			_, _ = pc.WriteToUDPAddrPort(append([]byte("re:"), buf[:n]...), from)
		}
	}()
	return fw
}

// forwarding serves a node that emulates its BMC, with its sockets made and the firmware's services played, before the
// firmware has answered.
func forwarding(t *testing.T) (*emuNode, *firmware) {
	t.Helper()
	e, _ := socketed(t)
	return e, playFirmware(t, e)
}

// socketed serves a node that emulates its BMC and takes the process it runs, once Serve has made the node's sockets and had
// them suit what the firmware does now.
func socketed(t *testing.T) (*emuNode, *qemutest.Proc) {
	t.Helper()
	cfg, p := emuRig(t, true)
	at := unitsAt(t, "sockets-made")
	e, f := emuUp(t, cfg, p)
	nodetest.Within(t, at["sockets-made"])
	return e, f
}

// answers has the firmware answer, as the controller tells when the service of the run it started last does.
func (e *emuNode) answers() {
	e.n.bmc.(*emulatedBMC).Word(emulated.Word{Kind: emulated.Ready, Run: e.startedRun()})
}

// heldBack is how many datagrams a latency holds back.
func (e *emuNode) heldBack() int {
	return e.n.bmc.(*emulatedBMC).HeldBack()
}

func (e *emuNode) dial(t *testing.T) net.Conn {
	t.Helper()
	c, err := net.Dial("tcp", e.n.RedfishAddr().String())
	testkit.Must(t, err)
	t.Cleanup(func() { c.Close() })
	return c
}

// wantReset dials the node and says whether the connection was reset: at the dial, where the reset came before the connect
// returned, or at the first read.
func (e *emuNode) wantReset(t *testing.T, what string) {
	t.Helper()
	c, err := net.Dial("tcp", e.n.RedfishAddr().String())
	if err == nil {
		defer c.Close()
		_ = c.SetReadDeadline(time.Now().Add(failsafe))
		_, err = c.Read(make([]byte, 1))
	}
	nodetest.WantReset(t, err, what)
}

func (e *emuNode) dialPackets(t *testing.T) *net.UDPConn {
	t.Helper()
	c, err := net.Dial("udp", e.n.IPMIAddr().String())
	testkit.Must(t, err)
	t.Cleanup(func() { c.Close() })
	return c.(*net.UDPConn)
}

// echoed writes text to c and says what the firmware's echo of it is.
func echoed(t *testing.T, c net.Conn, text string) string {
	t.Helper()
	_, err := c.Write([]byte(text))
	testkit.Must(t, err)
	b := make([]byte, len(text))
	_ = c.SetReadDeadline(time.Now().Add(failsafe))
	_, err = io.ReadFull(c, b)
	testkit.Must(t, err)
	return string(b)
}

func answeredOn(t *testing.T, c *net.UDPConn, text string) string {
	t.Helper()
	_, err := c.Write([]byte(text))
	testkit.Must(t, err)
	b := make([]byte, 256)
	_ = c.SetReadDeadline(time.Now().Add(failsafe))
	n, err := c.Read(b)
	testkit.Must(t, err)
	return string(b[:n])
}

func addFault(t *testing.T, n *Node, body string) (int, string) {
	t.Helper()
	return nodetest.AdminSend(t, n, "POST", "/admin/v1/protocol/faults/add", body)
}

func listedFaults(t *testing.T, n *Node) []operator.Fault {
	t.Helper()
	_, body := nodetest.AdminSend(t, n, "GET", "/admin/v1/protocol/faults", "")
	var out []operator.Fault
	testkit.Must(t, json.Unmarshal([]byte(body), &out))
	return out
}

func TestEmulatedForward(t *testing.T) {
	t.Run("a connection and a datagram reach the firmware and come back whole, from the node's addresses", func(t *testing.T) {
		e, fw := forwarding(t)
		e.answers()
		big := string(bytes.Repeat([]byte("0123456789"), 40_000))
		c := e.dial(t)
		if got := echoed(t, c, big); got != big {
			t.Error("the echo of a large body differs from the body")
		}
		(<-fw.conns).Close()
		u := e.dialPackets(t)
		if got := answeredOn(t, u, "ping"); got != "re:ping" {
			t.Errorf("the datagram's answer is %q", got)
		}
		if got := <-fw.packets; string(got) != "ping" {
			t.Errorf("the firmware took %q", got)
		}
	})
	t.Run("the sockets refuse until the firmware answers, and once it is stopped, ending what was open", func(t *testing.T) {
		e, _ := forwarding(t)
		nodetest.WantRefused(t, e.n.RedfishAddr().String(), "the firmware has not answered")
		e.answers()
		open := e.dial(t)
		if got := echoed(t, open, "a"); got != "a" {
			t.Fatalf("echo %q", got)
		}
		flows := e.n.bmc.(*emulatedBMC).Flows()
		answeredOn(t, e.dialPackets(t), "p")
		if flows.Len() != 1 {
			t.Fatalf("%d flows after a datagram was answered", flows.Len())
		}
		operated(t, e.n, "ac-loss", feedA)
		nodetest.WantRefused(t, e.n.RedfishAddr().String(), "AC is lost")
		if flows.Len() != 0 {
			t.Errorf("%d flows outlived the AC loss", flows.Len())
		}
		_ = open.SetReadDeadline(time.Now().Add(failsafe))
		_, err := open.Read(make([]byte, 1))
		nodetest.WantReset(t, err, "the connection open at the AC loss")
		u := e.dialPackets(t)
		_, _ = u.Write([]byte("x"))
		_ = u.SetReadDeadline(time.Now().Add(failsafe))
		if _, err := u.Read(make([]byte, 8)); !errors.Is(err, syscall.ECONNREFUSED) {
			t.Errorf("a datagram while AC is lost read %v, want it refused", err)
		}
		operated(t, e.n, "ac-restore", feedA)
		e.run(t)
		nodetest.WantRefused(t, e.n.RedfishAddr().String(), "the firmware has started again and not answered")
		e.answers()
		if got := echoed(t, e.dial(t), "b"); got != "b" {
			t.Errorf("echo after the restore %q", got)
		}
	})
	t.Run("an answer told of a run the node has since ended raises nothing, and the answer of the run it started does",
		func(t *testing.T) {
			e, _ := forwarding(t)
			ended := e.startedRun()
			operated(t, e.n, "ac-cycle", hostBody)
			e.run(t)
			if e.startedRun() == ended {
				t.Fatal("the cycle started no run of its own")
			}
			e.n.bmc.(*emulatedBMC).Word(emulated.Word{Kind: emulated.Ready, Run: ended})
			nodetest.WantRefused(t, e.n.RedfishAddr().String(), "the ended run answered")
			e.answers()
			if got := echoed(t, e.dial(t), "a"); got != "a" {
				t.Errorf("echo once the run started answered %q", got)
			}
		})
	t.Run("a loss told of a run the node has since ended cuts nothing of the run it started", func(t *testing.T) {
		e, _ := forwarding(t)
		ended := e.startedRun()
		operated(t, e.n, "ac-cycle", hostBody)
		e.run(t)
		e.answers()
		open := e.dial(t)
		echoed(t, open, "a")
		e.n.bmc.(*emulatedBMC).Word(emulated.Word{Kind: emulated.Lost, Run: ended})
		if got := echoed(t, open, "b"); got != "b" {
			t.Errorf("echo on the connection open at the ended run's loss %q", got)
		}
	})
	t.Run("a start that finds the UDP port taken moves the forward, and the datagrams after it reach the firmware there",
		func(t *testing.T) {
			e, _ := socketed(t)
			c := e.n.bmc.(*emulatedBMC).Emulator()
			old := c.PacketAddr().String()
			e.p.Configure(e.p.Path, qemutest.Conf{Dies: 1,
				Die: "qemu-system-arm: -netdev user,id=n0: Could not set up host forwarding rule 'udp:" + old + "-:623'\n"})
			operated(t, e.n, "ac-cycle", hostBody)
			e.run(t)
			if now := c.PacketAddr().String(); now == old {
				t.Fatalf("the forward stayed at %s", now)
			}
			playFirmware(t, e)
			e.answers()
			if got := answeredOn(t, e.dialPackets(t), "p"); got != "re:p" {
				t.Errorf("the datagram's answer is %q", got)
			}
		})
	t.Run("an answer told while AC is lost raises nothing", func(t *testing.T) {
		e, _ := forwarding(t)
		operated(t, e.n, "ac-loss", feedA)
		e.answers()
		nodetest.WantRefused(t, e.n.RedfishAddr().String(), "an answer came while AC is lost")
	})
	t.Run("a stop resets a connection a hang holds, ends every flow and timer, and leaves the fault holding none",
		func(t *testing.T) {
			e, _ := forwarding(t)
			e.answers()
			u := e.dialPackets(t)
			answeredOn(t, u, "p")
			at := unitsAt(t, "relay-held", "relay-released")
			addFault(t, e.n, `{"kind":"hang"}`)
			addFault(t, e.n, `{"kind":"ipmi-latency","delay":"7s"}`)
			c := e.dial(t)
			nodetest.Within(t, at["relay-held"])
			_, err := u.Write([]byte("a"))
			testkit.Must(t, err)
			e.clk.AwaitArms(t, 7*time.Second, 1)
			b := e.n.bmc.(*emulatedBMC)
			if b.Flows().Len() != 1 || e.heldBack() != 1 {
				t.Fatalf("%d flows and %d datagrams held before the stop, want one of each", b.Flows().Len(), e.heldBack())
			}
			e.stop()
			_ = c.SetReadDeadline(time.Now().Add(failsafe))
			_, err = c.Read(make([]byte, 1))
			nodetest.WantReset(t, err, "the held connection at the stop")
			nodetest.Within(t, at["relay-released"])
			if l := e.n.faults.List(); l[0].Holding != 0 {
				t.Errorf("the faults are %+v, want none held after the stop", l)
			}
			if b.Carried().Len() != 0 || b.Flows().Len() != 0 || e.heldBack() != 0 {
				t.Errorf("%d connections, %d flows and %d held datagrams outlived the stop", b.Carried().Len(), b.Flows().Len(),
					e.heldBack())
			}
			if b.Flows().Forward(netip.MustParseAddrPort("192.0.2.1:623"), []byte("c"), nil) {
				t.Error("a datagram was carried after the stop")
			}
		})
	t.Run("the firmware's loss refuses the sockets and ends what was open", func(t *testing.T) {
		e, _ := forwarding(t)
		e.answers()
		open := e.dial(t)
		echoed(t, open, "a")
		e.n.bmc.(*emulatedBMC).Word(emulated.Word{Kind: emulated.Lost, Run: e.startedRun()})
		nodetest.WantRefused(t, e.n.RedfishAddr().String(), "the firmware was lost")
		_, err := open.Read(make([]byte, 1))
		nodetest.WantReset(t, err, "the connection open at the loss")
	})
	t.Run("the operator's reset of the controller ends what was open, and the node answers on", func(t *testing.T) {
		e, f := socketed(t)
		playFirmware(t, e)
		e.answers()
		open := e.dial(t)
		echoed(t, open, "a")
		adminWant(t, e.n, 204, "POST", "/admin/v1/controller/reset", bmcBody)
		f.Await("system_reset")
		_ = open.SetReadDeadline(time.Now().Add(failsafe))
		_, err := open.Read(make([]byte, 1))
		nodetest.WantReset(t, err, "the connection open at the reset")
		if got := echoed(t, e.dial(t), "b"); got != "b" {
			t.Errorf("echo after the reset %q", got)
		}
	})
	for name, resets := range map[string]func(*testing.T, *emuNode, *qemutest.Proc){
		"the operator's reset": func(t *testing.T, e *emuNode, _ *qemutest.Proc) {
			adminWant(t, e.n, 204, "POST", resetAt, bmcBody)
		},
		"the firmware's own reset": func(_ *testing.T, _ *emuNode, f *qemutest.Proc) { f.FirmwareReset() },
	} {
		t.Run(name+", which starts another process for a new address, ends what was open until that one answers",
			func(t *testing.T) {
				cfg, p := emuRig(t, true, emuManager()...)
				at := unitsAt(t, "sockets-made")
				e, f := emuUp(t, cfg, p)
				nodetest.Within(t, at["sockets-made"])
				playFirmware(t, e)
				e.answers()
				c := e.dial(t)
				if got := echoed(t, c, "hello"); got != "hello" {
					t.Fatalf("the firmware answered %q", got)
				}
				adminWant(t, e.n, 200, "PATCH", identityAt, ofResource(emuNIC, "mac", nextAt))
				resets(t, e, f)
				e.run(t)
				_ = c.SetReadDeadline(time.Now().Add(failsafe))
				_, err := c.Read(make([]byte, 1))
				nodetest.WantReset(t, err, "a connection to the process that was ended")
				nodetest.WantRefused(t, e.n.RedfishAddr().String(), "the new process has not answered")
				e.answers()
				if got := echoed(t, e.dial(t), "again"); got != "again" {
					t.Errorf("the new process answered %q", got)
				}
			})
	}
	t.Run("a connection past the cap is reset, and a place freed is taken again", func(t *testing.T) {
		e, _ := forwarding(t)
		e.answers()
		table := e.n.bmc.(*emulatedBMC).Carried()
		var frees []func()
		t.Cleanup(func() {
			for _, free := range frees {
				free()
			}
		})
		for range board.MaxRelayed {
			a, b := net.Pipe()
			t.Cleanup(func() { a.Close(); b.Close() })
			done, ok := table.Add(a)
			if !ok {
				t.Fatal("the table was full before its cap")
			}
			frees = append(frees, done)
		}
		e.wantReset(t, "the connection past the cap")
		frees[0]()
		if got := echoed(t, e.dial(t), "z"); got != "z" {
			t.Errorf("echo into the freed place %q", got)
		}
	})
}

// unitsAt has a channel for each unit that gets a value each time a node, or a relay of its board, enters that unit.
func unitsAt(t *testing.T, units ...string) map[string]chan struct{} {
	t.Helper()
	got := map[string]chan struct{}{}
	for _, u := range units {
		got[u] = make(chan struct{}, 16)
	}
	enters := func(unit string) {
		if ch, ok := got[unit]; ok {
			ch <- struct{}{}
		}
	}
	faulting(t, func(_ int, unit string) { enters(unit) })
	board.OnRelay(enters)
	t.Cleanup(func() { board.OnRelay(nil) })
	return got
}

func TestEmulatedConnectionFaults(t *testing.T) {
	t.Run("a reset fault resets a connection before the firmware is asked, and counts it", func(t *testing.T) {
		e, fw := forwarding(t)
		e.answers()
		if code, got := addFault(t, e.n, `{"kind":"reset","count":1}`); code != 200 {
			t.Fatalf("adding the fault = %d %q", code, got)
		}
		e.wantReset(t, "the connection a reset fault met")
		if got := echoed(t, e.dial(t), "b"); got != "b" {
			t.Errorf("the next connection's echo is %q", got)
		}
		if len(fw.conns) != 1 {
			t.Errorf("the firmware took %d connections, want the one the fault let by", len(fw.conns))
		}
		if l := listedFaults(t, e.n); len(l) != 1 || l[0].Applied != 1 {
			t.Errorf("the faults are %+v", l)
		}
	})
	t.Run("a hang fault holds the connection, counts it while it is held, and asks the firmware nothing", func(t *testing.T) {
		e, fw := forwarding(t)
		e.answers()
		at := unitsAt(t, "relay-held", "relay-released")
		if code, got := addFault(t, e.n, `{"kind":"hang","count":1}`); code != 200 {
			t.Fatalf("adding the fault = %d %q", code, got)
		}
		c := e.dial(t)
		_, _ = c.Write([]byte("a request"))
		nodetest.Within(t, at["relay-held"])
		if l := listedFaults(t, e.n); len(l) != 1 || l[0].Applied != 1 || l[0].Holding != 1 {
			t.Errorf("the faults are %+v, want one applied once and holding one", l)
		}
		if len(fw.conns) != 0 {
			t.Error("the firmware took a connection that a hang holds")
		}
		c.Close()
		nodetest.Within(t, at["relay-released"])
		if l := listedFaults(t, e.n); l[0].Holding != 0 {
			t.Errorf("the faults are %+v, want none held once the client went", l)
		}
	})
	t.Run("a hang fault's connection is reset where the firmware is lost", func(t *testing.T) {
		e, _ := forwarding(t)
		e.answers()
		at := unitsAt(t, "relay-held")
		addFault(t, e.n, `{"kind":"hang"}`)
		c := e.dial(t)
		nodetest.Within(t, at["relay-held"])
		e.n.bmc.(*emulatedBMC).Word(emulated.Word{Kind: emulated.Lost, Run: e.startedRun()})
		_ = c.SetReadDeadline(time.Now().Add(failsafe))
		_, err := c.Read(make([]byte, 1))
		nodetest.WantReset(t, err, "the held connection")
	})
	t.Run("a latency fault holds a connection for its delay on the node clock, and then carries it", func(t *testing.T) {
		e, fw := forwarding(t)
		e.answers()
		addFault(t, e.n, `{"kind":"latency","delay":"7s","count":1}`)
		c := e.dial(t)
		_, err := c.Write([]byte("a"))
		testkit.Must(t, err)
		e.clk.AwaitArms(t, 7*time.Second, 1)
		if len(fw.conns) != 0 {
			t.Fatal("the firmware took the connection before its delay was over")
		}
		e.clk.Advance(7 * time.Second)
		b := make([]byte, 1)
		_ = c.SetReadDeadline(time.Now().Add(failsafe))
		if _, err := io.ReadFull(c, b); err != nil || b[0] != 'a' {
			t.Errorf("the echo after the delay is %q, %v", b, err)
		}
	})
	t.Run("a fault does not meet a connection the sockets refuse", func(t *testing.T) {
		e, _ := forwarding(t)
		addFault(t, e.n, `{"kind":"reset"}`)
		nodetest.WantRefused(t, e.n.RedfishAddr().String(), "the firmware has not answered")
		if l := listedFaults(t, e.n); l[0].Applied != 0 {
			t.Errorf("the faults are %+v, want none applied", l)
		}
	})
	t.Run("an IPMI latency holds a datagram for its delay, and then carries it", func(t *testing.T) {
		e, fw := forwarding(t)
		e.answers()
		at := unitsAt(t, "relay-sent")
		if code, got := addFault(t, e.n, `{"kind":"ipmi-latency","delay":"7s","count":1}`); code != 200 {
			t.Fatalf("adding the fault = %d %q", code, got)
		}
		u := e.dialPackets(t)
		_, err := u.Write([]byte("a"))
		testkit.Must(t, err)
		e.clk.AwaitArms(t, 7*time.Second, 1)
		if len(fw.packets) != 0 {
			t.Fatal("the firmware took the datagram before its delay was over")
		}
		e.clk.Advance(7 * time.Second)
		nodetest.Within(t, at["relay-sent"])
		b := make([]byte, 16)
		_ = u.SetReadDeadline(time.Now().Add(failsafe))
		if n, err := u.Read(b); err != nil || string(b[:n]) != "re:a" {
			t.Errorf("the answer after the delay is %q, %v", b[:n], err)
		}
	})
	t.Run("an IPMI latency with no room left to hold its datagram uses none of its count", func(t *testing.T) {
		e, _ := forwarding(t)
		e.answers()
		addFault(t, e.n, `{"kind":"ipmi-latency","delay":"7s"}`)
		b := e.n.bmc.(*emulatedBMC)
		for range board.MaxDelayed {
			b.HoldBack(time.Hour)
		}
		in := board.Packet{From: netip.MustParseAddrPort("192.0.2.1:623"), Body: []byte("a")}
		b.Packet(in)
		if l := listedFaults(t, e.n); l[0].Applied != 0 {
			t.Errorf("the faults are %+v, want none applied to a datagram there was no room for", l)
		}
		b.DropHeld()
		b.Packet(in)
		if l := listedFaults(t, e.n); l[0].Applied != 1 || e.heldBack() != 1 {
			t.Errorf("the faults are %+v and %d datagrams are held, want the one held once there was room", l, e.heldBack())
		}
	})
	t.Run("a datagram held back at an AC cycle is dropped, and its fault keeps its count", func(t *testing.T) {
		e, fw := forwarding(t)
		e.answers()
		addFault(t, e.n, `{"kind":"ipmi-latency","delay":"7s","count":1}`)
		u := e.dialPackets(t)
		_, err := u.Write([]byte("a"))
		testkit.Must(t, err)
		e.clk.AwaitArms(t, 7*time.Second, 1)
		operated(t, e.n, "ac-cycle", hostBody)
		if e.heldBack() != 0 {
			t.Fatal("the datagram held back outlived the cycle")
		}
		if l := listedFaults(t, e.n); l[0].Applied != 1 {
			t.Errorf("the faults are %+v, want the count the dropped datagram used kept", l)
		}
		e.run(t)
		e.answers()
		e.clk.Advance(7 * time.Second)
		if got := answeredOn(t, u, "b"); got != "re:b" {
			t.Errorf("the first answer after the cycle is %q", got)
		}
		if got := <-fw.packets; string(got) != "b" {
			t.Errorf("the firmware took %q first after the cycle", got)
		}
	})
	t.Run("an IPMI drop has the firmware carry out a datagram and loses its answer", func(t *testing.T) {
		e, fw := forwarding(t)
		e.answers()
		addFault(t, e.n, `{"kind":"ipmi-drop","count":1}`)
		u := e.dialPackets(t)
		_, err := u.Write([]byte("first"))
		testkit.Must(t, err)
		if got := <-fw.packets; string(got) != "first" {
			t.Fatalf("the firmware took %q", got)
		}
		if got := answeredOn(t, u, "second"); got != "re:second" {
			t.Errorf("the first answer the client has is %q, want the answer of the second datagram", got)
		}
		if l := listedFaults(t, e.n); l[0].Applied != 1 {
			t.Errorf("the faults are %+v", l)
		}
	})
}

func TestEmulatedRefusals(t *testing.T) {
	t.Run("T-EMUC-015", func(t *testing.T) {
		e, _ := forwarding(t)
		const request, simulated = "bmc-emulated-request", "bmc-emulated-simulated"
		for what, body := range map[string]string{
			"a status":                      `{"kind":"status","status":503}`,
			"a broken TLS record":           `{"kind":"tls"}`,
			"a truncated answer":            `{"kind":"truncate","bytes":10}`,
			"an ended session":              `{"kind":"expire"}`,
			"a stale entity tag":            `{"kind":"stale-etag"}`,
			"a reset of a path":             `{"kind":"reset","path":"/redfish/v1/Systems"}`,
			"a latency of a method":         `{"kind":"latency","delay":"1s","method":"GET"}`,
			"a hang after the answer":       `{"kind":"hang","bytes":0}`,
			"an IPMI code":                  `{"kind":"ipmi-code","code":193}`,
			"an IPMI truncation":            `{"kind":"ipmi-truncate","bytes":1}`,
			"an IPMI session's end":         `{"kind":"ipmi-expire"}`,
			"an IPMI latency of a function": `{"kind":"ipmi-latency","delay":"1s","netFn":6}`,
			"an IPMI drop of a command":     `{"kind":"ipmi-drop","netFn":6,"command":1}`,
		} {
			t.Run(what+" is refused as a fault that needs the request", func(t *testing.T) {
				if code, got := addFault(t, e.n, body); code != 409 || got != nodetest.Refused(request) {
					t.Errorf("%s = %d %q", body, code, got)
				}
			})
		}
		t.Run("no fault was added by those refused", func(t *testing.T) {
			if l := listedFaults(t, e.n); len(l) != 0 {
				t.Errorf("the faults are %+v", l)
			}
		})
		for what, body := range map[string]string{
			"a reset":         `{"kind":"reset"}`,
			"a latency":       `{"kind":"latency","delay":"1s"}`,
			"a hang":          `{"kind":"hang"}`,
			"an IPMI latency": `{"kind":"ipmi-latency","delay":"1s"}`,
			"an IPMI drop":    `{"kind":"ipmi-drop"}`,
		} {
			t.Run(what+" of every connection is taken", func(t *testing.T) {
				if code, got := addFault(t, e.n, body); code != 200 {
					t.Errorf("%s = %d %q", body, code, got)
				}
			})
		}
		const api = "/admin/v1/"
		zeros := string(bytes.Repeat([]byte("0"), 64))
		bmc := `"controller":"bmc"`
		stuck := `{` + bmc + `,"surface":"redfish","state":"stuck"}`
		pin := bmc + `,"path":"/redfish/v1","pointer":"/Name"`
		type call struct{ method, path, body, because string }
		for what, c := range map[string]call{
			"a pin":                        {"POST", "pins/set", `{` + pin + `,"value":"\"x\""}`, request},
			"a pin cleared":                {"POST", "pins/clear", `{` + pin + `}`, request},
			"a deviation":                  {"POST", "desync/arm", `{` + bmc + `,"effect":"power-on"}`, request},
			"a deviation cleared":          {"POST", "desync/clear", `{"id":1}`, request},
			"a session timeout":            {"PUT", "controller/session-timeout", `{"seconds":45}`, simulated},
			"a lockdown":                   {"POST", "controller/lockdown", bmcBody, simulated},
			"an unlock":                    {"POST", "controller/unlock", bmcBody, simulated},
			"a stop of its reports":        {"POST", "controller/reports", `{` + bmc + `,"refresh":"stopped"}`, simulated},
			"a log entry":                  {"POST", "controller/log", `{` + bmc + `,"log":"SEL","entry":"x"}`, simulated},
			"a failed apply":               {"POST", "controller/apply-fails", `{` + bmc + `,"message":"x"}`, simulated},
			"a call on another controller": {"POST", "controller/reset", `{"controller":"hmc"}`, simulated},
			"a surface":                    {"POST", "surface/set", stuck, simulated},
			"an expected update":           {"POST", "update/expect", `{"sha256":"` + zeros + `","refuse":"x"}`, simulated},
			"an update refusal":            {"POST", "update/refuse", `{"form":"x"}`, simulated},
			"an update stall":              {"POST", "update/stall", `{"phase":"verify"}`, simulated},
			"an attestation symptom":       {"POST", "attestation/arm", `{"part":"bmc","symptom":"x"}`, simulated},
			"a snapshot":                   {"GET", "snapshot", "", simulated},
			"the request log":              {"GET", "requests", "", simulated},
			"the log of Redfish requests":  {"GET", "redfish-requests", "", simulated},
			"the log of IPMI requests":     {"GET", "ipmi-requests", "", simulated},
			"a restore":                    {"POST", "restore", `{}`, simulated},
		} {
			t.Run(what+" is refused as a call on the simulated controller", func(t *testing.T) {
				if code, got := nodetest.AdminSend(t, e.n, c.method, api+c.path, c.body); code != 409 ||
					got != nodetest.Refused(c.because) {
					t.Errorf("%s %s %s = %d %q", c.method, c.path, c.body, code, got)
				}
			})
		}
	})
}
