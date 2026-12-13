// SPDX-License-Identifier: BSD-3-Clause

package importer_test

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sineferro/tyto/ingest/importer"
)

// The records import to what the importer drops and keeps: a session the crawler made is dropped, and a path both forms
// answered is kept in the one the root's links use.
func TestImportRecords(t *testing.T) {
	in := []rec{native(root, `{"Systems":{"@odata.id":"/redfish/v1/Systems/"}}`),
		native(root+"/Systems", `{"a":1}`), native(root+"/Systems/", `{"a":1}`), native(root+"/Chassis", `{}`),
		native(root+"/SessionService/Sessions/1", `{"Id":"1"}`), {root + "/Gone", 404, nil, ``}}
	recs := recordsFrom(in)
	got, _, err := importer.ImportRecords(recs, byMarked())
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Resources()) != 3 || len(got.Failures()) != 1 {
		t.Fatalf("the records import %d resources and %d failures, want 3 and 1", len(got.Resources()), len(got.Failures()))
	}
	if a, ok := got.Alias(root + "/Systems"); !ok || a != root+"/Systems/" || got.Family() != markedFamily {
		t.Errorf("alias of the form dropped = %q, %v, family %q", a, ok, got.Family())
	}
	if _, ok := got.Resource(root + "/SessionService/Sessions/1"); ok {
		t.Error("a session the crawler made was kept")
	}
	slices.Reverse(recs)
	rev, _, err := importer.ImportRecords(recs, byMarked())
	if err != nil || !reflect.DeepEqual(rev.Resources(), got.Resources()) {
		t.Errorf("the records in the other order import as %+v (%v), want the same resources", rev.Resources(), err)
	}
	slices.Reverse(recs)
	if recs[0].Headers == nil {
		t.Error("the import took the headers of the caller's records")
	}
}
