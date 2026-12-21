// SPDX-License-Identifier: BSD-3-Clause

package importer_test

import (
	"errors"
	"testing"

	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/platform/answerer"
)

// TestHeaderForms pins that an answer whose header the response writer could not write as it came is refused at
// import: a name that is no token would frame the served answer beside the real header.
func TestHeaderForms(t *testing.T) {
	answered := func(h answerer.Header) rec {
		r := native(root, serviceRoot)
		r.headers = append(r.headers, h)
		return r
	}
	inRecords := func(t *testing.T, h answerer.Header) error {
		_, _, err := importer.ImportRecords(recordsFrom([]rec{answered(h)}), byMarked())
		return err
	}
	inDir := func(t *testing.T, h answerer.Header) error {
		_, _, err := importer.Import(unmarkedDir(t, crawlSpec("", markedFamily, answered(h))), byMarked())
		return err
	}
	for _, c := range []struct {
		name string
		in   func(*testing.T, answerer.Header) error
		h    answerer.Header
	}{
		{"a space after a name", inDir, answerer.Header{Name: "Transfer-Encoding ", Value: "chunked"}},
		{"a tab after a name", inDir, answerer.Header{Name: "Content-Length\t", Value: "4"}},
		{"a separator in a name", inRecords, answerer.Header{Name: "X(Y)", Value: "v"}},
		{"a control byte in a value", inRecords, answerer.Header{Name: "X-Note", Value: "a\x01b"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if err := c.in(t, c.h); !errors.Is(err, importer.ErrMalformed) {
				t.Errorf("refused with %v, want malformed", err)
			}
		})
	}
	t.Run("a token name and a value with a tab and obs-text", func(t *testing.T) {
		h := answerer.Header{Name: "X-Note!", Value: "a\tb\xe9"}
		for _, in := range []func(*testing.T, answerer.Header) error{inRecords, inDir} {
			if err := in(t, h); err != nil {
				t.Errorf("refused: %v", err)
			}
		}
	})
}
