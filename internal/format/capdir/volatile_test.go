// SPDX-License-Identifier: BSD-3-Clause

package capdir_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/marker"
)

// sampleVolatile lists a resource of each form: compared with changes, compared with none, and not
// compared with an answer and without one.
func sampleVolatile() capdir.Volatile {
	return capdir.Volatile{Complete: true, Resources: []capdir.Refetch{
		{URL: "/redfish/v1/Chassis/1/Sensors/T", First: 12, Second: 40, Compared: true, Status: 200,
			Changes: []capdir.Change{{Pointer: "/Reading", Kind: "value"}, {Pointer: "/Status/State", Kind: "value"},
				{Pointer: "/x~1y~0z", Kind: "presence"}},
			Capped: new(false), ETagChanged: new(true), LengthChanged: new(false)},
		{URL: "/redfish/v1/Managers/1", First: 13, Second: 41, Compared: true, Status: 200, Changes: []capdir.Change{},
			Capped: new(false), ETagChanged: new(false), LengthChanged: new(false)},
		{URL: "/redfish/v1/Chassis/1/Power", First: 14, Second: 42, Status: 404, Reason: "status"},
		{URL: "/redfish/v1/Chassis/1/Thermal", First: 15, Second: 45, Status: 0, Reason: "none"},
	}}
}

// sampleVolatileText is sampleVolatile as written.
const sampleVolatileText = `{"complete":true,"resources":[` +
	`{"url":"/redfish/v1/Chassis/1/Sensors/T","first":12,"second":40,"compared":true,"status":200,` +
	`"changes":[{"pointer":"/Reading","kind":"value"},{"pointer":"/Status/State","kind":"value"},` +
	`{"pointer":"/x~1y~0z","kind":"presence"}],"capped":false,"etagChanged":true,"lengthChanged":false},` +
	`{"url":"/redfish/v1/Managers/1","first":13,"second":41,"compared":true,"status":200,"changes":[],` +
	`"capped":false,"etagChanged":false,"lengthChanged":false},` +
	`{"url":"/redfish/v1/Chassis/1/Power","first":14,"second":42,"compared":false,"status":404,"reason":"status"},` +
	`{"url":"/redfish/v1/Chassis/1/Thermal","first":15,"second":45,"compared":false,"status":0,"reason":"none"}]}`

