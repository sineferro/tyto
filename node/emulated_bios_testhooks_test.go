// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"context"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/testing/machines"
)

// bmcFirmware plays the controller's answers to what the BIOS asks, and keeps what it was asked.
type bmcFirmware struct {
	mu    sync.Mutex
	reqs  []emulated.Request
	flags []byte                                               // the data of a Get of the boot flags, after its two bytes
	acked bool                                                 // whether it serves the acknowledge parameter
	fail  func(emulated.Request) (emulated.Reply, error, bool) // an answer in place of the script's
	asked chan struct{}                                        // gets a value as the boot flags are asked
	sets  chan struct{}                                        // gets a value as a Set of boot options is taken
}

// ask takes a request as the controller does: one whose ctx has ended by the time the script has played it never reaches the
// firmware.
func (f *bmcFirmware) ask(ctx context.Context, r emulated.Request) (emulated.Reply, error) {
	f.mu.Lock()
	fail := f.fail
	f.mu.Unlock()
	if r.Cmd == cmdGetBootOptions && r.Data[0] == 5 {
		select {
		case f.asked <- struct{}{}:
		default:
		}
	}
	if r.Cmd == cmdSetBootOptions {
		defer func() { f.sets <- struct{}{} }()
	}
	var reply emulated.Reply
	var err error
	scripted := false
	if fail != nil {
		reply, err, scripted = fail(r)
	}
	if scripted && err != nil {
		<-ctx.Done()
		return emulated.Reply{Code: emulated.CodeTimeout}, err
	}
	if ctx.Err() != nil {
		return emulated.Reply{Code: emulated.CodeTimeout}, emulated.ErrStalled
	}
	f.mu.Lock()
	f.reqs = append(f.reqs, r)
	f.mu.Unlock()
	if scripted {
		return reply, nil
	}
	switch {
	case r.Cmd == cmdGetBootOptions && r.Data[0] == 5:
		return emulated.Reply{Data: append([]byte{1, 5}, f.flags...)}, nil
	case r.Cmd == cmdGetBootOptions && r.Data[0] == 4 && f.acked:
		return emulated.Reply{Data: []byte{1, 4, 0, 0}}, nil
	case r.Cmd == cmdGetBootOptions:
		return emulated.Reply{Code: 0x80}, nil
	}
	return emulated.Reply{}, nil
}

// sent is the requests of cmd that the bmcFirmware took, by their data.
func (f *bmcFirmware) sent(cmd uint8) [][]byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out [][]byte
	for _, r := range f.reqs {
		if r.Cmd == cmd {
			out = append(out, r.Data)
		}
	}
	return out
}

func biosRig(t *testing.T, fw *bmcFirmware, changes ...machines.Change) (*emuNode, *emulatedBMC) {
	t.Helper()
	e, _ := linesRigWith(t, "host", "host", "    kcs: 1\n", changes...)
	b := e.n.bmc.(*emulatedBMC)
	fw.asked, fw.sets = make(chan struct{}, 4), make(chan struct{}, 16)
	b.ask = fw.ask
	return e, b
}

// powerHost has the host's power come on, and the machine hold its start for the BIOS.
func powerHost(e *emuNode) {
	e.n.Machine().Do(machine.Command{From: byOperator(), Act: machine.Power{Computer: "host", Op: machine.On}})
	e.clk.Advance(step)
}

func requestAt(e *emuNode) (target, enabled, progress string) {
	v := e.n.Machine().View()
	get := func(item string) string { x, _ := v.Value(machine.Region("host", item)); return x.Text }
	return get(machine.BootTarget), get(machine.BootEnabled), get(machine.BootProgress)
}

