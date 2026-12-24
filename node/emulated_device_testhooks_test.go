// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/sineferro/tyto/emulated/emutest"
	"github.com/sineferro/tyto/emulated/endpoint"
	"github.com/sineferro/tyto/emulated/i2c"
	"github.com/sineferro/tyto/emulated/mctp"
	"github.com/sineferro/tyto/emulated/pldm"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/testing/machines"
	"github.com/sineferro/tyto/testing/testkit"
)

func TestEmulatedDevicePart(t *testing.T) {
	t.Run("a running node's device part", func(t *testing.T) {
		t.Run("the running node gives the device its part, which is silent once gone", func(t *testing.T) {
			e, _, d, _ := deviceNode(t)
			settles(t, "a device that answers its address", func() bool { return d.Start(false) })
			e.n.Machine().Do(machine.Command{From: byOperator(), Act: machine.Fault{Target: "card1", Name: machine.FaultAbsent}})
			settles(t, "a device that is gone with its part", func() bool { return !d.Start(false) })
		})
		t.Run("a flash that meets a level move lands on the machine the node runs after it", func(t *testing.T) {
			r, d := deviceRig(t, "{realisedBy: none}")
			took, done := make(chan bool, 1), make(chan struct{})
			OnCrashPoint(func(_ int, unit string) {
				if unit != "saved" { // the state is taken and the new machine not yet the node's
					return
				}
				go func() {
					defer close(done)
					took <- d.Flash("3.2", stillWanted) // b2 states 3.1, so what is left of this flash shows
				}()
				nodetest.Parked(t, done, "node.devicePart.Flash")
			})
			defer OnCrashPoint(nil)
			testkit.Must(t, r.n.level("b2"))
			<-done
			if took, got := <-took, d.State(); !took || got.Active != "3.2" {
				t.Errorf("the flash taken %t leaves %+v", took, got)
			}
		})
		t.Run("a restore gives up the update under way", func(t *testing.T) {
			e, _, d, got := deviceNode(t)
			if eid := controlled(t, d, got, mctp.CmdSetEID, 0, 9); eid[1] != 9 {
				t.Fatalf("the endpoint ID was not set: %x", eid)
			}
			// 4096 bytes at a time, one component, one request outstanding, the set's version "v".
			begin := []byte{0, 0x10, 0, 0, 1, 0, 1, 0, 0, pldm.StringASCII, 1, 'v'}
			if r := asked(t, d, got, pldm.CmdRequestUpdate, begin); r[0] != pldm.Success {
				t.Fatalf("RequestUpdate = %x", r)
			}
			snap, err := e.n.snapshot()
			testkit.Must(t, err)
			testkit.Must(t, e.n.restore(snap))
			if r := asked(t, d, got, pldm.CmdGetStatus, nil); r[0] != pldm.Success || r[1] != 0 {
				t.Errorf("GetStatus after the restore = %x, want the state idle", r)
			}
		})
		for _, row := range []struct {
			name string
			act  func(t *testing.T, e *emuNode, f *qemutest.Proc)
			eid  byte
		}{
			{"an AC loss takes the device's endpoint ID", func(t *testing.T, e *emuNode, f *qemutest.Proc) {
				operated(t, e.n, "ac-loss", feedA)
				gone(t, f)
				operated(t, e.n, "ac-restore", feedA)
				e.run(t)
			}, 0},
			{"an AC cycle takes it", func(t *testing.T, e *emuNode, f *qemutest.Proc) {
				operated(t, e.n, "ac-cycle", hostBody)
				gone(t, f)
				e.run(t)
			}, 0},
			{"a reset of the BMC leaves it", func(t *testing.T, e *emuNode, f *qemutest.Proc) {
				adminWant(t, e.n, 204, "POST", "/admin/v1/controller/reset", bmcBody)
				f.Await("system_reset")
			}, 9},
		} {
			t.Run(row.name, func(t *testing.T) {
				e, f, d, got := deviceNode(t)
				if eid := controlled(t, d, got, mctp.CmdSetEID, 0, 9); eid[1] != 9 {
					t.Fatalf("the endpoint ID was not set: %x", eid)
				}
				row.act(t, e, f)
				if eid := controlled(t, d, got, mctp.CmdGetEID); eid[0] != row.eid {
					t.Errorf("the endpoint ID is %d, want %d", eid[0], row.eid)
				}
			})
		}
	})
}