// withVolatile is the sample directory holding text as its volatile.json.
func withVolatile(t *testing.T, text string) string {
	t.Helper()
	dir := writeSample(t)
	if err := os.WriteFile(filepath.Join(dir, "volatile.json"), []byte(text+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestVolatile(t *testing.T) {
	t.Run("T-CAP-230", func(t *testing.T) {
		t.Run("created holding no resource, and read back so", func(t *testing.T) {
			dir := newDir(t)
			if _, err := capdir.Create(dir, marker.Capture, startCapture()); err != nil {
				t.Fatal(err)
			}
			d := opened(t, dir)
			if want := (capdir.Volatile{Resources: []capdir.Refetch{}}); !reflect.DeepEqual(d.Volatile, want) {
				t.Errorf("volatile.json after Create reads %+v (resources nil %v), want no resource",
					d.Volatile, d.Volatile.Resources == nil)
			}
		})

		t.Run("a well-formed file is written and read back equal", func(t *testing.T) {
			dir, w := started(t)
			if err := w.Volatile(sampleVolatile()); err != nil {
				t.Fatalf("Volatile refused the sample: %v", err)
			}
			if err := w.Close(endCapture()); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(filepath.Join(dir, "volatile.json"))
			if err != nil || strings.TrimSpace(string(data)) != sampleVolatileText {
				t.Errorf("volatile.json = %q (%v), want\n%s", data, err, sampleVolatileText)
			}
			if info, err := os.Stat(filepath.Join(dir, "volatile.json")); err != nil || info.Mode().Perm() != 0o600 {
				t.Errorf("volatile.json: %v (%v), want mode 0600", info, err)
			}
			if d := opened(t, dir); !reflect.DeepEqual(d.Volatile, sampleVolatile()) {
				t.Errorf("volatile.json reads back\n%s\nwant\n%s", asJSON(t, d.Volatile), asJSON(t, sampleVolatile()))
			}
		})

		t.Run("refuses a directory with no volatile.json", func(t *testing.T) {
			dir := withVolatile(t, sampleVolatileText)
			if d, err := capdir.Open(dir); err != nil {
				t.Fatalf("the reader refuses the sample: %v", err)
			} else {
				d.Close()
			}
			if err := os.Remove(filepath.Join(dir, "volatile.json")); err != nil {
				t.Fatal(err)
			}
			if d, err := capdir.Open(dir); err == nil {
				d.Close()
				t.Error("Open takes a directory with no volatile.json")
			}
		})

		// Each row spoils the sample one way, as text for the reader and, where a value can say it, as a
		// value for the writer. The sample itself is taken by both in each row, so a refusal is the
		// spoiling's.
		type row struct {
			name, old, new string
			spoil          func(v *capdir.Volatile) // nil when no value can say it
		}
		rows := []row{
			{"an unknown field", `"complete":true`, `"complete":true,"colour":"red"`, nil},
			{"a field in another case", `"complete":true`, `"Complete":true`, nil},
			{"a key given twice", `"complete":true`, `"complete":false,"complete":true`, nil},
			{"a null", `"url":"/redfish/v1/Managers/1"`, `"url":null`, nil},
			{"a second value", `"reason":"none"}]}`, `"reason":"none"}]} {}`, nil},
			{"a missing complete", `"complete":true,`, ``, nil},
			{"reason with compared true", `"compared":true,"status":200,"changes":[]`,
				`"compared":true,"status":200,"reason":"status","changes":[]`,
				func(v *capdir.Volatile) { v.Resources[1].Reason = "status" }},
			{"no reason with compared false", `,"reason":"status"`, ``,
				func(v *capdir.Volatile) { v.Resources[2].Reason = "" }},
			{"changes with compared false", `"reason":"status"`, `"reason":"status","changes":[]`,
				func(v *capdir.Volatile) { v.Resources[2].Changes = []capdir.Change{} }},
			{"a flag with compared false", `"reason":"status"`, `"reason":"status","capped":false`,
				func(v *capdir.Volatile) { v.Resources[2].Capped = new(false) }},
			{"no flags with compared true", `,"capped":false,"etagChanged":false,"lengthChanged":false`, ``,
				func(v *capdir.Volatile) {
					v.Resources[1].Capped, v.Resources[1].ETagChanged, v.Resources[1].LengthChanged = nil, nil, nil
				}},
			{"a kind of size", `"kind":"presence"`, `"kind":"size"`,
				func(v *capdir.Volatile) { v.Resources[0].Changes[2].Kind = "size" }},
			{"a pointer not starting /", `"pointer":"/Reading"`, `"pointer":"Reading"`,
				func(v *capdir.Volatile) { v.Resources[0].Changes[0].Pointer = "Reading" }},
			{"a pointer with ~2", `"pointer":"/x~1y~0z"`, `"pointer":"/x~2y~0z"`,
				func(v *capdir.Volatile) { v.Resources[0].Changes[2].Pointer = "/x~2y~0z" }},
			{"pointers not rising", `"pointer":"/Status/State"`, `"pointer":"/Reading"`,
				func(v *capdir.Volatile) { v.Resources[0].Changes[1].Pointer = "/Reading" }},
			{"second not above first", `"first":12,"second":40`, `"first":40,"second":40`,
				func(v *capdir.Volatile) { v.Resources[0].First = 40 }},
			{"second not rising between entries", `"first":13,"second":41`, `"first":13,"second":40`,
				func(v *capdir.Volatile) { v.Resources[1].Second = 40 }},
			{"first 0", `"first":12`, `"first":0`, func(v *capdir.Volatile) { v.Resources[0].First = 0 }},
			{"reason none with status 503", `"status":0,"reason":"none"`, `"status":503,"reason":"none"`,
				func(v *capdir.Volatile) { v.Resources[3].Status = 503 }},
			{"status 0 with reason status", `"status":404,"reason":"status"`, `"status":0,"reason":"status"`,
				func(v *capdir.Volatile) { v.Resources[2].Status = 0 }},
			{"reason late", `"reason":"status"`, `"reason":"late"`, func(v *capdir.Volatile) { v.Resources[2].Reason = "late" }},
			{"compared true without changes", `"status":200,"changes":[],`, `"status":200,`,
				func(v *capdir.Volatile) { v.Resources[1].Changes = nil }},
			{"changes null", `"changes":[],`, `"changes":null,`, nil},
			{"capped but no etagChanged", `"changes":[],"capped":false,"etagChanged":false,`, `"changes":[],"capped":false,`,
				func(v *capdir.Volatile) { v.Resources[1].ETagChanged = nil }},
			{"etagChanged with compared false", `"reason":"status"`, `"reason":"status","etagChanged":true`,
				func(v *capdir.Volatile) { v.Resources[2].ETagChanged = new(true) }},
			{"lengthChanged with compared false", `"reason":"status"`, `"reason":"status","lengthChanged":false`,
				func(v *capdir.Volatile) { v.Resources[2].LengthChanged = new(false) }},
			{"pointers /b then /a", `{"pointer":"/Reading","kind":"value"},{"pointer":"/Status/State","kind":"value"}`,
				`{"pointer":"/b","kind":"value"},{"pointer":"/a","kind":"value"}`,
				func(v *capdir.Volatile) {
					v.Resources[0].Changes[0].Pointer, v.Resources[0].Changes[1].Pointer = "/b", "/a"
				}},
			{"a pointer a", `"pointer":"/Reading"`, `"pointer":"a"`,
				func(v *capdir.Volatile) { v.Resources[0].Changes[0].Pointer = "a" }},
			{"a pointer ending ~", `"pointer":"/x~1y~0z"`, `"pointer":"/x~1y~0z~"`,
				func(v *capdir.Volatile) { v.Resources[0].Changes[2].Pointer = "/x~1y~0z~" }},
			{"status -1", `"status":404,`, `"status":-1,`, func(v *capdir.Volatile) { v.Resources[2].Status = -1 }},
			{"compared true with status 204", `"compared":true,"status":200,"changes":[]`,
				`"compared":true,"status":204,"changes":[]`, func(v *capdir.Volatile) { v.Resources[1].Status = 204 }},
			{"reason status with status 200", `"status":404,"reason":"status"`, `"status":200,"reason":"status"`,
				func(v *capdir.Volatile) { v.Resources[2].Status = 200 }},
			{"reason parse with status 404", `"status":404,"reason":"status"`, `"status":404,"reason":"parse"`,
				func(v *capdir.Volatile) { v.Resources[2].Reason = "parse" }},
			{"status 99999", `"status":404,`, `"status":99999,`, func(v *capdir.Volatile) { v.Resources[2].Status = 99999 }},
			{"status 7", `"status":404,`, `"status":7,`, func(v *capdir.Volatile) { v.Resources[2].Status = 7 }},
			{"an empty url", `"url":"/redfish/v1/Managers/1"`, `"url":""`, func(v *capdir.Volatile) { v.Resources[1].URL = "" }},
			{"a first falling between entries", `"first":13,`, `"first":11,`,
				func(v *capdir.Volatile) { v.Resources[1].First = 11 }},
			{"a first equal to an earlier second", `"first":15,`, `"first":40,`,
				func(v *capdir.Volatile) { v.Resources[3].First = 40 }},
		}
		// Each takes the sample changed one way that stays within the rules, by the reader and the writer.
		reasonAt200 := func(reason string) func(v *capdir.Volatile) {
			return func(v *capdir.Volatile) { v.Resources[2].Status, v.Resources[2].Reason = 200, reason }
		}
		for name, edit := range map[string]func(v *capdir.Volatile){
			"reason parse with status 200":        reasonAt200("parse"),
			"reason body with status 200":         reasonAt200("body"),
			"status 999":                          func(v *capdir.Volatile) { v.Resources[2].Status = 999 },
			"status 100":                          func(v *capdir.Volatile) { v.Resources[2].Status = 100 },
			"a last first below the first second": func(v *capdir.Volatile) { v.Resources[3].First = 39 },
		} {
			t.Run("takes "+name, func(t *testing.T) {
				dir, w := started(t)
				v := sampleVolatile()
				edit(&v)
				if err := w.Volatile(v); err != nil {
					t.Fatalf("the writer refuses volatile.json with %s: %v", name, err)
				}
				if err := w.Close(endCapture()); err != nil {
					t.Fatal(err)
				}
				if d := opened(t, dir); !reflect.DeepEqual(d.Volatile, v) {
					t.Errorf("volatile.json with %s reads back\n%s", name, asJSON(t, d.Volatile))
				}
			})
		}
		for _, r := range rows {
			t.Run("refuses "+r.name, func(t *testing.T) {
				if d, err := capdir.Open(withVolatile(t, sampleVolatileText)); err != nil {
					t.Fatalf("the reader refuses the sample: %v", err)
				} else {
					d.Close()
				}
				if !strings.Contains(sampleVolatileText, r.old) {
					t.Fatalf("the sample holds no %s", r.old)
				}
				spoilt := withVolatile(t, strings.Replace(sampleVolatileText, r.old, r.new, 1))
				if d, err := capdir.Open(spoilt); err == nil {
					d.Close()
					t.Errorf("the reader takes volatile.json with %s", r.name)
				}
				if r.spoil == nil {
					return
				}
				dir, w := started(t)
				if err := w.Volatile(sampleVolatile()); err != nil {
					t.Fatalf("the writer refuses the sample: %v", err)
				}
				before := filesUnder(t, dir)
				v := sampleVolatile()
				r.spoil(&v)
				if err := w.Volatile(v); err == nil {
					t.Errorf("the writer takes volatile.json with %s", r.name)
				}
				if after := filesUnder(t, dir); !reflect.DeepEqual(after, before) {
					t.Errorf("a refused write changed the directory")
				}
			})
		}
	})
}

func TestOpenSecondPass(t *testing.T) {
	t.Run("a skew is optional, and read back as written", func(t *testing.T) {
		d := opened(t, writeSample(t))
		if d.Capture.Skew == nil || *d.Capture.Skew != (capdir.Skew{MS: -9000, Seq: 1}) || d.Capture.Pass2 != "default" {
			t.Errorf("capture.json skew %v and pass2 %q, want -9000 ms at seq 1 and default", d.Capture.Skew, d.Capture.Pass2)
		}
		dir := writeSample(t)
		if err := spoilFile(dir, "capture.json", `,"skew":{"ms":-9000,"seq":1}`, ``); err != nil {
			t.Fatal(err)
		}
		if d := opened(t, dir); d.Capture.Skew != nil {
			t.Errorf("capture.json without a skew reads %v", d.Capture.Skew)
		}
	})
	for _, mode := range []string{"all", "none"} {
		t.Run("pass2 "+mode, func(t *testing.T) {
			dir := writeSample(t)
			if err := spoilFile(dir, "capture.json", `"pass2":"default"`, `"pass2":"`+mode+`"`); err != nil {
				t.Fatal(err)
			}
			if d := opened(t, dir); d.Capture.Pass2 != mode {
				t.Errorf("pass2 reads %q, want %q", d.Capture.Pass2, mode)
			}
		})
	}
	t.Run("the writer refuses a pass2 it does not know and a skew at seq 0", func(t *testing.T) {
		for _, spoil := range []func(*capdir.Capture){
			func(c *capdir.Capture) { c.Pass2 = "some" },
			func(c *capdir.Capture) { c.Pass2 = "" },
			func(c *capdir.Capture) { c.Skew = &capdir.Skew{MS: 1} },
		} {
			c := startCapture()
			spoil(&c)
			dir := newDir(t)
			if _, err := capdir.Create(dir, marker.Capture, c); err == nil {
				t.Errorf("Create took pass2 %q and skew %v", c.Pass2, c.Skew)
			}
		}
	})
}