func TestBIOSAsk(t *testing.T) {
	once := []byte{0x80, 1 << 2, 0, 0, 0}   // valid, for one boot, PXE
	always := []byte{0xc0, 2 << 2, 0, 0, 0} // valid, persistent, hard disk
	t.Run("a request for one boot is taken, and cleared in the firmware to no device in its mode", func(t *testing.T) {
		for _, served := range []bool{false, true} {
			fw := &bmcFirmware{flags: []byte{0xa0, 1 << 2, 0, 0, 0}, acked: served}
			e, _ := biosRig(t, fw)
			powerHost(e)
			<-fw.asked
			until(t, e, "a host that starts", func(v machine.Instant) bool {
				_, _, p := requestAt(e)
				return p != machine.BootNone
			})
			if target, enabled, _ := requestAt(e); target != "Pxe" || enabled != machine.Once {
				t.Errorf("the request is %s, %s", target, enabled)
			}
			wantSet := [][]byte{{5, 0x20, 0, 0, 0, 0}}
			if served { // the BIOS's bit alone, cleared: handled by the BIOS
				wantSet = append(wantSet, []byte{4, 0x01, 0x00})
			}
			for range wantSet {
				select {
				case <-fw.sets:
				case <-time.After(failsafe):
					t.Fatal("the clear never came")
				}
			}
			if got := fw.sent(cmdSetBootOptions); !slices.EqualFunc(got, wantSet, slices.Equal) {
				t.Errorf("the firmware was set %v, not %v, with the acknowledge served: %v", got, wantSet, served)
			}
			if log := e.n.cfg.Log.(*guardedBuffer).String(); strings.Contains(log, "did not clear") {
				t.Errorf("a clear the firmware took is logged: %q", log)
			}
		}
	})
	t.Run("an answer late in the hold is still cleared, past the hold's end", func(t *testing.T) {
		late, setting, gate := make(chan struct{}), make(chan struct{}, 1), make(chan struct{})
		fw := &bmcFirmware{flags: once, fail: func(r emulated.Request) (emulated.Reply, error, bool) {
			switch {
			case r.Cmd == cmdGetBootOptions && r.Data[0] == 5:
				<-late
			case r.Cmd == cmdSetBootOptions:
				setting <- struct{}{}
				<-gate
			}
			return emulated.Reply{}, nil, false
		}}
		e, _ := biosRig(t, fw)
		powerHost(e)
		<-fw.asked
		e.clk.Advance(machine.BIOSWait - 2*step)
		close(late)
		until(t, e, "a host that starts", func(machine.Instant) bool {
			_, _, p := requestAt(e)
			return p != machine.BootNone
		})
		if target, _, _ := requestAt(e); target != "Pxe" {
			t.Fatalf("the request is %q", target)
		}
		<-setting
		e.clk.Advance(2 * step) // the hold's own bound passes while the clear is under way
		close(gate)
		<-fw.sets
		if got := fw.sent(cmdSetBootOptions); !slices.EqualFunc(got, [][]byte{{5, 0, 0, 0, 0, 0}}, slices.Equal) {
			t.Errorf("the firmware was set %v", got)
		}
	})
	t.Run("the node's end ends an ask under way and waits for it, unlogged", func(t *testing.T) {
		fw := &bmcFirmware{flags: once, fail: func(r emulated.Request) (emulated.Reply, error, bool) {
			return emulated.Reply{}, emulated.ErrStalled, r.Cmd == cmdGetBootOptions && r.Data[0] == 5
		}}
		e, b := biosRig(t, fw)
		var asking atomic.Int32
		firmware := b.ask
		b.ask = func(ctx context.Context, r emulated.Request) (emulated.Reply, error) {
			asking.Add(1)
			defer asking.Add(-1)
			return firmware(ctx, r)
		}
		powerHost(e)
		<-fw.asked
		e.stop()
		if asking.Load() != 0 {
			t.Error("an ask of the BIOS outlived the node")
		}
		if log := e.n.cfg.Log.(*guardedBuffer).String(); strings.Contains(log, "did not tell") {
			t.Errorf("the ask the node ended is logged as the firmware's failure: %q", log)
		}
	})
	t.Run("a clear the firmware refuses is logged once", func(t *testing.T) {
		fw := &bmcFirmware{flags: once, fail: func(r emulated.Request) (emulated.Reply, error, bool) {
			return emulated.Reply{Code: 0xd5}, nil, r.Cmd == cmdSetBootOptions
		}}
		e, _ := biosRig(t, fw)
		powerHost(e)
		<-fw.asked
		<-fw.sets
		log := e.n.cfg.Log.(*guardedBuffer)
		awaitLog(t, log, "did not clear")
		if n := strings.Count(log.String(), "did not clear"); n != 1 {
			t.Errorf("the failed clear is logged %d times", n)
		}
	})
	t.Run("a clear the firmware never answers ends at its own bound of 15 seconds", func(t *testing.T) {
		const bound = 15 * time.Second
		fw := &bmcFirmware{flags: once, fail: func(r emulated.Request) (emulated.Reply, error, bool) {
			return emulated.Reply{}, emulated.ErrStalled, r.Cmd == cmdSetBootOptions
		}}
		e, _ := biosRig(t, fw)
		powerHost(e)
		<-fw.asked
		e.clk.AwaitArms(t, bound, 1)
		e.clk.Advance(bound)
		select {
		case <-fw.sets:
		case <-time.After(failsafe):
			t.Fatal("the clear went on past its bound")
		}
		awaitLog(t, e.n.cfg.Log.(*guardedBuffer), "did not clear")
	})
	for name, answer := range map[string]emulated.Reply{
		"an answer too short":              {Data: []byte{1, 5, 0x80}},
		"a refusal that carries the flags": {Code: 0xc1, Data: append([]byte{1, 5}, once...)},
	} {
		t.Run(name+" starts the host with no request", func(t *testing.T) {
			fw := &bmcFirmware{flags: once, fail: func(r emulated.Request) (emulated.Reply, error, bool) {
				return answer, nil, r.Cmd == cmdGetBootOptions && r.Data[0] == 5
			}}
			e, _ := biosRig(t, fw)
			powerHost(e)
			<-fw.asked
			e.clk.Advance(machine.BIOSWait)
			until(t, e, "a host that starts", func(machine.Instant) bool {
				_, _, p := requestAt(e)
				return p != machine.BootNone
			})
			if target, _, _ := requestAt(e); target != "" {
				t.Errorf("the request is %q", target)
			}
			awaitLog(t, e.n.cfg.Log.(*guardedBuffer), "did not tell the host's BIOS")
		})
	}
	t.Run("a request for every boot is kept and no clear is sent", func(t *testing.T) {
		fw := &bmcFirmware{flags: always}
		e, _ := biosRig(t, fw)
		powerHost(e)
		<-fw.asked
		until(t, e, "a host that starts", func(machine.Instant) bool {
			_, _, p := requestAt(e)
			return p != machine.BootNone
		})
		if target, enabled, _ := requestAt(e); target != "Hdd" || enabled != machine.Continuous {
			t.Errorf("the request is %s, %s", target, enabled)
		}
		if got := fw.sent(cmdSetBootOptions); len(got) != 0 {
			t.Errorf("the firmware was set %v", got)
		}
	})
	t.Run("flags that are not valid leave no request, whatever an earlier start left", func(t *testing.T) {
		fw := &bmcFirmware{flags: []byte{0, 0, 0, 0, 0}}
		e, _ := biosRig(t, fw)
		e.n.Machine().Do(machine.Command{From: byOperator(), Act: machine.Boot{Computer: "host", Target: "Hdd", Mode: "UEFI",
			Continuous: true}})
		powerHost(e)
		<-fw.asked
		until(t, e, "a host that starts", func(machine.Instant) bool {
			_, _, p := requestAt(e)
			return p != machine.BootNone
		})
		if target, enabled, _ := requestAt(e); target != "" || enabled != "" {
			t.Errorf("the request of the start before stands: %s, %s", target, enabled)
		}
	})
	t.Run("an answer that comes after the bound is refused, logged once, and nothing is sent", func(t *testing.T) {
		late := make(chan struct{})
		fw := &bmcFirmware{flags: once, fail: func(r emulated.Request) (emulated.Reply, error, bool) {
			if r.Cmd == cmdGetBootOptions && r.Data[0] == 5 {
				<-late
				return emulated.Reply{Data: append([]byte{1, 5}, once...)}, nil, true
			}
			return emulated.Reply{}, nil, false
		}}
		e, _ := biosRig(t, fw)
		powerHost(e)
		<-fw.asked
		e.clk.Advance(machine.BIOSWait)
		until(t, e, "a host that starts", func(machine.Instant) bool {
			_, _, p := requestAt(e)
			return p != machine.BootNone
		})
		close(late)
		awaitLog(t, e.n.cfg.Log.(*guardedBuffer), "did not tell the host's BIOS")
		if target, _, _ := requestAt(e); target != "" {
			t.Errorf("a late answer set the request %q", target)
		}
		if got := fw.sent(cmdSetBootOptions); len(got) != 0 {
			t.Errorf("the firmware was set %v for a request the machine refused", got)
		}
	})
	for name, silent := range map[string]func(emulated.Request) (emulated.Reply, error, bool){
		"a refusal": func(emulated.Request) (emulated.Reply, error, bool) {
			return emulated.Reply{Code: 0xd3}, nil, true
		},
		"no answer in time": func(emulated.Request) (emulated.Reply, error, bool) {
			return emulated.Reply{}, emulated.ErrStalled, true
		},
	} {
		t.Run(name+" ends the hold at its bound, with no request, logged once, and nothing is sent", func(t *testing.T) {
			fw := &bmcFirmware{flags: always, fail: silent}
			e, _ := biosRig(t, fw)
			e.n.Machine().Do(machine.Command{From: byOperator(), Act: machine.Boot{Computer: "host", Target: "Hdd", Mode: "UEFI",
				Continuous: true}})
			powerHost(e)
			<-fw.asked
			if _, _, p := requestAt(e); p != machine.BootNone {
				t.Fatalf("the host started before the answer or the bound: %s", p)
			}
			e.clk.Advance(machine.BIOSWait)
			until(t, e, "a host that starts", func(machine.Instant) bool {
				_, _, p := requestAt(e)
				return p != machine.BootNone
			})
			if target, enabled, _ := requestAt(e); target != "" || enabled != "" {
				t.Errorf("a request of an earlier start stands after the bound: %s, %s", target, enabled)
			}
			if got := fw.sent(cmdSetBootOptions); len(got) != 0 {
				t.Errorf("the firmware was set %v", got)
			}
			awaitLog(t, e.n.cfg.Log.(*guardedBuffer), "did not tell the host's BIOS")
			if n := strings.Count(e.n.cfg.Log.(*guardedBuffer).String(), "did not tell the host's BIOS"); n != 1 {
				t.Errorf("the failure is logged %d times", n)
			}
		})
	}
}