// deviceNode is the counted machine with a firmware device of card1 on a bus of its BMC, and what the device writes.
func deviceNode(t *testing.T) (*emuNode, *qemutest.Proc, i2c.Device, <-chan []byte) {
	t.Helper()
	p := qemutest.NewProgram(t)
	img := filepath.Join(t.TempDir(), "image")
	testkit.Must(t, os.WriteFile(img, emutest.Image(), 0o600))
	sum := sha256.Sum256(emutest.Image())
	file := emutest.Recipe(hex.EncodeToString(sum[:])) +
		"    i2c:\n      - {bus: aspeed.i2c.bus.1, address: 0x1d, kind: pldm, controller: 0x10, of: card1, firmware: fw,\n" +
		"         iana: 32473, uuid: 6f9c2b7e-1a4d-4c3b-9f2e-5d8a1b0c7e43, component: 1}\n"
	const hw = "platforms/counted/hardware.yaml"
	cfg := levelRig(t, "counted", machines.Write(countedEmulation, file),
		machines.Replace(hw, "card1: {kind: card}", "card1: {kind: card, firmware: [fw]}"),
		machines.Replace(hw, "power: host}\n",
			"power: host, flash: [card1]}\nfirmwareRules:\n  card.fw: {realisedBy: ac-cycle}\n"))
	cfg.Emulate = &EmulatedBMC{QEMU: p.Path, Directory: filepath.Join(p.Root, "emu"), Image: img}
	cfg.RedfishAddr, cfg.Log = testkit.Loopback(), &guardedBuffer{}
	e, f := emuUp(t, cfg, p)
	got := controllerBus(t, filepath.Join(cfg.Emulate.Directory, "node-1", "bmc", "i2c0c.sock"))
	return e, f, e.n.bmc.(*emulatedBMC).c.Parts()[0], got
}

// controllerBus is the emulator's controller socket at path, which takes every byte and gives each frame written to it.
func controllerBus(t *testing.T, path string) <-chan []byte {
	t.Helper()
	l, err := net.Listen("unix", path)
	testkit.Must(t, err)
	t.Cleanup(func() { l.Close() })
	got := make(chan []byte, 16)
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				var req [2]byte
				var frame []byte
				for {
					if _, err := io.ReadFull(conn, req[:]); err != nil {
						return
					}
					switch req[0] {
					case 'p':
						got <- frame
						frame = nil
						continue
					case 'w':
						frame = append(frame, req[1])
					}
					if _, err := conn.Write([]byte{0}); err != nil {
						return
					}
				}
			}()
		}
	}()
	return got
}

// asked writes the device a request of firmware update and gives its answer from the completion code on.
func asked(t *testing.T, d i2c.Device, got <-chan []byte, cmd byte, data []byte) []byte {
	t.Helper()
	h := pldm.Header{Instance: cmd & 0x1f, Request: true, Type: pldm.TypeUpdate, Command: cmd}
	out := exchanged(t, d, got, mctp.Message{SrcEID: 8, DestEID: 9, TagOwner: true, Type: mctp.TypePLDM,
		Body: append(h.Append(nil), data...)})
	_, answer, err := pldm.Decode(out.Body)
	testkit.Must(t, err)
	return answer
}

// controlled writes the device a control request and gives its answer's data.
func controlled(t *testing.T, d i2c.Device, got <-chan []byte, cmd byte, data ...byte) []byte {
	t.Helper()
	out := exchanged(t, d, got, mctp.Message{SrcEID: 8, TagOwner: true, Type: mctp.TypeControl,
		Body: append([]byte{0x81, cmd}, data...)})
	if len(out.Body) < 4 || out.Body[2] != mctp.Success {
		t.Fatalf("the answer %x", out.Body)
	}
	return out.Body[3:]
}

// exchanged writes the device a message of one packet and gives the one it answers with.
func exchanged(t *testing.T, d i2c.Device, got <-chan []byte, m mctp.Message) mctp.Message {
	t.Helper()
	packets, err := m.Packets()
	testkit.Must(t, err)
	frame, err := mctp.Frame{Dest: 0x1d, Src: 0x10, Packet: packets[0]}.Append(nil)
	testkit.Must(t, err)
	// Not settles: after a loss of power the device answers once its Run has begun, which no batch of the machine's tells.
	for end := time.Now().Add(failsafe); !d.Start(false); runtime.Gosched() {
		if time.Now().After(end) {
			t.Fatal("the device never answered its address")
		}
	}
	for _, b := range frame {
		if !d.Write(b) {
			t.Fatal("the device refused a byte")
		}
	}
	d.(*endpoint.Endpoint).Stop()
	select {
	case b := <-got:
		f, err := mctp.DecodeFrame(0x10, b)
		testkit.Must(t, err)
		var re mctp.Reassembler
		out, done, err := re.Add(f, time.Time{})
		if err != nil || !done {
			t.Fatalf("the answer %x: %v", b, err)
		}
		return out
	case <-time.After(failsafe):
		t.Fatal("the device did not answer")
		return mctp.Message{}
	}
}
