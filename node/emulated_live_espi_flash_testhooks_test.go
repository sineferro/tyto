// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/emulated/ffs"
	"github.com/sineferro/tyto/machine"
)

const chipsetBytes = 64 * kib

// flashTool is the tool for the driver's device, built for the controller.
func flashTool(t *testing.T) []byte {
	t.Helper()
	out := filepath.Join(t.TempDir(), "espiflash")
	build := exec.CommandContext(t.Context(), "go", "build", "-trimpath", "-ldflags=-s -w", "-o", out, "./testdata/espiflash")
	build.Env = append(os.Environ(), "GOOS=linux", "GOARCH=arm", "GOARM=7", "CGO_ENABLED=0")
	if said, err := build.CombinedOutput(); err != nil {
		t.Fatalf("the tool: %v\n%s", err, said)
	}
	tool, err := os.ReadFile(out)
	testkit.Must(t, err)
	return tool
}

// TestEmulatedLiveChipset has the image's own driver reach the flash of the host's chipset. The steps share one boot.
func TestEmulatedLiveChipset(t *testing.T) {
	qemu, image := liveSettings(t, liveImage)
	//nolint:gosec // the program that the environment names
	if exec.CommandContext(t.Context(), qemu, "-device", "espi-extern,help").Run() != nil {
		t.Skip("the emulator has no eSPI bus to play the host on")
	}
	tool := flashTool(t)
	rec, err := os.ReadFile(filepath.Join("..", "emulated", "testdata", "sdk.yaml"))
	testkit.Must(t, err)
	recipe := filepath.Join(t.TempDir(), "sdk.yaml")
	testkit.Must(t, os.WriteFile(recipe, []byte(strings.Replace(string(rec), "    kcs: 3\n",
		"    kcs: 3\n    espi: {flash: {size: 64KiB, holds: {component: bios, firmware: fw, "+
			"format: ffs}}}\n", 1)), 0o600))
	f := bootMachine(t, "stepped", qemu, image, recipe, nil)
	path := filepath.Join(f.e.n.bmc.(*emulatedBMC).Emulator().Directory(), "chipset.img")
	held := func(t *testing.T) []byte {
		t.Helper()
		b, err := os.ReadFile(path)
		testkit.Must(t, err)
		return b
	}
	sh, try := f.shell(t)
	defer sh.close()
	// does has the firmware run a command with stdin.
	does := func(t *testing.T, command string, stdin []byte) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), liveBoot)
		defer cancel()
		if _, err := sh.run(ctx, command, stdin); err != nil {
			f.fail(t, fmt.Sprintf("%s: %v", command, err))
		}
	}
	placed := func(t *testing.T) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), liveBoot)
		defer cancel()
		testkit.Must(t, shellUpload(ctx, sh.run, "/tmp/espiflash.part", "/tmp/espiflash", tool))
		does(t, "chmod +x /tmp/espiflash", nil)
	}
	// reads requires that the firmware reads the whole flash as the file has it.
	reads := func(t *testing.T) {
		t.Helper()
		out, _ := try("/tmp/espiflash read 0 " + strconv.Itoa(chipsetBytes) + " | sha256sum")
		if want := fmt.Sprintf("%x", sha256.Sum256(held(t))); !strings.HasPrefix(string(out), want) {
			t.Errorf("the firmware reads what hashes to %q, want %s", out, want)
		}
	}
	version := func() string {
		v, _ := f.e.n.Machine().View().Value(statekey.Slot("bios", "fw", statekey.Active))
		return v.Text
	}
	start := func(t *testing.T, a machine.Act, want string) {
		t.Helper()
		act(f.e, a)
		f.await(t, "the BIOS "+want+" at the host's start", liveSettle, func() bool { return version() == want })
	}
	imageOf := func(t *testing.T, version string) []byte {
		t.Helper()
		next := filepath.Join(t.TempDir(), "next")
		testkit.Must(t, os.WriteFile(next, bytes.Repeat([]byte{0xff}, chipsetBytes), 0o600))
		file, err := os.OpenFile(next, os.O_WRONLY, 0)
		testkit.Must(t, err)
		defer file.Close()
		testkit.Must(t, ffs.Write(file, chipsetBytes, version))
		b, err := os.ReadFile(next)
		testkit.Must(t, err)
		return b
	}
	replaced := func(t *testing.T, image []byte) {
		t.Helper()
		does(t, "/tmp/espiflash erase 0 "+strconv.Itoa(chipsetBytes), nil)
		if got := held(t); !bytes.Equal(got, bytes.Repeat([]byte{0xff}, chipsetBytes)) {
			t.Error("the flash is not erased")
		}
		does(t, "/tmp/espiflash write 0", image)
		if !bytes.Equal(held(t), image) {
			t.Error("the flash does not hold the image that the firmware wrote")
		}
	}
	// clock has the image's own tool read the chipset's clock over the messages.
	clock := func(t *testing.T) {
		t.Helper()
		f.await(t, "the chipset's clock at the tool", liveSettle, func() bool {
			out, _ := try("oob-pch-test -d /dev/aspeed-espi-oob -r")
			got := strings.Fields(string(out))
			return len(got) > 0 && got[len(got)-1] == time.Now().UTC().Format("06")
		})
	}
	placed(t)
	t.Run("the firmware reads the image of the version that the machine has", func(t *testing.T) {
		if got := version(); got != "3.0" {
			t.Fatalf("the machine has the BIOS %q", got)
		}
		reads(t)
	})
	t.Run("what it erases and writes is the BIOS at the host's next start", func(t *testing.T) {
		replaced(t, imageOf(t, "4.0"))
		reads(t)
		if got := version(); got != "3.0" {
			t.Errorf("the BIOS is %s before the host started", got)
		}
		start(t, machine.Reset{Target: "host", Class: machine.HostReset}, "4.0")
	})
	t.Run("a request past the end fails, and the next is served", func(t *testing.T) {
		was := held(t)
		for _, command := range []string{"read 65536 1", "read 65535 2", "erase 65536 4096", "write 65535"} {
			out, _ := try("echo no | /tmp/espiflash " + command + " || true")
			if !strings.Contains(string(out), "completed the request as failed") {
				t.Errorf("%s: the tool says %q", command, out)
			}
		}
		if !bytes.Equal(held(t), was) {
			t.Error("the flash changed")
		}
		reads(t)
	})
	t.Run("the wires and the messages go on meanwhile", func(t *testing.T) {
		does(t, "rm -f /tmp/stop /tmp/ended; (while [ ! -e /tmp/stop ]; do /tmp/espiflash read 0 65536 > /tmp/read || break; "+
			"echo >> /tmp/count; done; [ -e /tmp/stop ] && echo whole > /tmp/ended || echo cut > /tmp/ended) "+
			">/dev/null 2>&1 &", nil)
		rounds := func() int {
			out, _ := try("wc -l < /tmp/count")
			n, _ := strconv.Atoi(strings.TrimSpace(string(out)))
			return n
		}
		f.await(t, "the reads under way", liveSettle, func() bool { return rounds() > 0 })
		was := rounds()
		clock(t)
		for _, c := range []struct {
			op   machine.PowerOp
			want uint64
		}{{machine.Off, 0}, {machine.On, wiresOn}} {
			act(f.e, machine.Power{Computer: "host", Op: c.op})
			f.await(t, fmt.Sprintf("the wires after %v", c.op), liveSettle, func() bool {
				out, _ := try("devmem " + wireRegister + " 32")
				v, err := strconv.ParseUint(strings.TrimPrefix(strings.TrimSpace(string(out)), "0x"), 16, 32)
				return err == nil && v&wiresOn == c.want
			})
		}
		clock(t)
		f.await(t, "more reads", liveSettle, func() bool { return rounds() > was })
		does(t, "touch /tmp/stop", nil)
		f.await(t, "the reads' end", liveSettle, func() bool {
			out, _ := try("cat /tmp/ended")
			return strings.TrimSpace(string(out)) == "whole"
		})
	})
	t.Run("another controller finds it as the last one left it, and writes it too", func(t *testing.T) {
		was := held(t)
		adminWant(t, f.e.n, 204, "POST", replaceAt, theBMC)
		sh.close()
		f.await(t, "the firmware gone", liveSettle, func() bool { return !f.up() })
		f.ready(t, "the new controller's firmware")
		if !bytes.Equal(held(t), was) {
			t.Fatal("the swap changed the flash")
		}
		placed(t)
		reads(t)
		replaced(t, imageOf(t, "5.0"))
		act(f.e, machine.Power{Computer: "host", Op: machine.Off})
		f.await(t, "the host off", liveSettle, func() bool {
			v, _ := f.e.n.Machine().View().Value(statekey.Region("host", statekey.PowerRegion))
			return v.Text == statekey.PowerOff
		})
		start(t, machine.Power{Computer: "host", Op: machine.On}, "5.0")
	})
	if log := f.e.n.cfg.Log.(*guardedBuffer).String(); strings.Contains(log, "eSPI") || strings.Contains(log, "flash") {
		t.Errorf("the log says %q", log)
	}
}
