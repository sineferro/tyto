// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/sineferro/libhootl/qemu/devices/i2c"
	"github.com/sineferro/libhootl/qemu/devices/pldm"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/emulated/emutest"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/node/nodetest"
)

func TestEmulatedDevicePart(t *testing.T) {
	t.Run("a running node's device part", func(t *testing.T) {
		t.Run("the running node gives the device its part, which is silent once gone", func(t *testing.T) {
			e, _, d, _ := deviceNode(t)
			partsSettle(t, "a device that answers its address", func() bool { return d.Start(false) })
			e.n.Machine().Do(machine.Command{From: byOperator(), Act: machine.Fault{Target: "card1", Name: statekey.FaultAbsent}})
			partsSettle(t, "a device that is gone with its part", func() bool { return !d.Start(false) })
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
				nodetest.Parked(t, done, "board.devicePart.Flash")
			})
			defer OnCrashPoint(nil)
			testkit.Must(t, r.n.level("b2"))
			<-done
			if took, got := <-took, d.State(); !took || got.Active != "3.2" {
				t.Errorf("the flash taken %t leaves %+v", took, got)
			}
		})
		for _, row := range []struct {
			name string
			act  func(t *testing.T, e *emuNode, f *qemutest.Proc)
			eid  byte
		}{
			{"an AC loss takes the device's endpoint ID", func(t *testing.T, e *emuNode, f *qemutest.Proc) {
				operated(t, e.n, "ac-loss", feedA)
				processGone(t, f)
				operated(t, e.n, "ac-restore", feedA)
				e.run(t)
			}, 0},
			{"an AC cycle takes it", func(t *testing.T, e *emuNode, f *qemutest.Proc) {
				operated(t, e.n, "ac-cycle", hostBody)
				processGone(t, f)
				e.run(t)
			}, 0},
			{"a reset of the BMC leaves it", func(t *testing.T, e *emuNode, f *qemutest.Proc) {
				adminWant(t, e.n, 204, "POST", "/admin/v1/controller/reset", bmcBody)
				f.Await("system_reset")
			}, 9},
		} {
			t.Run(row.name, func(t *testing.T) {
				e, f, d, got := deviceNode(t)
				if eid := controlled(t, d, got, setEID, 0, 9); eid[1] != 9 {
					t.Fatalf("the endpoint ID was not set: %x", eid)
				}
				row.act(t, e, f)
				if eid := controlled(t, d, got, getEID); eid[0] != row.eid {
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
	return e, f, e.n.bmc.(*emulatedBMC).Emulator().Parts()[0].Device, got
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

// The MCTP control commands that the tests send.
const (
	setEID = 0x01
	getEID = 0x02
)

// controlled writes the device a control request, as the controller at 0x10 of endpoint ID 8 does, and gives its answer's data.
func controlled(t *testing.T, d i2c.Device, got <-chan []byte, cmd byte, data ...byte) []byte {
	t.Helper()
	body := append([]byte{0x21, 0x01, 0x00, 0x08, 0xc8, 0x00, 0x81, cmd}, data...) // one packet of one message, tag 0
	frame := append([]byte{0x0f, byte(len(body))}, body...)
	frame = append(frame, i2c.PEC(i2c.PEC(0, []byte{0x1d << 1}), frame))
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
	d.(*pldm.Device).Stop()
	select {
	case b := <-got:
		end := len(b) - 1
		if end < 11 || int(b[1]) != end-2 || i2c.PEC(i2c.PEC(0, []byte{0x10 << 1}), b[:end]) != b[end] ||
			!bytes.Equal(b[2:5], []byte{0x3b, 0x01, 0x08}) || !bytes.Equal(b[6:11], []byte{0xc0, 0x00, 0x01, cmd, 0x00}) {
			t.Fatalf("the answer % x", b)
		}
		return b[11:end]
	case <-time.After(failsafe):
		t.Fatal("the device did not answer")
		return nil
	}
}