func TestGuestAsk(t *testing.T) {
	e, b := biosRig(t, &bmcFirmware{})
	b.ask = func(_ context.Context, r emulated.Request) (emulated.Reply, error) {
		if r.NetFn != 6 || r.LUN != 2 || r.Cmd != 1 || len(r.Data) != 1 || r.Data[0] != 9 {
			return emulated.Reply{Code: 0xc1}, nil
		}
		return emulated.Reply{Data: []byte{7, 8}}, nil
	}
	if code, data := e.n.guestAsk(context.Background(), 6, 2, 1, []byte{9}); code != 0 || !slices.Equal(data, []byte{7, 8}) {
		t.Errorf("the answer: %d, %v", code, data)
	}
	b.ask = func(context.Context, emulated.Request) (emulated.Reply, error) {
		return emulated.Reply{Code: emulated.CodeTimeout, Data: []byte{1}}, emulated.ErrStalled
	}
	if code, data := e.n.guestAsk(context.Background(), 6, 0, 1, nil); code != emulated.CodeTimeout || len(data) != 0 {
		t.Errorf("a request that failed is answered %d, %v", code, data)
	}
}

// toB2 is a second bundle of the host platform, at the controller's same level, for a move.
var toB2 = machines.Write("platforms/host/bundles/b2.yaml", "apiVersion: tyto/v1\nkind: Bundle\ncontrollers: {bmc: L1}\n")

