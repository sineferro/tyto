// SPDX-License-Identifier: BSD-3-Clause

package admitted

import (
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"

	"github.com/sineferro/roost/format/roostdir"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/admission"
)

// ResolvedAs is req resolved against the roost at dir, or else tyto's own test roost, the first of them whose families
// are table; ok is false where neither's are.
func ResolvedAs(t testing.TB, dir string, table profile.Table, req admission.Request) (
	res *admission.Resolved, err error, ok bool) {
	t.Helper()
	for _, dir := range slices.Compact([]string{dir, ""}) {
		res, err := resolvedIn(t, dir, req)
		if err == nil && reflect.DeepEqual(res.Table(), table) {
			return res, nil, true
		}
		if err != nil {
			if fams, ferr := Families(dir); ferr == nil && reflect.DeepEqual(fams, table) {
				return nil, err, true
			}
		}
	}
	return nil, nil, false
}

// LevelIn is how a node moves to another bundle of the platform tree req names, in the roost at dir: admission.To.
func LevelIn(t testing.TB, dir string, req admission.Request) func(bundle string) (*admission.Resolved, error) {
	t.Helper()
	if !own(t, dir) {
		return To(dir, req)
	}
	return admission.To(ownRoost(t), req)
}

// resolvedIn is req resolved against the roost at dir, tyto's own test roost where dir is empty.
func resolvedIn(t testing.TB, dir string, req admission.Request) (*admission.Resolved, error) {
	t.Helper()
	if !own(t, dir) {
		return Resolved(dir, req)
	}
	return admission.Resolve(ownRoost(t), req)
}

func own(t testing.TB, dir string) bool { return dir == "" || filepath.Clean(dir) == machines.Own(t) }

// ownRoost is tyto's own test roost, which no test changes, opened once for the process: its platform trees are read
// once, and its families are read for each start but decoded once.
func ownRoost(t testing.TB) *roostdir.Roost {
	t.Helper()
	r, err := openOwn()
	if err != nil {
		t.Fatal(err)
	}
	return r
}

var openOwn = sync.OnceValues(func() (*roostdir.Roost, error) {
	dir, err := machines.OwnDir()
	if err != nil {
		return nil, err
	}
	return roostdir.Open(dir)
})
