// SPDX-License-Identifier: BSD-3-Clause

package capdir_test

import (
	"encoding/json/v2"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/format/capdir"
)

// captureMembers lists the paths of capture.json's members, optional or required, as the json tags give them.
func captureMembers(optional bool) []string {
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
			if (opts == "omitempty" || opts == "omitzero") == optional {
				got = append(got, at+name)
			}
			walk(f.Type, at+name+"/")
		}
	}
	walk(reflect.TypeFor[capdir.Capture](), "")
	slices.Sort(got)
	return got
}

// optionalDefaults is what a reader takes each member capture.json may omit to mean. Every default is the zero value,
// so a reader of any older capture.json sees the same as one that wrote the member empty.
var optionalDefaults = map[string]string{
	"caps/count":        "the collection's first page gave no member count",
	"hostState/changed": "conditional: the host state was not read at both ends, and is given only with both maps",
	"hostState/end":     "conditional: the host state was not read at the end, and then changed is not given either",
	"hostState/start":   "conditional: the host state was not read at the start, and then changed is not given either",
	"limits/maxMembers": "no cap on the members followed, as before the cap was",
	"runs":              "the capture was never resumed",
	"runs/clockBack":    "the clock did not step back between the runs",
	"runs/staleLogout":  "conditional: given by every run of a resumed capture but the first, and absent only from the first",
	"sessions/end":      "the session collection was not read at the end",
	"sessions/start":    "the session collection was not read at the start",
	"skew":              "no answer gave a parseable Date",
	"states":            "the capture was tagged with no named state",
	"unit":              "the capture was tagged with no unit",
}

// A member whose default begins with this is optional only under the condition the default states, so a reader refuses
// a file that omits it alone. Any other optional member must read when it is the only one omitted.
const conditional = "conditional:"

// required is the members every capture.json of capdir.Format must hold. A member added without omitempty or omitzero
// is required, which only a new format may do: bump capdir.Format, add testdata/format<N>/capture.json holding every
// member, and replace this list. The reader takes one format only, so the earlier ones keep no row.
var required = []string{
	"auth", "caps", "caps/collection", "caps/entries", "caps/pages", "end", "exit", "family", "format",
	"guards", "guards/backoff", "guards/errors", "guards/latency", "hostState", "limits",
	"limits/backoffBase_ms", "limits/backoffCap_ms", "limits/errorRun", "limits/healthFails",
	"limits/interval_ms", "limits/latencyFactor", "limits/logEntries", "limits/logPages", "limits/maxBody",
	"limits/maxLinkBytes", "limits/maxLinks", "limits/maxRequests", "limits/maxRuntime_ms",
	"limits/maxUnhealthy_ms", "limits/pass2Changes", "limits/pass2Delay_ms", "limits/probeTimeout_ms",
	"limits/reloginWindow_ms", "limits/retries", "limits/timeout_ms", "logout", "note", "pass2", "platformId",
	"probes", "probes/catalogue", "probes/enabled", "role", "runs/gap_ms", "runs/start", "runs/stop",
	"sessions", "sessions/end/count", "sessions/end/own", "sessions/start/count", "sessions/start/own",
	"skew/ms", "skew/seq", "start", "stop", "target", "tls", "tls/cipher", "tls/issuer", "tls/leafSha256",
	"tls/subject", "tls/version", "tool",
}

// frozen is the capture.json of the current format, written once by hand of the writer's output and never
// regenerated: it holds every member, a resumed capture's included. A change to the reader that it no longer reads
// is a change of format.
func frozen(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "format"+strconv.Itoa(capdir.Format), "capture.json"))
	if err != nil {
		t.Fatalf("no frozen capture.json for format %d: %v", capdir.Format, err)
	}
	return data
}

