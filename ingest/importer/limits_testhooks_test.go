// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package importer_test

import (
	"testing"

	"github.com/sineferro/tyto/ingest/importer"
)

// A zero field takes DefaultLimits' value, and a negative one admits nothing: one row for each field and each reader.
func TestDefaultLimits(t *testing.T) {
	rows := map[string]bool{"records' body": true, "records": true, "records' headers": true,
		"records' header bytes": true, "records' headers in all": true, "records' answers held": true,
		"a directory's body": true}
	for _, c := range limitCases() {
		if !rows[c.name] {
			continue
		}
		t.Run(c.name, func(t *testing.T) {
			path := c.input(t)
			if s, _, err := c.importing(path, limited(importer.Limits{})); err != nil || s == nil {
				t.Fatalf("under the defaults the input was refused: %v", err)
			}
			lowered := importer.DefaultLimits()
			if c.over.Bytes != 0 {
				lowered.Bytes = c.over.Bytes
			}
			if c.over.Held != 0 {
				lowered.Held = c.over.Held
			}
			for _, f := range []struct {
				to *int
				v  int
			}{{&lowered.Records, c.over.Records}, {&lowered.Body, c.over.Body},
				{&lowered.Headers, c.over.Headers}, {&lowered.Header, c.over.Header},
				{&lowered.AllHeaders, c.over.AllHeaders}, {&lowered.Entries, c.over.Entries}} {
				if f.v != 0 {
					*f.to = f.v
				}
			}
			restore := importer.LowerDefaults(lowered)
			checkRefusal(t, path, importer.ErrLimit)(c.importing(path, limited(importer.Limits{})))
			restore()
			negative := c.over
			for _, f := range []*int{&negative.Records, &negative.Body, &negative.Headers, &negative.Header,
				&negative.AllHeaders, &negative.Entries} {
				if *f != 0 {
					*f = -1
				}
			}
			if negative.Bytes != 0 {
				negative.Bytes = -1
			}
			if negative.Held != 0 {
				negative.Held = -1
			}
			checkRefusal(t, path, importer.ErrLimit)(c.importing(path, limited(negative)))
		})
	}
}
