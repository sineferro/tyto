// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/sineferro/tyto/controller"
	rf "github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/internal/rfbody"
)

func FuzzRestore(f *testing.F) {
	f.Add(syslog, "/SyslogServer", `"192.0.2.7"`, false, false)
	f.Add(syslog, "/EnableSyslog", `"yes"`, true, false)
	f.Add(syslog, "/EnableSyslog", `tru`, false, true)
	f.Add(syslog, "/EnableSyslog", ``, false, false)
	f.Add(sys1, host, `"h"`, false, true)
	f.Add(sys1, target, `"Pxe"`, false, false)
	f.Add(sys1, "/Id", `"y"`, false, false)
	f.Add(biosPending, "/Attributes/QuietBoot", `"Disabled"`, true, true)
	f.Add(syslog, "/Facility", `[[[[[[[[1]]]]]]]]`, false, false)
	f.Add(syslog, "/Facility", `{"a":1,"a":2}`, false, false)
	f.Add(syslog, "/Facility", `"\ud800"`, false, false)
	f.Add(syslog, "/SyslogTag", `{"x":["\ud83d\ude00"]}`, false, false)
	f.Add(syslog, "/SyslogTag", `[{"x":["\ud83d\ude00"]}]`, false, false)
	f.Add(syslog, "/Facility", `{ }`, false, false)
	f.Fuzz(func(t *testing.T, path, pointer, value string, twice, lock bool) {
		w := writeRig(t, families[0])
		w.wantDone("PATCH before the restore", w.write("PATCH", syslog, `{"SyslogServer":"192.0.2.1"}`))
		before := w.sim.Save()
		k := kept(path, pointer, value)
		d := controller.Durable{Store: []controller.Kept{k}, Lockdown: lock}
		if twice {
			d.Store = append(d.Store, k)
		}
		if err := w.sim.Restore(d); err != nil {
			if !reflect.DeepEqual(w.sim.Save(), before) {
				t.Fatal("a refused restore changed the controller")
			}
			return
		}
		empty := strings.HasPrefix(value, "{") // no place here has a member that may be kept
		if empty {
			d.Store = nil
		}
		if got := w.sim.Save(); !reflect.DeepEqual(got.Store, d.Store) || got.Lockdown != lock {
			t.Fatalf("restored %+v, saved back %+v", d, got)
		}
		served := w.read(path)
		if err := rfbody.VisitScalars(served.Body, 1<<20, func([]byte, byte, rf.Span) error { return nil }); err != nil {
			t.Fatalf("the restored value %q leaves the served body %q unreadable: %v", value, served.Body, err)
		}
		if got, held := valueAt(t, served, pointer); !empty && (!held || !sameJSON(got, value)) {
			t.Fatalf("the restored value %q is served as %s (%v)", value, got, held)
		}
	})
}

// sameJSON says whether a and b are the same JSON value, numbers compared by their text.
func sameJSON(a, b string) bool {
	norm := func(s string) string {
		dec := json.NewDecoder(strings.NewReader(s))
		dec.UseNumber()
		var v any
		if dec.Decode(&v) != nil {
			return "\x00" + s
		}
		out, _ := json.Marshal(v)
		return string(out)
	}
	return norm(a) == norm(b)
}
