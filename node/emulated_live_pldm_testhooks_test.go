// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"hash/crc32"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/emulated/emutest"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/node/board"
)

// The journey of a firmware device: the image with a PLDM daemon finds the device on its bus and updates it. Nothing in the
// image sets the bus up and its Redfish update does not reach the daemon, so the journey does both at the BMC's shell, as an
// administrator would.
const (
	livePLDMImage = "TYTO_TEST_GB200NVL_IMAGE"
	// liveRecord, where set, is a directory that keeps the BMC's own journal of a failed journey.
	liveRecord = emutest.RecordDir
	// liveTraceI2C, as 1, has the emulator write its I2C events there too, which slows a journey that keeps short timeouts.
	liveTraceI2C = "TYTO_TEST_TRACE_I2C"

	journeyVersion = "3.1" // one that the machine's firmware steps take from 3.0
	journeyImage   = 64 << 10
)

const linkUnit = `[Unit]
Description=Bring up the MCTP link of I2C bus 1
Before=mctpd.service

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/bin/sh -c 'mctp link set mctpi2c1 up && mctp addr add 8 dev mctpi2c1'

[Install]
WantedBy=multi-user.target
`

const reactorUnit = "xyz.openbmc_project.mctpreactor.service"

// listEndpoints writes a line for each endpoint of the MCTP daemon, under either of the names it has had: its path and its
// message types.
const listEndpoints = "for s in au.com.codeconstruct.MCTP1 xyz.openbmc_project.MCTP; do " +
	"busctl --list tree $s 2>/dev/null | grep /endpoints/ | while read -r p; do " +
	"echo \"$p $(busctl get-property $s $p xyz.openbmc_project.MCTP.Endpoint SupportedMessageTypes)\"; " +
	"done; done"

const endpointRecord = `{"Name": "tyto endpoint", "Type": "Board", "Probe": "TRUE",
 "Exposes": [{"Name": "tyto endpoint", "Type": "MCTPI2CTarget", "Bus": "1", "Address": "0x1d"}]}
`

// journeyRig is a machine whose BMC flashes a part with a version, run by the emulation file of the image as it ships, with
// that part behind the file's device.
func journeyRig(t *testing.T) rig {
	t.Helper()
	file, err := os.ReadFile(filepath.Join("testdata", "emulation", "gb200nvl-pldm.yaml"))
	testkit.Must(t, err)
	body := string(file)
	for old, to := range map[string]string{"  - levels: [\"20250702\"]\n    machine:": "  - machine:", "of: gpu1,": "of: bios,"} {
		if strings.Count(body, old) != 1 {
			t.Fatalf("the emulation file does not hold %q once", old)
		}
		body = strings.Replace(body, old, to, 1)
	}
	return levelRig(t, "stepped", machines.Write("platforms/stepped/emulation/bmc.yaml", body))
}

// partReset is the reset that the part's rule realises an image at.
func partReset(t *testing.T, n *Node) {
	t.Helper()
	r := n.Machine().Do(machine.Command{From: byOperator(), Act: machine.Reset{Target: "host", Class: machine.HostReset}})
	if r.Outcome != machine.Applied {
		t.Fatalf("the reset: %+v", r)
	}
}

// pldmDescriptor is a descriptor of a package's device record: its kind and its data.
type pldmDescriptor struct {
	kind uint16
	data []byte
}

const (
	// The kinds of a descriptor. The data of one that a vendor defines begins with its title.
	ianaDescriptor   uint16 = 0x0001
	uuidDescriptor   uint16 = 0x0002
	vendorDescriptor uint16 = 0xffff

	asciiString   byte   = 1      // the type of a string
	firmwareClass uint16 = 0x000a // the classification of a component
	pldmMessages         = 1      // the type of message by which MCTP carries PLDM
)

