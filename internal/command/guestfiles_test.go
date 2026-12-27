// SPDX-License-Identifier: BSD-3-Clause

package command

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sineferro/roost/testing/machines"
)

const guestFiles = "testdata/guestfiles/"

// accelerated is the test roost with two more GPUs in its machine integrity, links and signals of theirs, more signals among
// them, and a PCI layout.
func accelerated(t *testing.T, more string) string {
	t.Helper()
	layout, err := os.ReadFile(guestFiles + "layout.yaml")
	if err != nil {
		t.Fatal(err)
	}
	const parts = "  accel1: {kind: gpu, firmware: [fw]}\n  nic1: {kind: nic, firmware: [fw]}\n"
	return machines.Crafted(t, machines.Write("platforms/integrity/pci/host/a.yaml", string(layout)),
		machines.Replace("platforms/integrity/hardware.yaml", parts, parts+`  accel2: {kind: gpu}
  accel10: {kind: gpu}
  accel1-link2: {kind: port, board: accel1}
  accel1-link10: {kind: port, board: accel1}
  accel2-link2: {kind: port, board: accel2}
  accel2-link10: {kind: port, board: accel2}
  accel10-link2: {kind: port, board: accel10}
  accel10-link10: {kind: port, board: accel10}
  accel1-cover: {kind: cover, board: accel1}
  chassis: {kind: chassis}
links:
  nic1: {width: 16}
  accel1-link2: {width: 4}
  accel1-link10: {width: 4}
  accel2-link2: {width: 4}
  accel2-link10: {width: 4}
  accel10-link2: {width: 4}
  accel10-link10: {width: 4}
signals:
  accel1.temp0: {from: "41.0"}
  accel2.temp0: {from: "42.0"}
  accel1.power0: {from: "300"}
  nic1.slot: {from: "7"}
`+more))
}

