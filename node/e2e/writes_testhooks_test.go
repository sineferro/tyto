// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"strings"
	"testing"

	"github.com/sineferro/roost/testing/machines"
)

// A number that no float holds would be served back in a body that a client cannot decode.
func TestPatchOfANumberBeyondAFloat(t *testing.T) {
	m := machines.Named(t, "relay")
	r := modelServed(t, storedAt(t, m))
	was := r.Fetch(t, "GET", m.System(), "").Body
	want := family(t, m).Writes.Malformed.V
	if got := r.Fetch(t, "PATCH", m.System(), `{"AssetTag":1e999}`); got.Status != want.Status ||
		!strings.Contains(string(got.Body), want.Message) {
		t.Errorf("a PATCH of 1e999 = %d %s, want %d %s", got.Status, got.Body, want.Status, want.Message)
	}
	if got := r.Fetch(t, "GET", m.System(), "").Body; string(got) != string(was) {
		t.Errorf("the refused PATCH leaves %s, want %s", got, was)
	}
}
