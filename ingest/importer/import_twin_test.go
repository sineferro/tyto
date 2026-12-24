// SPDX-License-Identifier: BSD-3-Clause

package importer_test

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/testing/fixtures"
	"github.com/sineferro/tyto/ingest/importer"
)

// answersByPath are a store's resources and failures by path.
func answersByPath(s *importer.Store) map[string]importer.Resource {
	out := map[string]importer.Resource{}
	for _, r := range append(s.Resources(), s.Failures()...) {
		// The capture reads the root once, in the session phase and with a trailing slash.
		key := r.Path
		if key == root+"/" {
			key = root
		}
		out[key] = r
	}
	return out
}

// sameStores holds two stores of one capture alike, in both directions: each answer one keeps the other keeps, with the
// same status, body, controller, merged flag and headers, those named in skip aside. It returns them by path.
func sameStores(t *testing.T, x, y *importer.Store, skip ...string) (a, b map[string]importer.Resource) {
	t.Helper()
	a, b = answersByPath(x), answersByPath(y)
	if len(a) == 0 || len(b) == 0 {
		t.Fatalf("the first imports %d answers, the second %d; want some of each", len(a), len(b))
	}
	for p, r := range a {
		d, ok := b[p]
		switch {
		case !ok:
			t.Errorf("%s: in the first, not in the second", p)
		case r.Status != d.Status || !bytes.Equal(r.Body, d.Body) || r.Merged != d.Merged || r.Controller != d.Controller:
			t.Errorf("%s: status %d, merged %v, %q, %d body bytes in the first; %d, %v, %q and %d in the second", p,
				r.Status, r.Merged, r.Controller, len(r.Body), d.Status, d.Merged, d.Controller, len(d.Body))
		case !slices.Equal(without(r.Headers, skip), without(d.Headers, skip)):
			t.Errorf("%s: headers %q in the first, %q in the second", p, r.Headers, d.Headers)
		}
	}
	for p := range b {
		if _, ok := a[p]; !ok {
			t.Errorf("%s: in the second, not in the first", p)
		}
	}
	return a, b
}

// The fixture builder's records are what its capture directory holds: the two import to the same resources and
// failures, each with the same status, body and headers as they arrived, in both directions.
func TestRecordsTwinOfDirectory(t *testing.T) {
	recs, _, err := fixtures.Records(dmtfDir, 1, when, nil)
	if err != nil {
		t.Fatalf("building the records: %v", err)
	}
	fromRecs, _, err := importer.ImportRecords(recs, byMarked())
	if err != nil {
		t.Fatal(err)
	}
	fromDir, _ := imported(t, twinDir(t), byMarked())
	a, b := sameStores(t, fromRecs, fromDir)
	t.Run("a resource linked only by a data source is in neither", func(t *testing.T) {
		const only = root + "/Chassis/1U/Sensors/CPU1Power"
		if _, ok := a[only]; ok {
			t.Errorf("%s was built into the records", only)
		}
		if _, ok := b[only]; ok {
			t.Errorf("%s was fetched by the capture", only)
		}
	})
	t.Run("a header given twice is two headers", func(t *testing.T) {
		if !slices.ContainsFunc(recs, func(r importer.Record) bool { return repeated(r.Headers) }) {
			t.Error("no record carries a header twice")
		}
	})
}

// without is headers less those named, whatever their case.
func without(headers []importer.Header, names []string) []importer.Header {
	return slices.DeleteFunc(slices.Clone(headers), func(h importer.Header) bool {
		return slices.ContainsFunc(names, func(n string) bool { return strings.EqualFold(n, h.Name) })
	})
}