func TestGuestFiles(t *testing.T) {
	const kinds = `  accel1.module: {from: "3", kind: module}
  accel2.module: {from: "1", kind: module}
  accel10.module: {from: "2", kind: module}
  accel1.core: {from: "55.5", kind: temperature}
  accel1.memory: {from: "60.5", kind: temperature}
  chassis.slot: {from: "12", kind: slot}
  chassis.tray: {from: "9", kind: tray-index}
`
	roost, kinded := accelerated(t, ""), accelerated(t, kinds)
	ran := func(args ...string) (code int, stdout, stderr string) {
		var out, errs bytes.Buffer
		code = Main(append([]string{"roost", args[0], "--roost", roost}, args[1:]...), &out, &errs)
		return code, out.String(), errs.String()
	}
	at := []string{"--platform", "integrity", "--bundle", "b1"}
	for _, c := range []struct{ golden, command, args string }{ // the last --roost holds
		{"device-accel2", "device", "--part accel2"},
		{"device-accel1", "device", "--part accel1 --machine integrity --with " + guestFiles + "with-device.yaml"},
		{"gpus", "gpus", "--with " + guestFiles + "with-gpus.yaml"},
		{"gpus-kinds", "gpus", "--roost " + kinded + " --with " + guestFiles + "with-product.yaml"},
	} {
		t.Run(c.golden, func(t *testing.T) {
			code, stdout, stderr := ran(append(append([]string{c.command}, at...), strings.Fields(c.args)...)...)
			if code != 0 || stderr != "" {
				t.Fatalf("exit %d, stderr %q", code, stderr)
			}
			path := guestFiles + c.golden + ".golden"
			if *update {
				if err := os.WriteFile(path, []byte(stdout), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if want, err := os.ReadFile(path); err != nil || stdout != string(want) {
				t.Errorf("printed\n%s\nand not what %s has (%v)", stdout, path, err)
			}
		})
	}
	badly := filepath.Join(t.TempDir(), "with.yaml")
	for name, c := range map[string]struct {
		args, with string
		code       int
		says       string
	}{
		"no part named":            {"device", "", 2, "--platform and --part are required"},
		"no --with":                {"gpus", "", 2, "--platform and --with are required"},
		"a file that is not there": {"gpus --with " + badly + "x", "", 2, "--with: the file cannot be read"},
		"a part there is none of":  {"device --part accel3", "", 2, "--part names no part of the platform's hardware.yaml"},
		"a part of a bridge alone": {"device --part nic1", "", 4, "the roost does not give the file: no PCI layout of the " +
			"computer at this bundle has a function of the part, other than a bridge"},
		"a best link that nobody gives": {"device --part accel1", "", 4, "the roost does not give the file: /pci/maxLink/width " +
			"is needed, and the layout does not say it of 0000:c1:00.0"},
		"a serial number the machine does not have": {"device --part accel2 --machine integrity", "", 4,
			"the roost does not give the file: the machine has no serial number of the part"},
		"a machine there is none of": {"device --part accel2 --machine none", "", 4,
			"machines/none.yaml is refused: the capture it names is missing or refused"},
		"no version": {"gpus", "mokka: {system: {driver_version: '1'}}", 4, "the roost does not give the file: /mokka/version " +
			"is needed, and it is of the product: --with gives it"},
		"no driver": {"gpus", "mokka: {version: '1'}", 4, "the roost does not give the file: /mokka/system/driver_version " +
			"is needed, and it is of the product: --with gives it"},
		"a fact of the roost": {"gpus", "mokka: {}\nkeys: {serialNumber: \"q:{gpu}.serial\"}", 2, "--with: what is given " +
			"cannot be put into the file: line 2: /keys/serialNumber comes from the roost"},
		"a key that the port cannot tell": {"gpus", "mokka: {version: '1', system: {driver_version: '1'}}\n" +
			"keys: {temperature: \"q:{gpu}.temp1\"}", 2, "--with: what is given cannot be put into the file: line 2: a key " +
			"that the state port of this platform does not tell"},
		"a file that is no mapping": {"device --part accel2", "[]", 2,
			"--with: what is given cannot be put into the file: it is no mapping"},
		"a file that is no YAML": {"device --part accel2", "{", 2,
			"--with: what is given cannot be put into the file: it is not YAML"},
	} {
		t.Run(name, func(t *testing.T) {
			args := strings.Fields(c.args)
			args = append(append([]string{args[0]}, at...), args[1:]...)
			if c.with != "" {
				if err := os.WriteFile(badly, []byte(c.with), 0o600); err != nil {
					t.Fatal(err)
				}
				args = append(args, "--with", badly)
			}
			code, stdout, stderr := ran(args...)
			want := "tyto roost " + args[0] + ": " + c.says
			if code != c.code || stdout != "" || !strings.HasPrefix(stderr, want) {
				t.Errorf("exit %d, stdout %q, stderr %q; want %d, nothing and %q", code, stdout, stderr, c.code, want)
			}
		})
	}
	if err := os.WriteFile(badly, bytes.Repeat([]byte("#"), 1<<20+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := ran("device", "--platform", "integrity", "--part", "accel2", "--with", badly); code != 2 ||
		stderr != "tyto roost device: --with: the file is over the byte limit\n" {
		t.Errorf("with a file of a byte over 1 MiB: exit %d, stderr %q", code, stderr)
	}
	for command, args := range map[string][]string{"device": {"--part", "accel2"},
		"gpus": {"--with", guestFiles + "with-gpus.yaml"}} {
		var errs bytes.Buffer
		code := Main(append(append([]string{"roost", command, "--roost", roost}, at...), args...), fullDisk{}, &errs)
		if want := "tyto roost " + command + ": internal error: no space left on device\n"; code != 5 || errs.String() != want {
			t.Errorf("%s with standard output full: exit %d, stderr %q; want 5 and %q", command, code, errs.String(), want)
		}
	}
	t.Run("a tree with several bundles and none named", func(t *testing.T) {
		code, _, stderr := ran("device", "--platform", "integrity", "--part", "accel2")
		if want := "tyto roost device: platforms/integrity is refused: the tree has several bundles: name one\n"; code != 2 ||
			stderr != want {
			t.Errorf("exit %d, stderr %q; want 2 and %q", code, stderr, want)
		}
	})
}