// selfMove moves the node to bundle as its own levelling does, not through the operator's act.
func selfMove(t *testing.T, n *Node, bundle string) {
	t.Helper()
	if !n.lockToSettle() {
		t.Fatal("the node drains")
	}
	defer n.unlockLevel()
	to, err := n.cfg.Level(bundle)
	if err == nil {
		err = n.moveTo(to, false)
	}
	if err != nil {
		t.Fatalf("the move to %s: %v", bundle, err)
	}
}

func TestBIOSAcrossLevelMove(t *testing.T) {
	late := make(chan struct{})
	fw := &bmcFirmware{flags: []byte{0x80, 1 << 2, 0, 0, 0}, fail: func(r emulated.Request) (emulated.Reply, error, bool) {
		if r.Cmd == cmdGetBootOptions && r.Data[0] == 5 {
			<-late
		}
		return emulated.Reply{}, nil, false
	}}
	e, _ := biosRig(t, fw, toB2)
	powerHost(e)
	<-fw.asked
	selfMove(t, e.n, "b2")
	if _, _, p := requestAt(e); p != machine.BootNone {
		t.Fatalf("the host started at the move: %s", p)
	}
	close(late)
	until(t, e, "a host that starts with the answer", func(machine.Instant) bool {
		target, _, p := requestAt(e)
		return p != machine.BootNone && target == "Pxe"
	})
	e.n.Machine().Do(machine.Command{From: byOperator(), Act: machine.Power{Computer: "host", Op: machine.Off}})
	e.clk.Advance(step)
	until(t, e, "a host that is off", powerIs(machine.PowerOff))
	powerHost(e)
	select {
	case <-fw.asked:
	case <-time.After(failsafe):
		t.Fatal("the BIOS was not asked at a start after the move")
	}
}

func TestBIOSAcrossRestore(t *testing.T) {
	late := make(chan struct{})
	var gets atomic.Int32
	fw := &bmcFirmware{flags: []byte{0x80, 1 << 2, 0, 0, 0}, fail: func(r emulated.Request) (emulated.Reply, error, bool) {
		if r.Cmd == cmdGetBootOptions && r.Data[0] == 5 && gets.Add(1) == 1 {
			<-late
		}
		return emulated.Reply{}, nil, false
	}}
	e, _ := biosRig(t, fw)
	powerHost(e)
	<-fw.asked
	snap, err := e.n.snapshot()
	if err == nil {
		err = e.n.restore(snap)
	}
	if err != nil {
		t.Fatalf("the restore: %v", err)
	}
	until(t, e, "a host that starts with the answer to the restored hold", func(machine.Instant) bool {
		target, _, p := requestAt(e)
		return p != machine.BootNone && target == "Pxe"
	})
	close(late)
	awaitLog(t, e.n.cfg.Log.(*guardedBuffer), "did not tell the host's BIOS")
}
