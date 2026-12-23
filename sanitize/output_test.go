// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/format/capdir"
)

// keptCaptureFields are the string fields of capture.json the sanitizer keeps as they are, each checked by capdir
// against the capture tool's own fixed words on every read, so it can name nothing of the unit. Any other string field
// is swept, the tool, auth and TLS texts included, which nothing checks; a field added to capdir.Capture is held to
// that until it is listed here with its reason.
var keptCaptureFields = map[string]string{
	"Logout":               "ok, failed, timeout or none",
	"Stop":                 "the reason a run stopped, from the tool's vocabulary",
	"Pass2":                "default, all or none",
	"Runs[].Stop":          "the reason a run stopped, from the tool's vocabulary",
	"Runs[].StaleLogout[]": "how an earlier run's session was deleted, from the tool's vocabulary",
}

// filled sets every string of v to a text of its own and makes one element of each slice and map. A kind it does not
// walk but that could hold a string fails the test, so that the walk is not quietly short.
func filled(t testing.TB, v reflect.Value, n *int) {
	t.Helper()
	switch v.Kind() {
	case reflect.String:
		*n++
		v.SetString("sentinel" + strconv.Itoa(*n))
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		filled(t, v.Elem(), n)
	case reflect.Struct:
		if v.Type() == reflect.TypeOf(time.Time{}) {
			return
		}
		for i := range v.NumField() {
			filled(t, v.Field(i), n)
		}
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		filled(t, v.Index(0), n)
	case reflect.Map:
		v.Set(reflect.MakeMap(v.Type()))
		k, e := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
		filled(t, k, n)
		filled(t, e, n)
		v.SetMapIndex(k, e)
	case reflect.Array, reflect.Interface:
		t.Fatalf("capture.json holds a %s, which the walk does not follow: teach it", v.Type())
	}
}

// stringsOf lists the strings v holds, by the place each stands in: a field's name, [] for an element and {key} and
// {value} for a map's.
func stringsOf(v reflect.Value, place string, out map[string]string) {
	switch v.Kind() {
	case reflect.String:
		out[place] = v.String()
	case reflect.Pointer:
		if !v.IsNil() {
			stringsOf(v.Elem(), place, out)
		}
	case reflect.Struct:
		if v.Type() == reflect.TypeOf(time.Time{}) {
			return
		}
		for i := range v.NumField() {
			name := v.Type().Field(i).Name
			if place != "" {
				name = place + "." + name
			}
			stringsOf(v.Field(i), name, out)
		}
	case reflect.Slice:
		for i := range v.Len() {
			stringsOf(v.Index(i), place+"[]", out)
		}
	case reflect.Map:
		for _, k := range v.MapKeys() {
			stringsOf(k, place+"{key}", out)
			stringsOf(v.MapIndex(k), place+"{value}", out)
		}
	case reflect.Array, reflect.Interface:
		panic("capture.json holds a " + v.Type().String() + ", which the walk does not follow")
	}
}

// TestCaptureSweepsEveryString pins that every string field of capture.json is swept or listed as kept, so that a
// field added to it cannot pass through the sanitizer unswept without someone deciding so.
func TestCaptureSweepsEveryString(t *testing.T) {
	var c capdir.Capture
	n := 0
	filled(t, reflect.ValueOf(&c).Elem(), &n)
	was := map[string]string{}
	stringsOf(reflect.ValueOf(c), "", was)
	if len(was) < 20 {
		t.Fatalf("the walk found %d strings in capture.json, want every one", len(was))
	}
	s := &sweeper{}
	for _, v := range was {
		s.add(v, pattern{repl: constant("SWEPT")})
	}
	s.build()
	p := &plan{sw: s, leaf: "swept-leaf"}
	got := map[string]string{}
	stringsOf(reflect.ValueOf(p.capture(c, nil)), "", got)
	for place, v := range was {
		out, kept := got[place]
		_, listed := keptCaptureFields[place]
		switch {
		case !kept:
			t.Errorf("%s: the sweep left no string where %q stood", place, v)
		case out == v && !listed:
			t.Errorf("%s: left as it is and not listed as kept; sweep it, or list it with its reason", place)
		case out != v && listed:
			t.Errorf("%s: listed as kept, though the sweep changes it", place)
		}
	}
	for place := range keptCaptureFields {
		if _, ok := was[place]; !ok {
			t.Errorf("%s: listed as kept, though capture.json has no such string", place)
		}
	}
}

// A distinguished name's types are swept as its values are, so a subject that is no distinguished name, all type,
// keeps no original; the types of one that is come out as they went in.
func TestDNSweepsTypes(t *testing.T) {
	s := &sweeper{}
	s.add("RVSER12345", pattern{repl: constant("SWEPT")})
	s.build()
	p := &plan{sw: s}
	got := p.dn(nil, "subject", "unit RVSER12345")
	if strings.Contains(got, "RVSER12345") || !strings.HasPrefix(got, "unit SWEPT") {
		t.Errorf("a subject that is no distinguished name became %q; want its original swept", got)
	}
	const dn, want = "CN=RVSER12345,O=x+2.5.4.97=y,C=", "CN=SWEPT,O=x+2.5.4.97=y,C="
	if got := p.dn(nil, "subject", dn); got != want {
		t.Errorf("dn(%q) = %q, want %q", dn, got, want)
	}
}
