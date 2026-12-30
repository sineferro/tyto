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
	"testing"
	"time"

	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/emulated/emutest"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/machine"
)

// consoleRig is a node of the host platform whose firmware has a port that joins the host's console, joined at the redial
// once the emulator's side of the port listens.
func consoleRig(t *testing.T, changes ...machines.Change) (*emuNode, net.Conn) {
	t.Helper()
	p := qemutest.NewProgram(t)
	img := filepath.Join(t.TempDir(), "image")
	testkit.Must(t, os.WriteFile(img, emutest.Image(), 0o600))
	sum := sha256.Sum256(emutest.Image())
	file := emutest.Recipe(hex.EncodeToString(sum[:])) + linesFile + "    console: ttyS2\n"
	cfg := levelRig(t, "host", append(changes, machines.Write("platforms/host/emulation/bmc.yaml", file))...)
	cfg.Emulate = &EmulatedBMC{QEMU: p.Path, Directory: filepath.Join(p.Root, "emu"), Image: img}
	cfg.RedfishAddr, cfg.Log = testkit.Loopback(), &guardedBuffer{}
	e, _ := emuUp(t, cfg, p)
	e.clk.AwaitArms(t, 20*time.Millisecond, 1)
	e.clk.AwaitArms(t, 100*time.Millisecond, 1) // the first dial failed: the port is dialed again after a pause
	sock := filepath.Join(p.Root, "emu", "node-1", "bmc", "console.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	testkit.Must(t, err)
	t.Cleanup(func() { ln.Close() })
	e.clk.Advance(100 * time.Millisecond)
	_ = ln.SetDeadline(time.Now().Add(failsafe))
	conn, err := ln.Accept()
	testkit.Must(t, err)
	t.Cleanup(func() { conn.Close() })
	return e, conn
}

func TestHostConsoleJoinsFirmwarePort(t *testing.T) {
	t.Parallel()
	e, conn := consoleRig(t)
	powerHost(e)
	e.clk.Advance(clockStep)
	e.clk.Advance(clockStep) // two POST states, then the host runs
	machineReaches(t, e, "a running host", func(v machine.Instant) bool {
		on, _ := e.n.Machine().Running("host")
		return on
	})
	t.Run("what the host writes reaches the firmware's port, in order", func(t *testing.T) {
		for _, text := range []string{"one ", "two"} {
			write := machine.Command{From: byOperator(), Act: machine.ConsoleWrite{Computer: "host", Text: text}}
			if r := e.n.Machine().Do(write); r.Outcome != machine.Applied {
				t.Fatalf("the host's console write: %+v", r)
			}
		}
		got := make([]byte, len("one two"))
		_ = conn.SetReadDeadline(time.Now().Add(failsafe))
		if _, err := io.ReadFull(conn, got); err != nil || string(got) != "one two" {
			t.Errorf("the firmware's port got %q, %v", got, err)
		}
	})
	t.Run("what the firmware writes reaches the host as typed text", func(t *testing.T) {
		if _, err := conn.Write([]byte("root\n")); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(failsafe)
		var got []byte
		for string(got) != "root\n" && time.Now().Before(deadline) {
			b, _ := e.n.Machine().Typed("host")
			got = append(got, b...)
		}
		if string(got) != "root\n" {
			t.Errorf("the host was typed %q", got)
		}
	})
}

func TestHostConsoleAcrossLevelMove(t *testing.T) {
	t.Parallel()
	e, conn := consoleRig(t, toB2)
	powerHost(e)
	selfMove(t, e.n, "b2")
	write := machine.Command{From: byOperator(), Act: machine.ConsoleWrite{Computer: "host", Text: "after"}}
	if r := e.n.Machine().Do(write); r.Outcome != machine.Applied {
		t.Fatalf("the host's console write: %+v", r)
	}
	got := make([]byte, len("after"))
	_ = conn.SetReadDeadline(time.Now().Add(failsafe))
	if _, err := io.ReadFull(conn, got); err != nil || string(got) != "after" {
		t.Errorf("the firmware's port got %q, %v, from the machine after the move", got, err)
	}
}

func TestHostIPMIFollowsFirmware(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		extra   string
		want    bool
		address int
	}{
		"none": {"", false, 0},
		"KCS":  {"    kcs: 3\n", true, 0},
		"SSIF": {"    ssif: {bus: aspeed.i2c.bus.11, address: 0x10}\n", true, 0x10},
	} {
		t.Run(name, func(t *testing.T) {
			p := qemutest.NewProgram(t)
			img := filepath.Join(t.TempDir(), "image")
			testkit.Must(t, os.WriteFile(img, emutest.Image(), 0o600))
			sum := sha256.Sum256(emutest.Image())
			file := emutest.Recipe(hex.EncodeToString(sum[:])) + c.extra
			cfg := levelRig(t, "host", machines.Write("platforms/host/emulation/bmc.yaml", file))
			cfg.Emulate = &EmulatedBMC{QEMU: p.Path, Directory: filepath.Join(p.Root, "emu"), Image: img}
			cfg.RedfishAddr, cfg.Log = testkit.Loopback(), &guardedBuffer{}
			e := emuServed(t, cfg, p)
			got := e.n.bmc.HostIPMI()
			if (got != nil) != c.want || got != nil && (got.Address != c.address || got.Ask == nil) {
				t.Errorf("the host's interface is %+v", got)
			}
		})
	}
}
