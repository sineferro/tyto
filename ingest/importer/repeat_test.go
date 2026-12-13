// SPDX-License-Identifier: BSD-3-Clause

package importer_test

import (
	"strconv"
	"testing"

	"github.com/sineferro/tyto/ingest/importer"
)

// A record keeps each header as it arrived: one name given twice stays two headers and the answer is flagged, and
// one value that merely reads as joined is one header, not flagged.
func TestRecordHeadersRepeat(t *testing.T) {
	body := `{"a":1}`
	head := func(h ...importer.Header) []importer.Header {
		return append(h, importer.Header{Name: "Content-Length", Value: strconv.Itoa(len(body))})
	}
	for _, c := range []struct {
		name    string
		headers []importer.Header
		count   int
		merged  bool
	}{
		{"a name given twice", head(importer.Header{Name: "Allow", Value: "GET"},
			importer.Header{Name: "Allow", Value: "GET"}), 3, true},
		{"a name given twice in two cases", head(importer.Header{Name: "Allow", Value: "GET"},
			importer.Header{Name: "ALLOW", Value: "PATCH"}), 3, true},
		{"one value that reads as joined", head(importer.Header{Name: "Allow", Value: "GET, GET"}), 2, false},
		{"one value that ends in an empty one", head(importer.Header{Name: "Allow", Value: "GET, "}), 2, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, _, err := importer.ImportRecords([]importer.Record{{Path: root, Status: 200, Headers: c.headers,
				Body: []byte(body)}}, byMarked())
			if err != nil {
				t.Fatal(err)
			}
			r, ok := s.Resource(root)
			if !ok || len(r.Headers) != c.count || r.Merged != c.merged {
				t.Errorf("%d headers, merged %v (found %v), want %d and %v", len(r.Headers), r.Merged, ok, c.count, c.merged)
			}
		})
	}
}