// pldmPackage is a firmware update package of format revision 1 whose own version is named, with one device record, of the
// descriptors, and one component image.
func pldmPackage(named string, device []pldmDescriptor, component uint16, version string, image []byte) []byte {
	le := binary.LittleEndian
	text := func(b []byte, s string) []byte { return append(append(b, asciiString, byte(len(s))), s...) }
	var descriptors []byte
	for _, d := range device {
		descriptors = le.AppendUint16(le.AppendUint16(descriptors, d.kind), uint16(len(d.data)))
		descriptors = append(descriptors, d.data...)
	}

	record := []byte{byte(len(device))}
	record = le.AppendUint32(record, 0) // update options
	record = append(record, asciiString, byte(len(version)))
	record = le.AppendUint16(record, 0)            // package data
	record = append(append(record, 1), version...) // the one component, and the set's version
	record = append(record, descriptors...)
	record = append(le.AppendUint16(nil, uint16(len(record)+2)), record...)

	// Identifier, revision, header size, release time, bitmap length and the package's version.
	head := []byte{0xf0, 0x18, 0x87, 0x8c, 0xcb, 0x7d, 0x49, 0x43, 0x98, 0x00, 0xa0, 0x2f, 0x05, 0x9a, 0xca, 0x02, 1}
	sizeAt := len(head)
	head = append(append(head, 0, 0), make([]byte, 13)...)
	head = text(le.AppendUint16(head, 8), named)
	head = append(append(head, 1), record...)

	head = le.AppendUint16(head, 1) // component images
	head = le.AppendUint16(le.AppendUint16(head, firmwareClass), component)
	head = le.AppendUint32(head, 0xffffffff) // no comparison stamp
	head = le.AppendUint16(le.AppendUint16(head, 0), 0)
	offsetAt := len(head)
	head = le.AppendUint32(le.AppendUint32(head, 0), uint32(len(image)))
	head = text(head, version)

	size := len(head) + 4
	le.PutUint16(head[sizeAt:], uint16(size))
	le.PutUint32(head[offsetAt:], uint32(size))
	head = le.AppendUint32(head, crc32.ChecksumIEEE(head))
	return append(head, image...)
}

// byIdentity are the descriptors of a device without a PCI identity: its IANA enterprise number and its UUID.
func byIdentity(iana uint32, uuid [16]byte) []pldmDescriptor {
	return []pldmDescriptor{{ianaDescriptor, binary.LittleEndian.AppendUint32(nil, iana)}, {uuidDescriptor, uuid[:]}}
}

func TestPLDMJourneyParts(t *testing.T) {
	t.Parallel()
	t.Run("the package places its image after a header whose sizes and checksum hold", func(t *testing.T) {
		image := []byte("the image")
		b := pldmPackage("tyto", byIdentity(32473, [16]byte{1, 2, 3}), 7, "3.1", image)
		le := binary.LittleEndian
		size := int(le.Uint16(b[17:]))
		if size+len(image) != len(b) || !bytes.Equal(b[size:], image) {
			t.Fatalf("a header of %d bytes and an image of %d in %d", size, len(image), len(b))
		}
		if got := le.Uint32(b[size-4:]); got != crc32.ChecksumIEEE(b[:size-4]) {
			t.Errorf("the header's checksum is %#x", got)
		}
		// The component's size and offset are what stand before its version string and the checksum.
		end := size - 4 - 2 - len("3.1")
		if le.Uint32(b[end-8:]) != uint32(size) || le.Uint32(b[end-4:]) != uint32(len(image)) {
			t.Errorf("the component is at %d for %d", le.Uint32(b[end-8:]), le.Uint32(b[end-4:]))
		}
		// The record's length leads it to the component count, which is one.
		record := 17 + 2 + 13 + 2 + 2 + len("tyto") + 1
		if n := int(le.Uint16(b[record:])); le.Uint16(b[record+n:]) != 1 {
			t.Errorf("a device record of %d bytes does not end at the components", n)
		}
	})
	t.Run("the journey's machine takes its version into the device's part, active at the part's reset", func(t *testing.T) {
		r := modelServed(t, journeyRig(t))
		recipe, err := r.n.recipeFor(answerer.BMC)
		if err != nil || !slices.ContainsFunc(recipe.I2C, func(x platform.RecipeI2C) bool {
			return x.Kind == platform.PartPLDM && x.Of == "bios"
		}) {
			t.Fatal("the node's recipe has no device of the part")
		}
		d := board.Device(r.n.board(answerer.BMC), answerer.BMC, platform.RecipeI2C{Of: "bios", Firmware: "fw"})
		if !d.Allowed(journeyVersion) || !d.Flash(journeyVersion, stillWanted) {
			t.Fatal("the version is not taken")
		}
		if got := d.State(); got.Pending != journeyVersion || got.Active == journeyVersion {
			t.Fatalf("before the reset: %+v", got)
		}
		partReset(t, r.n)
		if got := d.State(); got.Active != journeyVersion {
			t.Errorf("after the reset: %+v", got)
		}
	})
}