// reopen replaces the sample's capture.json with data and opens it.
func reopen(t *testing.T, data []byte) (*capdir.Dir, error) {
	t.Helper()
	dir := writeSample(t)
	if err := os.WriteFile(filepath.Join(dir, "capture.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	return capdir.Open(dir)
}

// stripped is the frozen capture.json less the members at paths.
func stripped(t *testing.T, paths ...string) []byte {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(frozen(t), &doc); err != nil {
		t.Fatal(err)
	}
	for _, name := range paths {
		omit(doc, strings.Split(name, "/"))
	}
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestCaptureEvolution(t *testing.T) {
	t.Run("each member that may be omitted has a stated default, and no other has one", func(t *testing.T) {
		if got, want := captureMembers(true), slices.Sorted(maps.Keys(optionalDefaults)); !slices.Equal(got, want) {
			t.Fatalf("optional members\n got  %q\n want %q: state a default for a new one, or make it required in a new format",
				got, want)
		}
		for name, why := range optionalDefaults {
			if why == "" {
				t.Errorf("%s has an empty default", name)
			}
		}
	})

	t.Run("the required members are the current format's", func(t *testing.T) {
		if got := captureMembers(false); !slices.Equal(got, required) {
			t.Fatalf("required members of format %d\n got  %q\n want %q: a required member needs a new capdir.Format",
				capdir.Format, got, required)
		}
	})

	t.Run("the frozen capture.json of the format reads, and loses nothing", func(t *testing.T) {
		d, err := reopen(t, frozen(t))
		if err != nil {
			t.Fatalf("Open = %v, want the frozen file to read", err)
		}
		defer d.Close()
		var want, got any
		if err := json.Unmarshal(frozen(t), &want); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(asJSON(t, d.Capture)), &got); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("read as\n%s\nwant the frozen file's members", asJSON(t, d.Capture))
		}
	})

	t.Run("the frozen file holds every member", func(t *testing.T) {
		var doc map[string]any
		if err := json.Unmarshal(frozen(t), &doc); err != nil {
			t.Fatal(err)
		}
		for _, name := range append(captureMembers(false), captureMembers(true)...) {
			if !has(doc, strings.Split(name, "/")) {
				t.Errorf("the frozen file lacks %s", name)
			}
		}
	})

	for _, name := range captureMembers(true) {
		t.Run("without "+name+" alone", func(t *testing.T) {
			d, err := reopen(t, stripped(t, name))
			if strings.HasPrefix(optionalDefaults[name], conditional) {
				if err == nil {
					d.Close()
					t.Fatalf("Open read a file without %s alone, which its condition forbids", name)
				}
				return
			}
			if err != nil {
				t.Fatalf("Open = %v, want a file without %s to read", err, name)
			}
			defer d.Close()
			if !zeroAt(reflect.ValueOf(d.Capture), strings.Split(name, "/")) {
				t.Errorf("%s reads as %+v, want its default, the zero value", name, d.Capture)
			}
		})
	}

	t.Run("the host state's conditional members go together", func(t *testing.T) {
		d, err := reopen(t, stripped(t, "hostState/start", "hostState/end", "hostState/changed"))
		if err != nil {
			t.Fatalf("Open = %v, want the host state omitted whole to read", err)
		}
		d.Close()
	})

	t.Run("a member that is no member of the format is refused", func(t *testing.T) {
		dir := writeSample(t)
		if err := spoilFile(dir, "capture.json", `"format":1`, `"format":1,"added":0`); err != nil {
			t.Fatal(err)
		}
		if d, err := capdir.Open(dir); err == nil {
			t.Fatalf("Open = %+v, want an error", d)
		}
	})
}

// omit removes the member at path from doc, in each element of an array on the way.
func omit(doc any, path []string) {
	switch v := doc.(type) {
	case map[string]any:
		if len(path) == 1 {
			delete(v, path[0])
			return
		}
		omit(v[path[0]], path[1:])
	case []any:
		for _, e := range v {
			omit(e, path)
		}
	}
}

// has says whether the member at path is in doc, in some element of an array on the way.
func has(doc any, path []string) bool {
	switch v := doc.(type) {
	case map[string]any:
		if len(path) == 1 {
			_, ok := v[path[0]]
			return ok
		}
		return has(v[path[0]], path[1:])
	case []any:
		return slices.ContainsFunc(v, func(e any) bool { return has(e, path) })
	}
	return false
}

// zeroAt says whether the member at path of v is the zero value in every element of a slice on the way.
func zeroAt(v reflect.Value, path []string) bool {
	for v.Kind() == reflect.Pointer && !v.IsNil() {
		v = v.Elem()
	}
	switch v.Kind() {
	case reflect.Slice:
		for i := range v.Len() {
			if !zeroAt(v.Index(i), path) {
				return false
			}
		}
		return true
	case reflect.Struct:
		for f := range v.Type().Fields() {
			if name, _, _ := strings.Cut(f.Tag.Get("json"), ","); name == path[0] {
				if len(path) == 1 {
					return v.FieldByIndex(f.Index).IsZero()
				}
				return zeroAt(v.FieldByIndex(f.Index), path[1:])
			}
		}
	}
	return true
}
