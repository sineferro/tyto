// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/emulated/ffs"
	"github.com/sineferro/tyto/machine"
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

// hostUpdater is the service that holds the host's firmware images.
const hostUpdater = "org.open_power.Software.Host.Updater"

// shell is a login at the BMC, which its user closes, and what runs one command there within a minute.
func (f *liveBMC) shell(t *testing.T) (*keptShell, func(command string) ([]byte, error)) {
	kept := &keptShell{user: shellUser, password: shellPassword, dial: func(ctx context.Context) (net.Conn, error) {
		return f.emulatedOf().Dial(ctx, 22)
	}}
	return kept, func(command string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		return kept.run(ctx, command, nil)
	}
}

// activationAt reads how far the host updater is with the activation of the image at path.
func activationAt(path string) string {
	return "busctl get-property " + hostUpdater + " " + path + " xyz.openbmc_project.Software.Activation Activation"
}

// placed gives the firmware the update file by its other route, its image manager's upload directory over its shell, and
// asks for its activation, which the manager does not do by itself. It returns the image's object.
func (f *liveBMC) placed(t *testing.T, update []byte) string {
	t.Helper()
	kept, try := f.shell(t)
	defer kept.close()
	var had []string
	f.await(t, "the host updater's objects at the BMC's shell", liveSettle*3, func() bool {
		out, err := try("busctl --list tree " + hostUpdater)
		had = softwarePaths(out)
		return err == nil
	})
	ctx, cancel := context.WithTimeout(t.Context(), liveBoot) // a whole flash goes through the emulated processor's cipher
	defer cancel()
	testkit.Must(t, shellUpload(ctx, kept.run, uploadPart, uploadPlaced, update))
	var added string
	f.await(t, "the placed image ready to activate", liveSettle*3, func() bool {
		out, err := try("busctl --list tree " + hostUpdater)
		if err != nil {
			return false
		}
		for _, p := range softwarePaths(out) {
			if slices.Contains(had, p) {
				continue
			}
			value, err := try(activationAt(p))
			if err == nil && activationOf(value) == "Ready" {
				added = p
			}
		}
		return added != ""
	})
	_, err := try("busctl set-property " + hostUpdater + " " + added +
		" xyz.openbmc_project.Software.Activation RequestedActivation s " +
		"xyz.openbmc_project.Software.Activation.RequestedActivations.Active")
	testkit.Must(t, err)
	return added
}

// activated returns once the firmware has ended the activation of the image at path, which is after its last write to the
// flash: until then it may drop a power change.
func (f *liveBMC) activated(t *testing.T, path string) {
	t.Helper()
	kept, try := f.shell(t)
	defer kept.close()
	f.await(t, "the end of the image's activation", 2*liveBoot, func() bool {
		value, err := try(activationAt(path))
		state := activationOf(value)
		if err == nil && state == "Failed" {
			f.fail(t, "the firmware failed the image's activation")
		}
		return err == nil && state == "Active"
	})
}

// hardwareUnits are the firmware's services that need hardware the emulated board lacks: those that drive the host processor's
// own, and the one that draws the host's console on the BMC's display. That display never says that a frame is done, so each
// draw hangs for ten seconds, and a power off waits for it.
const hardwareUnits = "avsbus-disable@ avsbus-enable@ vrm-control@ fsi-scan@ start_host@ fbterm"

// hostless has the firmware boot the host without that hardware: the services that need it do nothing until the firmware's
// next start. As they are, those of the processor fail, and with them each boot: a power on is dropped where the first of them
// fails before the power line is raised. Nor does the firmware boot the host again when its watchdog, which this host never
// feeds, runs out: an update that met the host on would be failed.
func (f *liveBMC) hostless(t *testing.T) {
	t.Helper()
	kept, try := f.shell(t)
	defer kept.close()
	f.await(t, "the services of the missing hardware out of the way", liveSettle*3, func() bool {
		_, err := try("for u in " + hardwareUnits + "; do d=/run/systemd/system/$u.service.d; mkdir -p $d && " +
			`printf '[Service]\nExecStartPre=\nExecStart=\nExecStart=/bin/true\n' > $d/tyto.conf || exit 1; done; ` +
			"systemctl daemon-reload")
		return err == nil
	})
	f.await(t, "the firmware to give up its boot retries", liveSettle, func() bool {
		f.redfish("PATCH", liveSystem, `{"Boot":{"AutomaticRetryConfig":"Disabled"}}`)
		_, body := f.redfish("GET", liveSystem, "")
		boot, _ := body["Boot"].(map[string]any)
		return boot["AutomaticRetryConfig"] == "Disabled"
	})
}

// give hands the firmware a host image of version: by the Redfish push, or, where the firmware refuses its size, through its
// upload directory. It returns the object of an image that was placed, and none for a push.
func (f *liveBMC) give(t *testing.T, version string) string {
	t.Helper()
	update := hostUpdate(t, version)
	code, err := f.offer(t, update)
	switch {
	case err != nil:
		t.Fatalf("the push of %s: %v", version, err)
	case code == http.StatusRequestEntityTooLarge:
		t.Logf("%s: the push of %d bytes was refused for its size (%d); placing it in the upload directory", version,
			len(update), code)
		return f.placed(t, update)
	case code >= 300:
		t.Fatalf("the firmware answered %d to the update", code)
	default:
		t.Logf("%s: taken by the Redfish push (%d)", version, code)
	}
	return ""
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
	slot := statekey.Slot("bios", "fw", statekey.Active)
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
	// update gives the firmware a host image of version and waits until the flash holds it and the firmware is done with it.
	update := func(t *testing.T, f *liveBMC, version string) {
		t.Helper()
		if image := f.give(t, version); image != "" {
			f.activated(t, image)
		}
		f.await(t, "the host's flash to hold "+version, 2*liveBoot, func() bool {
			got, valid := flashed(flash)
			return valid && got == version
		})
	}
	on := func(t *testing.T, f *liveBMC, want machine.Value) {
		t.Helper()
		f.reset(t, "On")
		f.shows(t, "what the host read at its power on", is(want))
		f.shows(t, "the host on", powerIs(statekey.PowerOn))
	}
	t.Run("T-EMUC-100", func(t *testing.T) {
		t.Run("T-EMUC-101", func(t *testing.T) {
			qemu, image := liveSettings(t, liveRomulus)
			recipe := filepath.Join("testdata", "emulation", "romulus.yaml")
			fw = bootMachine(parent, "stepped", qemu, image, recipe, nil)
			flash = filepath.Join(fw.emulatedOf().Directory(), "flash1.img")
			fw.await(t, "the host's firmware in the inventory", liveSettle, func() bool { return fw.inventoried(biosVersion) })
			fw.hostless(t)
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
			f.give(t, "5.0")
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
			f.hostless(t)
			off(t, f, "the cut")
			on(t, f, machine.Value{Text: "4.0", Validity: machine.Failed})
			off(t, f, "the failed image")
			update(t, f, "6.0")
			on(t, f, machine.Value{Text: "6.0", Validity: machine.Valid})
		})
	})
}
