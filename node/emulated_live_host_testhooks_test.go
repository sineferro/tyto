// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"archive/tar"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/sineferro/tyto/emulated/ffs"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/testing/testkit"
)

const (
	liveRomulus = "TYTO_TEST_ROMULUS_IMAGE"
	hostFlash   = 64 << 20
	biosVersion = "3.0" // of the stepped platform's bundle
)

// chip is a flash in memory.
type chip []byte

func (c chip) WriteAt(p []byte, off int64) (int, error) {
	if off < 0 || off+int64(len(p)) > int64(len(c)) {
		return 0, io.ErrShortWrite
	}
	return copy(c[off:], p), nil
}

// hostUpdate is the update file the firmware takes for a host image of version.
func hostUpdate(t *testing.T, version string) []byte {
	t.Helper()
	image := chip(bytes.Repeat([]byte{0xff}, hostFlash))
	testkit.Must(t, ffs.Write(image, hostFlash, version))
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, f := range []struct {
		name string
		body []byte
	}{{"MANIFEST", []byte("purpose=xyz.openbmc_project.Software.Version.VersionPurpose.Host\nversion=" + version + "\n" +
		"MachineName=romulus\n")}, {"host.pnor", image}} {
		testkit.Must(t, w.WriteHeader(&tar.Header{Name: f.name, Mode: 0o644, Size: int64(len(f.body))}))
		_, err := w.Write(f.body)
		testkit.Must(t, err)
	}
	testkit.Must(t, w.Close())
	return b.Bytes()
}

// flashed is the version the host's flash at path reads, and whether it reads as a valid image.
func flashed(path string) (string, bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	v, err := ffs.Read(f, hostFlash)
	return v, err == nil
}

// inventoried says whether the firmware's inventory shows an image of version that it does not hold to be invalid.
func (f *liveBMC) inventoried(version string) bool {
	const inventory = "/redfish/v1/UpdateService/FirmwareInventory"
	_, body := f.redfish("GET", inventory, "")
	members, _ := body["Members"].([]any)
	for _, m := range members[:min(len(members), maxLinks)] {
		_, one := f.redfish("GET", linkOf(m), "")
		status, _ := one["Status"].(map[string]any)
		if one["Version"] == version && status["Health"] == "OK" {
			return true
		}
	}
	return false
}

func TestEmulatedLiveHostFlash(t *testing.T) {
	// The steps share one boot and one flash, each taking it as the one before left it.
	parent := t
	var fw *liveBMC
	var flash string
	boot := func(t *testing.T) *liveBMC {
		t.Helper()
		if fw == nil || parent.Failed() {
			t.Skip("the steps before did not leave a firmware to go on with")
		}
		return fw
	}
	slot := machine.Slot("bios", "fw", machine.Active)
	is := func(want machine.Value) func(machine.Instant) bool {
		return func(v machine.Instant) bool { got, _ := v.Value(slot); return got == want }
	}
	// off leaves the host off, as its flash is updated only then.
	off := func(t *testing.T, f *liveBMC, what string) {
		t.Helper()
		if f.power() != "Off" {
			f.reset(t, "ForceOff")
		}
		f.off(t, what)
	}
	// update pushes a host image of version and waits until the flash holds it.
	update := func(t *testing.T, f *liveBMC, version string) {
		t.Helper()
		f.push(t, hostUpdate(t, version))
		f.await(t, "the host's flash to hold "+version, 2*liveBoot, func() bool {
			got, valid := flashed(flash)
			return valid && got == version
		})
	}
	on := func(t *testing.T, f *liveBMC, want machine.Value) {
		t.Helper()
		f.reset(t, "On")
		until(t, f.e, "what the host read at its power on", is(want))
		until(t, f.e, "the host on", powerIs(machine.PowerOn))
	}
	t.Run("T-EMUC-100", func(t *testing.T) {
		t.Run("T-EMUC-101", func(t *testing.T) {
			qemu, image := liveSettings(t, liveRomulus)
			recipe := filepath.Join("..", "platform", "testdata", "emulation", "romulus.yaml")
			fw = bootMachine(parent, "stepped", qemu, image, recipe)
			flash = filepath.Join(fw.emulatedOf().Directory(), "flash1.img")
			fw.await(t, "the host's firmware in the inventory", liveSettle, func() bool { return fw.inventoried(biosVersion) })
		})
		t.Run("T-EMUC-102", func(t *testing.T) {
			f := boot(t)
			off(t, f, "the start")
			update(t, f, "4.0")
			on(t, f, machine.Value{Text: "4.0", Validity: machine.Valid})
		})
		t.Run("T-EMUC-103", func(t *testing.T) {
			f := boot(t)
			off(t, f, "the first update")
			before, err := os.ReadFile(flash)
			testkit.Must(t, err)
			f.push(t, hostUpdate(t, "5.0"))
			f.await(t, "the host's flash to be written", 2*liveBoot, func() bool {
				now, err := os.ReadFile(flash)
				return err == nil && !bytes.Equal(now, before)
			})
			operated(t, f.e.n, "ac-loss", feedA)
			if _, valid := flashed(flash); valid {
				t.Fatal("the writing was not cut in its middle")
			}
			operated(t, f.e.n, "ac-restore", feedA)
			f.ready(t, "the firmware's service after the cut")
			off(t, f, "the cut")
			on(t, f, machine.Value{Text: "4.0", Validity: machine.Failed})
			off(t, f, "the failed image")
			update(t, f, "6.0")
			on(t, f, machine.Value{Text: "6.0", Validity: machine.Valid})
		})
	})
}
