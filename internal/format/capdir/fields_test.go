// SPDX-License-Identifier: BSD-3-Clause

package capdir_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/capture/journal"
	"github.com/sineferro/tyto/internal/format/capdir"
)

// Which fields a reader may find missing is the format: a field made optional, or a new one left required, changes what a
// capture directory may omit, so the optional ones are listed here whole.
func TestOptionalFields(t *testing.T) {
	var got []string
	var walk func(typ reflect.Type, at string)
	walk = func(typ reflect.Type, at string) {
		for typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Slice {
			typ = typ.Elem()
		}
		if typ.Kind() != reflect.Struct || typ == reflect.TypeFor[time.Time]() {
			return
		}
		for f := range typ.Fields() {
			name, opts, _ := strings.Cut(f.Tag.Get("json"), ",")
			if opts == "omitempty" || opts == "omitzero" {
				got = append(got, at+"/"+name)
			}
			walk(f.Type, at+"/"+name)
		}
	}
	for _, root := range []struct {
		name string
		typ  reflect.Type
	}{
		{"capture", reflect.TypeFor[capdir.Capture]()}, {"journal", reflect.TypeFor[journal.Journal]()},
		{"request", reflect.TypeFor[capdir.Request]()}, {"link", reflect.TypeFor[capdir.Link]()},
		{"probe", reflect.TypeFor[capdir.Probe]()}, {"volatile", reflect.TypeFor[capdir.Volatile]()},
	} {
		walk(root.typ, root.name)
	}
	slices.Sort(got)
	want := []string{
		"capture/caps/count",
		"capture/hostState/changed",
		"capture/hostState/end",
		"capture/hostState/start",
		"capture/limits/maxMembers",
		"capture/runs",
		"capture/runs/clockBack",
		"capture/runs/staleLogout",
		"capture/sessions/end",
		"capture/sessions/start",
		"capture/skew",
		"capture/states",
		"capture/unit",
		"journal/hiddenSessions",
		"journal/runs/clockBack",
		"journal/runs/staleLogout",
		"journal/scrubSalt",
		"journal/secrets",
		"journal/secretsDropped",
		"journal/skew",
		"journal/tls",
		"link/rule",
		"probe/seq",
		"request/body",
		"request/body/coding",
		"request/error",
		"request/rawHeaders",
		"request/rawReason",
		"request/resent",
		"volatile/resources/capped",
		"volatile/resources/changes",
		"volatile/resources/etagChanged",
		"volatile/resources/lengthChanged",
		"volatile/resources/reason",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("optional fields\n got  %q\n want %q", got, want)
	}
}
