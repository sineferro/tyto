// SPDX-License-Identifier: BSD-3-Clause

package command

import (
	"bytes"
	"io"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/sineferro/roost/program/exit"
	"github.com/sineferro/roost/testing/authortest"
	"github.com/sineferro/roost/testing/machines"
)

// fullDisk is a standard output that takes no byte.
type fullDisk struct{}

func (fullDisk) Write([]byte) (int, error) { return 0, syscall.ENOSPC }

func TestCutOutput(t *testing.T) {
	checked := filepath.Join(t.TempDir(), "r")
	if code := Main([]string{"roost", "init", checked}, io.Discard, io.Discard); code != 0 {
		t.Fatalf("roost init exited %d", code)
	}
	gapped := authortest.Roost(t, "relay", "cap")
	if code := Main([]string{"roost", "scaffold", "--roost", gapped, "--capture", "cap", "--platform", "scaf"}, io.Discard,
		io.Discard); code != 0 {
		t.Fatalf("scaffold exited %d", code)
	}
	own := machines.Own(t)
	fresh := authortest.Roost(t, "relay", "cap")
	for _, c := range []struct {
		name, printed string
		args          []string
	}{
		{"roost check", "its digest", []string{"roost", "check", checked}},
		{"roost compare", "a set that is the same", []string{"roost", "compare", "--set", "boot/bmc/L1", own}},
		{"roost gaps", "its gaps", []string{"roost", "gaps", "--roost", gapped, "--capture", "cap"}},
		{"roost gaps", "its gaps as JSON", []string{"roost", "gaps", "--roost", gapped, "--json"}},
		{"roost gaps", "its proposals", []string{"roost", "gaps", "--roost", gapped, "--capture", "cap", "--propose"}},
		{"roost scaffold", "the files it wrote", []string{"roost", "scaffold", "--roost", fresh, "--capture", "cap",
			"--platform", "scaf"}},
	} {
		t.Run(c.name+" printing "+c.printed, func(t *testing.T) {
			var errs bytes.Buffer
			code := Main(c.args, fullDisk{}, &errs)
			want := "tyto " + c.name + ": internal error: no space left on device\n"
			if code != int(exit.Internal) || !strings.HasSuffix(errs.String(), want) {
				t.Errorf("with standard output full: exit %d, stderr %q; want %d and the system's reason", code, errs.String(),
					exit.Internal)
			}
		})
	}
}

func TestCutVersion(t *testing.T) {
	var errs bytes.Buffer
	if code := Main([]string{"--version"}, fullDisk{}, &errs); code != int(exit.Internal) ||
		errs.String() != "tyto: internal error: no space left on device\n" {
		t.Errorf("--version with standard output full: exit %d, stderr %q; want %d and the system's reason alone", code,
			errs.String(), exit.Internal)
	}
}
