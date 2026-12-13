// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/sanitize"
	"github.com/sineferro/tyto/testing/admitted"
	"github.com/sineferro/tyto/testing/machines"
)

// A capture taken against a BMC, sanitized into a roost's sanitized captures, is a start of that roost.
func TestCaptureIntoRoost(t *testing.T) {
	withCredentials(t)
	dir := machines.Crafted(t)
	raw, key := filepath.Join(t.TempDir(), "raw"), filepath.Join(t.TempDir(), "key")
	out := filepath.Join(dir, "captures", "sanitized", "stubcap")
	if err := os.MkdirAll(filepath.Dir(out), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, bytes.Repeat([]byte{0x5a}, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	b := serve(t, nil)
	if got := command(t, cliArgs(t, "https://"+b.Addr(), "plat", "--out", raw, "--no-probes", "--roost", dir,
		"--family", "plain")...); got.code != 0 {
		t.Fatalf("capture exited %d (stderr %q)", got.code, got.stderr)
	}
	var stderr bytes.Buffer
	if err := sanitize.Main(sanitize.Env{Stdout: &bytes.Buffer{}, Stderr: &stderr},
		map[string]string{"in": raw, "out": out, "key": key}); err != nil {
		t.Fatalf("sanitize = %v (stderr %q)", err, stderr.String())
	}
	table, err := admitted.Families(dir)
	if err != nil {
		t.Fatal(err)
	}
	want, rep, err := importer.Import(out, importer.Options{Families: table})
	if err != nil {
		t.Fatalf("Import = %v", err)
	}
	res, err := admitted.Resolved(dir, admission.Request{Capture: &admission.Capture{Sanitized: "stubcap"}})
	if err != nil {
		t.Fatalf("Resolve = %v", err)
	}
	if got := res.Store(); len(want.Resources()) < 2 || !reflect.DeepEqual(got.Resources(), want.Resources()) ||
		got.Family() != "plain" ||
		!res.Taken().Equal(rep.Taken) {
		t.Errorf("%d resources of family %q, taken %v; the importer's %d, taken %v", len(got.Resources()), got.Family(),
			res.Taken(), len(want.Resources()), rep.Taken)
	}
	t.Run("the same capture under a name that is no id is refused unread", func(t *testing.T) {
		_, err := admitted.Resolved(dir, admission.Request{Capture: &admission.Capture{Sanitized: "stub:cap"}})
		var ref *admission.Refusal
		if !errors.As(err, &ref) || ref.Kind != admission.KindCapture {
			t.Errorf("Resolve = %v, want the capture refused", err)
		}
	})
}
