// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package importer_test

import (
	"bytes"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/redfish"
)

// TestRecordedBytesUnderTheImporters is the byte twin of TestRecordedCapsUnderTheImporters, under a lowered cap of
// the importer's own.
func TestRecordedBytesUnderTheImporters(t *testing.T) {
	cost := func(pointer, raw string) int64 {
		return int64(len(pointer) + len(raw) + len(redfish.ParseRef(raw).Key))
	}
	room := cost("/@odata.id", "/redfish/v1") + cost("/L/@odata.id", "/redfish/v1/Systems/")
	for _, c := range []struct {
		name string
		own  int64
		ok   bool
	}{{"bytes at the importer's cap", room, true}, {"one past it", room - 1, false}} {
		t.Run(c.name, func(t *testing.T) {
			defer importer.LowerRootCaps(capture.DefaultMaxLinks, c.own)()
			s := pairedRoot(capdir.Limits{MaxLinks: math.MaxInt, MaxLinkBytes: math.MaxInt64})
			s2, _, err := importer.Import(unmarkedDir(t, s), importer.Options{})
			if c.ok != (err == nil) || !c.ok && !errors.Is(err, importer.ErrLimit) {
				t.Fatalf("Import = %v, %v; want it read %v", s2 != nil, err, c.ok)
			}
		})
	}
}

// TestLinksOverTheBound pins that a directory whose links.jsonl holds more lines than the capture tool writes is
// refused by the import, as sanitize refuses it, and one at the bound is read. The bound is lowered here; TestDirBounds
// holds the import to the tool's own.
func TestLinksOverTheBound(t *testing.T) {
	const bound = 64
	defer importer.LowerLinks(bound)()
	line := `{"from":"/redfish/v1","pointer":"/a","raw":"/b","key":"/b","action":"fetched"}` + "\n"
	for _, c := range []struct {
		name  string
		lines int
		ok    bool
	}{{"at the bound", bound, true}, {"one line past it", bound + 1, false}} {
		t.Run(c.name, func(t *testing.T) {
			dir := captureDir(t, pairedRoot(capdir.Limits{}))
			have, err := os.ReadFile(filepath.Join(dir, "links.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			appendTo(t, dir, "links.jsonl", strings.Repeat(line, c.lines-bytes.Count(have, []byte("\n"))))
			s, _, err := importer.Import(dir, importer.Options{})
			if c.ok != (err == nil) || !c.ok && (!errors.Is(err, importer.ErrLimit) || s != nil) {
				t.Errorf("a directory of %d links = %v, %v; want it read %v", c.lines, s != nil, err, c.ok)
			}
		})
	}
}
