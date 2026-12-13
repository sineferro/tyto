// SPDX-License-Identifier: BSD-3-Clause

package importer_test

import (
	"errors"
	"testing"

	"github.com/sineferro/tyto/ingest/importer"
)

// TestBodiesStrictJSON pins that a capture holding a body that is JSON but that the one strict decode refuses is
// refused, in the importer's fixed words, and that a body that is no JSON at all is kept as it is.
func TestBodiesStrictJSON(t *testing.T) {
	const page = `<html><body>502 Bad Gateway</body></html>`
	for _, c := range []struct {
		name string
		recs []rec
		bad  bool
	}{
		{"a name given twice in a nested member", []rec{native(root+"/Systems", `{"Name":"a","Oem":{"X":{"K":1,"K":2}}}`)}, true},
		{"a name given twice in an array element", []rec{native(root+"/Systems", `{"L":[{"K":1},{"K":1,"K":1}]}`)}, true},
		{"a byte that is not UTF-8 in a string", []rec{native(root+"/Systems", "{\"Name\":\"a\xffb\"}")}, true},
		{"a lone surrogate in a string", []rec{native(root+"/Systems", `{"Name":"a\ud800b"}`)}, true},
		{"a name given twice in a relayed body", []rec{relayed(root+"/Systems/1", `{"A":{"K":1,"K":2}}`)}, true},
		{"a name given twice in a failure", []rec{failed(root+"/Gone", 404, "application/json", `{"E":{"K":1,"K":2}}`)}, true},
		{"a name given twice in a body that is not the answer", []rec{native(root+"/Systems", `[{"K":1,"K":2}]`)}, true},
		{"a body of valid JSON", []rec{native(root+"/Systems",
			`{"Name":"a","Oem":{"X":{"K":1}},"L":[1,"b\ud83d\ude00"]}`)}, false},
		{"names that differ by case", []rec{native(root+"/Systems", `{"Name":"a","name":"b"}`)}, false},
		{"an empty body", []rec{native(root+"/Systems", ``)}, false},
		{"an HTML page", []rec{failed(root+"/Gone", 502, "text/html", page)}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			recs := append([]rec{native(root, `{"@odata.id": "/redfish/v1"}`)}, c.recs...)
			layout := crawlSpec("", markedFamily, recs...)
			_, _, err := importer.ImportRecords(recordsFrom(recs), importer.Options{})
			t.Run("records", func(t *testing.T) {
				if c.bad != errors.Is(err, importer.ErrMalformed) || !c.bad && err != nil {
					t.Errorf("records imported with %v, want malformed %v", err, c.bad)
				}
			})
			t.Run("capture", func(t *testing.T) {
				in := captureDir(t, layout)
				if c.bad {
					refused(t, in, importer.Options{}, importer.ErrMalformed)
					return
				}
				imported(t, in, importer.Options{})
			})
		})
	}
}
