// SPDX-License-Identifier: BSD-3-Clause

package fixtures_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/identity"
	"github.com/sineferro/tyto/roost"
	"github.com/sineferro/tyto/testing/build"
	"github.com/sineferro/tyto/testing/fixtures"
)

// serial is a machine of a service root that holds a serial number.
const serial = `apiVersion: tyto/v1
kind: Machine
family: plain
styles: {c: {headers: [[Content-Length, "${length}"]]}}
resources:
  - {path: /redfish/v1, style: c, body: {SerialNumber: SERIAL-0001, Links: {Sessions: {"@odata.id": /redfish/v1/S}}}}
  - {path: /redfish/v1/S, style: c, body: {Members: []}}
`

func serialTree(t *testing.T) *build.Tree {
	t.Helper()
	m, err := roost.ReadMachine([]byte(serial))
	if err != nil {
		t.Fatal(err)
	}
	x, err := m.Expand(nil)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := build.New(x)
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

func TestBuildTree(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	t.Run("a plant replaces the machine's own value wherever the capture holds it", func(t *testing.T) {
		out := filepath.Join(t.TempDir(), "dump")
		planted := fixtures.Value{Class: identity.Serial, Value: "PLANTED-9", Replaces: []string{"SERIAL-0001"}}
		plant := &fixtures.Plant{Values: []fixtures.Value{planted}}
		m, err := fixtures.BuildTree(out, fixtures.CrawlDir, serialTree(t), fixtures.Tree{Now: at, Plant: plant})
		if err != nil {
			t.Fatal(err)
		}
		var all strings.Builder
		for _, data := range filesUnder(t, out) {
			all.Write(data)
		}
		data := all.String()
		if strings.Contains(data, "SERIAL-0001") || !strings.Contains(data, "PLANTED-9") || len(m) == 0 {
			t.Errorf("the dump holds the machine's serial, or not the planted one, or the manifest is empty (%d)", len(m))
		}
	})
	t.Run("an output that exists is not written over", func(t *testing.T) {
		for _, form := range []fixtures.Form{fixtures.CrawlDir, fixtures.CaptureDir} {
			out := filepath.Join(t.TempDir(), "out")
			if err := os.WriteFile(out, []byte("kept"), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := fixtures.BuildTree(out, form, serialTree(t), fixtures.Tree{Now: at}); err == nil {
				t.Errorf("form %d wrote over an existing output", form)
			}
			if b, _ := os.ReadFile(out); string(b) != "kept" {
				t.Errorf("form %d: the existing output changed", form)
			}
		}
	})
	for name, c := range map[string]struct {
		form fixtures.Form
		now  time.Time
	}{
		"a form a machine's tree is not built as": {fixtures.IPMIDumps, at},
		"no crawl start": {fixtures.CrawlDir, time.Time{}},
	} {
		t.Run(name+" is refused", func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "out")
			if _, err := fixtures.BuildTree(out, c.form, serialTree(t), fixtures.Tree{Now: c.now}); err == nil {
				t.Error("built")
			}
			if _, err := os.Lstat(out); err == nil {
				t.Error("a refused build left its output")
			}
		})
	}
}