// traced is the emulator with its I2C events written to a file of dir, which is what the recorded exchange is taken from.
func traced(t *testing.T, qemu, dir string) string {
	t.Helper()
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	program, err := filepath.Abs(qemu)
	testkit.Must(t, err)
	trace, err := filepath.Abs(filepath.Join(dir, "pldm-i2c.trace"))
	testkit.Must(t, err)
	script := filepath.Join(t.TempDir(), "qemu")
	body := "#!/bin/sh\nexec " + quote(program) + " \"$@\" -trace 'enable=i2c_*' -trace " + quote("file="+trace) + "\n"
	testkit.Must(t, os.WriteFile(script, []byte(body), 0o700))
	return script
}

func TestEmulatedLivePLDM(t *testing.T) {
	t.Run("T-EMUC-130", func(t *testing.T) {
		qemu, image := liveSettings(t, livePLDMImage)
		record := os.Getenv(liveRecord)
		if record != "" && os.Getenv(liveTraceI2C) == "1" {
			qemu = traced(t, qemu, record)
		}
		sum := func() [32]byte {
			b, err := os.ReadFile(image)
			testkit.Must(t, err)
			return sha256.Sum256(b)
		}
		before := sum()

		cfg := journeyRig(t)
		cfg.Emulate = &EmulatedBMC{QEMU: qemu, Directory: filepath.Join(t.TempDir(), "emu"), Image: image, forwards: []int{22},
			record: emutest.Record(t, "bmc")}
		cfg.RedfishAddr, cfg.Log = testkit.Loopback(), &guardedBuffer{}
		n, err := cfg.New(t, clock.Real())
		testkit.Must(t, err)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- n.Serve(ctx) }()
		t.Cleanup(func() { cancel(); <-done })
		f := &liveBMC{e: &emuNode{n: n}}
		bmc := f.emulatedOf()

		kept := &keptShell{user: shellUser, password: shellPassword, dial: func(ctx context.Context) (net.Conn, error) {
			return bmc.Dial(ctx, 22)
		}}
		t.Cleanup(kept.close)
		within := func(bound time.Duration, command string, stdin []byte) ([]byte, error) {
			ctx, cancel := context.WithTimeout(ctx, bound)
			defer cancel()
			return kept.run(ctx, command, stdin)
		}
		try := func(command string, stdin []byte) ([]byte, error) { return within(time.Minute, command, stdin) }
		// The BMC takes a login before its boot is over, and what restarts services then waits behind the boot's own.
		run := func(what, command string, stdin []byte) []byte {
			t.Helper()
			out, err := within(liveBoot, command, stdin)
			if err != nil {
				t.Fatalf("%s: %v", what, err)
			}
			return out
		}
		if record != "" {
			t.Cleanup(func() { // before the login's own cleanup
				if !t.Failed() {
					return
				}
				journal, err := try("journalctl --no-pager -b | tail -c 60000; systemctl --failed --no-pager; "+
					"mctp link; mctp addr", nil)
				if err == nil {
					err = os.WriteFile(filepath.Join(record, "pldm-journal.txt"), journal, 0o600)
				}
				if err != nil {
					t.Logf("the BMC's journal was not kept: %v", err)
				}
			})
		}

		// The firmware tells nothing of its shell's start: a command is tried until one is taken.
		f.await(t, "a login at the BMC's shell", liveBoot, func() bool {
			_, err := try("true", nil)
			return err == nil
		})
		run("the node of the file's environment and its link",
			"test -e '/sys/firmware/devicetree/base/ahb/apb@1e780000/bus@1e78a000/i2c@100/mctp@10/compatible' && "+
				"mctp link show mctpi2c1", nil)
		run("the link's unit", "cat > /etc/systemd/system/tyto-mctp.service", []byte(linkUnit))
		run("the inventory record",
			"mkdir -p /etc/entity-manager/configurations && cat > /etc/entity-manager/configurations/tyto.json",
			[]byte(endpointRecord))
		// The MCTP daemon is up by now, and is started again behind the link, as the unit has it at the next boot. The
		// reactor, which has the daemon set up the inventory's endpoints, needs both services: a restart of either restarts
		// it, and systemd refuses its third start in 30 seconds, the boot's included. So it is stopped first and started once.
		run("the binding", "systemctl daemon-reload && systemctl enable --now tyto-mctp.service && "+
			"systemctl stop "+reactorUnit+" && systemctl restart mctpd.service && "+
			"systemctl restart xyz.openbmc_project.EntityManager.service && "+
			"systemctl reset-failed "+reactorUnit+" && systemctl start "+reactorUnit, nil)
		f.await(t, "the endpoint, listed with PLDM", liveSettle*3, func() bool {
			out, err := try(listEndpoints, nil)
			return err == nil && endpointOfType(out, pldmMessages)
		})

		software := func() []string {
			out, err := try("busctl --list tree xyz.openbmc_project.PLDM", nil)
			if err != nil {
				return nil
			}
			return softwarePaths(out)
		}
		f.await(t, "the daemon's objects", liveSettle*3, func() bool {
			_, err := try("busctl --list tree xyz.openbmc_project.PLDM", nil)
			return err == nil
		})
		had := software()
		x, _ := n.recipeFor(answerer.BMC)
		at := slices.IndexFunc(x.I2C, func(p platform.RecipeI2C) bool { return p.Kind == platform.PartPLDM })
		device := board.Device(n.board(answerer.BMC), answerer.BMC, x.I2C[at])
		if got := device.State(); got.Active == journeyVersion || got.Pending != "" {
			t.Fatalf("before the update: %+v", got)
		}
		content := make([]byte, journeyImage)
		for i := range content {
			content[i] = byte(i % 251)
		}
		run("the package", "mkdir -p /tmp/images && cat > /tmp/images/tyto.pldm",
			pldmPackage("tyto", byIdentity(x.I2C[at].IANA, uuidOf(t, x.I2C[at].UUID)), x.I2C[at].Component, journeyVersion,
				content))

		var update string
		f.await(t, "the daemon's object of the package", liveSettle*3, func() bool {
			for _, p := range software() {
				if !slices.Contains(had, p) {
					update = p
				}
			}
			return update != ""
		})
		run("the activation", "busctl set-property xyz.openbmc_project.PLDM "+update+
			" xyz.openbmc_project.Software.Activation RequestedActivation s "+
			"xyz.openbmc_project.Software.Activation.RequestedActivations.Active", nil)
		// The device writes the machine's part as it enters APPLY, and the daemon calls the package active once the device
		// has answered its activation, which follows ApplyComplete.
		f.await(t, "the machine's pending version", liveBoot, func() bool { return device.State().Pending == journeyVersion })
		f.await(t, "the daemon's activation done", liveSettle*3, func() bool {
			out, err := try("busctl get-property xyz.openbmc_project.PLDM "+update+
				" xyz.openbmc_project.Software.Activation Activation", nil)
			return err == nil && activationOf(out) == "Active"
		})
		if got := device.State(); got.Active == journeyVersion {
			t.Errorf("active before the part's reset: %+v", got)
		}
		partReset(t, n)
		if got := device.State(); got.Active != journeyVersion {
			t.Errorf("after the part's reset: %+v", got)
		}
		if sum() != before {
			t.Error("the image file was changed")
		}
	})
}

// uuidOf is the bytes of a UUID as the file writes it.
func uuidOf(t *testing.T, s string) (out [16]byte) {
	t.Helper()
	b, err := hex.DecodeString(strings.ReplaceAll(s, "-", ""))
	if err != nil || len(b) != len(out) {
		t.Fatal("the file's UUID cannot be read")
	}
	return [16]byte(b)
}
