// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/libhootl/redfish"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
)

const protocolsAt = "/redfish/v1/Managers/1/Protocols"

// nestedBody holds an object in an object, one that no data classes, an array of objects, and nulls.
const nestedBody = `{"HostName":"bmc","Alias":null,"Oem":{"Vendor":{"Mode":1}},"NTP":{"On":true,"Port":123,` +
	`"Auth":{"Mode":"None","Key":"a"},"Servers":["a"]},"Addresses":[{"Address":"192.0.2.1","Origin":"Static"}],` +
	`"Boot":{"Next":null,"Mode":"UEFI"}}`

// echoing carries bound writes to the machine and shows the last value that it gave of each.
type echoing struct{ acting }

func (e echoing) Shown(path string, _ []byte, _ machine.Instant) []controller.Property {
	var out []controller.Property
	for _, c := range e.called() {
		for _, p := range c.props {
			out = slices.DeleteFunc(out, func(o controller.Property) bool { return o.Pointer == p.Pointer })
			if c.path == path {
				out = append(out, p)
			}
		}
	}
	return out
}

// nestedRig is a controller that has the machine hold what is inside Boot, and stores each other top member of nestedBody but
// Oem, as of a resource kept whole, a member that the capture lacks, and most of what is inside NTP.
func nestedRig(t *testing.T) *wrig {
	t.Helper()
	tree := writeTree()
	tree[protocolsAt] = allowing("GET, PATCH", nestedBody)
	binder := &recBinder{}
	writes := writesWith(formsA, nil)
	writes.Behaviour = echoing{acting{binder}}
	writes.Properties = map[controller.Place]controller.WriteRule{
		{Path: protocolsAt, Pointer: "/Boot/Next"}: {Class: controller.WriteBound},
		{Path: protocolsAt, Pointer: "/Boot/Mode"}: {Class: controller.WriteBound}}
	for _, p := range []string{"/HostName", "/Alias", "/Added", "/NTP", "/NTP/On", "/NTP/Auth", "/NTP/Auth/Mode", "/NTP/Auth/Key",
		"/NTP/Servers", "/Addresses"} {
		writes.Properties[controller.Place{Path: protocolsAt, Pointer: p}] = controller.WriteRule{Class: controller.WriteStored}
	}
	w := writeRigOn(t, families[0], tree, controller.WithWrites(writes))
	w.binder = binder
	return w
}

// A PATCH of an object is one of its members: an object without any asks for nothing, and hides nothing that is written later.
func TestPatchMerges(t *testing.T) {
	type pairs = []string
	for _, c := range []struct {
		name, body string
		want       pairs // what reads otherwise than captured, nil where the PATCH is done and changes nothing
	}{
		{"an object without a member", `{"NTP":{}}`, nil},
		{"one in an object", `{"NTP":{"Auth":{ }}}`, nil},
		{"one that no data classes", `{"Oem":{"Vendor":{}}}`, nil},
		{"one over a null", `{"Alias":{}}`, nil},
		{"one where the capture holds nothing", `{"Added":{}}`, nil},
		{"one over a null that the machine holds", `{"Boot":{"Next":{}}}`, nil},
		{"one over such a null beside a member", `{"Boot":{"Next":{},"Mode":"Legacy"}}`, pairs{"/Boot/Mode", `"Legacy"`}},
		{"one beside a member", `{"NTP":{},"Oem":{},"HostName":"x"}`, pairs{"/HostName", `"x"`}},
		{"one beside a member in an object", `{"NTP":{"Auth":{},"On":false}}`, pairs{"/NTP/On", `false`}},
		{"one over a null beside a member", `{"Alias":{},"NTP":{"On":false}}`, pairs{"/NTP/On", `false`}},
		{"members at each depth", `{"NTP":{"On":false,"Auth":{"Mode":"MD5"}}}`,
			pairs{"/NTP/On", `false`, "/NTP/Auth/Mode", `"MD5"`}},
		{"an array, which is whole", `{"Addresses":[{"Address":"192.0.2.2"}]}`, pairs{"/Addresses", `[{"Address":"192.0.2.2"}]`}},
		{"an array of an empty object", `{"Addresses":[{}]}`, pairs{"/Addresses", `[{}]`}},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := nestedRig(t)
			w.wantDone(c.name, w.write("PATCH", protocolsAt, c.body))
			w.wantUnmodelled(c.name)
			if c.want == nil {
				w.wantNoCommand(c.name)
				w.wantStore(c.name)
			}
			changed := func(what string, w *wrig, want pairs) {
				t.Helper()
				if got := string(w.read(protocolsAt).Body); !sameJSON(got, nestedWith(t, want...)) {
					t.Errorf("%s: the resource is %s, want the captured one with %s", what, got, want)
				}
			}
			changed(c.name, w, c.want)
			w.wantDone("a member then", w.write("PATCH", protocolsAt, `{"NTP":{"Auth":{"Key":"later"}}}`))
			changed("with a member written later", w, append(c.want, "/NTP/Auth/Key", `"later"`))
		})
	}
}

// nestedWith is nestedBody with the value after each pointer of pairs at its place.
func nestedWith(t *testing.T, pairs ...string) string {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal([]byte(nestedBody), &body); err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(pairs); i += 2 {
		in, path := body, strings.Split(pairs[i], "/")[1:]
		for _, key := range path[:len(path)-1] {
			in = in[key].(map[string]any)
		}
		in[path[len(path)-1]] = json.RawMessage(pairs[i+1])
	}
	out, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// An object is refused where the capture has something that is none, or nothing that a write may set, and so is what is no object
// where it has one.
func TestPatchMergesRefused(t *testing.T) {
	w := nestedRig(t)
	wrong, not := formsA.TypeError, formsA.NotWritable
	w.wantRefusal("over an array", w.write("PATCH", protocolsAt, `{"NTP":{"Servers":{}}}`), wrong, "{}", "NTP/Servers")
	w.wantRefusal("a null over an object", w.write("PATCH", protocolsAt, `{"NTP":null}`), wrong, "null", "NTP")
	w.wantRefusal("an array over an object", w.write("PATCH", protocolsAt, `{"NTP":{"Auth":[]}}`), wrong, "[]", "NTP/Auth")
	w.wantRefusal("at no place", w.write("PATCH", protocolsAt, `{"HostName":"x","Other":{}}`), not, "Other")
	w.wantRefusal("with a member over a null", w.write("PATCH", protocolsAt, `{"Alias":{"A":1}}`), not, "Alias/A")
	w.wantRefusal("with a member over a text", w.write("PATCH", protocolsAt, `{"HostName":{"A":1}}`), not, "HostName/A")
	w.wantRefusal("with a member that may not be set", w.write("PATCH", protocolsAt, `{"NTP":{"On":false,"Port":1}}`), not,
		"NTP/Port")
	w.wantRefusal("of an annotation in an object", w.write("PATCH", protocolsAt, `{"NTP":{"@odata.id":"x"}}`), formsA.Malformed)
	w.sim.Lockdown(true)
	w.wantRefusal("of no member in lockdown", w.write("PATCH", protocolsAt, `{"NTP":{}}`), formsA.Lockdown)
	w.sim.Lockdown(false)
	if got := string(w.read(protocolsAt).Body); got != nestedBody {
		t.Errorf("after the refusals the resource is %s", got)
	}
}

// listRig is a controller that keeps the servers of nestedBody, held as captured, as a list of texts, and whether NTP is on.
func listRig(t *testing.T, held string) *wrig {
	t.Helper()
	tree := writeTree()
	tree[protocolsAt] = allowing("GET, PATCH", strings.Replace(nestedBody, `"Servers":["a"]`, `"Servers":`+held, 1))
	writes := writesWith(formsA, nil)
	writes.Properties = map[controller.Place]controller.WriteRule{
		{Path: protocolsAt, Pointer: "/NTP/On"}:      {Class: controller.WriteStored},
		{Path: protocolsAt, Pointer: "/NTP/Servers"}: {Class: controller.WriteStored, Strings: true}}
	return writeRigOn(t, families[0], tree, controller.WithWrites(writes))
}

// A list of texts is replaced whole, a null in it an element taken away, whether a PATCH or a snapshot gives it. A snapshot holds
// it, and a factory default takes it back to the captured one.
func TestPatchTexts(t *testing.T) {
	const captured = `["a","b",null]`
	servers := func(what string, w *wrig, want string) {
		t.Helper()
		if v, _ := valueAt(t, w.read(protocolsAt), "/NTP/Servers"); !sameJSON(v, want) {
			t.Errorf("%s: the servers are %s, want %s", what, v, want)
		}
	}
	for _, c := range []struct{ name, value, want string }{
		{"fewer", `["192.0.2.1"]`, `["192.0.2.1"]`},
		{"more", `["c","d","e","f"]`, `["c","d","e","f"]`},
		{"none", `[]`, `[]`},
		{"an empty text", `["","c"]`, `["","c"]`},
		{"nulls among them", `[null, "c", null, "<d>", null]`, `["c","<d>"]`},
		{"nulls alone", `[null,null]`, `[]`},
	} {
		w := listRig(t, captured)
		w.wantDone(c.name, w.write("PATCH", protocolsAt, `{"NTP":{"On":false,"Servers":`+c.value+`}}`))
		servers(c.name, w, c.want)
		w.wantStore(c.name, kept(protocolsAt, "/NTP/On", `false`), kept(protocolsAt, "/NTP/Servers", c.want))
		next := listRig(t, captured)
		testkit.Must(t, next.sim.Restore(w.sim.Save()))
		servers(c.name+", restored", next, c.want)
		next = listRig(t, captured)
		testkit.Must(t, next.sim.Restore(controller.Durable{Store: []controller.StoredValue{
			kept(protocolsAt, "/NTP/Servers", c.value)}}))
		servers(c.name+", restored as given", next, c.want)
		w.sim.FactoryDefault()
		w.after(bootPause)
		servers(c.name+", after a factory default", w, captured)
	}
	w := listRig(t, captured)
	for _, bad := range []string{`"c"`, `null`, `{}`, `["c",1]`, `[true]`, `[{}]`, `[["c"]]`} {
		w.wantRefusal(bad, w.write("PATCH", protocolsAt, `{"NTP":{"On":false,"Servers":`+bad+`}}`), formsA.TypeError,
			strings.Trim(bad, `"`), "NTP/Servers")
		wantDurable(t, w.sim.Restore(controller.Durable{Store: []controller.StoredValue{kept(protocolsAt, "/NTP/Servers", bad)}}),
			"a restore of %s", bad)
	}
	long := `["` + strings.Join(slices.Repeat([]string{strings.Repeat("c", 500)}, 9), `","`) + `"]`
	w.wantRefusal("texts of more bytes in all than a value may be", w.write("PATCH", protocolsAt, `{"NTP":{"Servers":`+long+`}}`),
		formsA.Format, long[:256], "NTP/Servers")
	w.wantStore("the refusals")
}

// A store that an earlier version kept has an object whole where a client gave one without a member. It is taken as its members,
// so that those kept beside it show.
func TestRestoreObjects(t *testing.T) {
	const at = protocolsAt
	for _, c := range []struct {
		name  string
		store []controller.StoredValue
		want  []string // what reads otherwise than captured, nil where the store is refused
	}{
		{"an object and a member kept after it", []controller.StoredValue{kept(at, "/NTP", `{}`), kept(at, "/NTP/On", `false`)},
			[]string{"/NTP/On", `false`}},
		{"a member kept before an object",
			[]controller.StoredValue{kept(at, "/NTP/Auth/Mode", `"MD5"`), kept(at, "/NTP/Auth", `{ }`)},
			[]string{"/NTP/Auth/Mode", `"MD5"`}},
		{"objects over a null and over nothing", []controller.StoredValue{kept(at, "/Alias", `{}`), kept(at, "/Added", `{}`)},
			[]string{}},
		{"an object with members", []controller.StoredValue{kept(at, "/NTP", `{"On":false,"Auth":{"Mode":"MD5","Key":"b"}}`)},
			[]string{"/NTP/On", `false`, "/NTP/Auth/Mode", `"MD5"`, "/NTP/Auth/Key", `"b"`}},
		{"a member that may not be set", []controller.StoredValue{kept(at, "/NTP", `{"Port":1}`)}, nil},
		{"a member of another type", []controller.StoredValue{kept(at, "/NTP", `{"On":1}`)}, nil},
		{"a member twice", []controller.StoredValue{kept(at, "/NTP", `{"On":true}`), kept(at, "/NTP/On", `false`)}, nil},
		{"an object without a member twice", []controller.StoredValue{kept(at, "/NTP", `{}`), kept(at, "/NTP", `{}`)}, nil},
		{"an object where none may be set", []controller.StoredValue{kept(at, "/Oem", `{}`)}, nil},
		{"an object over a text", []controller.StoredValue{kept(at, "/HostName", `{}`)}, nil},
	} {
		w := nestedRig(t)
		err := w.sim.Restore(controller.Durable{Store: c.store})
		if c.want == nil {
			wantDurable(t, err, "%s", c.name)
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if got := string(w.read(at).Body); !sameJSON(got, nestedWith(t, c.want...)) {
			t.Errorf("%s: the resource is %s, want the captured one with %s", c.name, got, c.want)
		}
		if got := len(w.sim.Save().Store); got != len(c.want)/2 {
			t.Errorf("%s: the store holds %d values, want %d", c.name, got, len(c.want)/2)
		}
	}
}

// FuzzPatchMerges holds that a PATCH of objects, and a second over it, does what the PATCHes of its members do one by one, that
// each member then reads as written, that one is refused only for a member that is refused alone, and that a restore of what is
// kept reads alike.
func FuzzPatchMerges(f *testing.F) {
	members := []string{`"HostName":"x"`, `"Alias":{}`, `"Oem":{"Vendor":{}}`, `"NTP":{}`, `"NTP":{"On":false,"Auth":{}}`,
		`"NTP":{"Auth":{"Mode":"MD5","Key":"b"},"Servers":[]}`, `"Addresses":[{}]`, `"Added":{"A":{}}`, `"HostName":{}`,
		`"Boot":{"Next":{},"Mode":"Legacy"}`, `"Boot":{"Next":"Pxe"}`, `"NTP":{"@odata.id":"x"}`, `"x@y":{"Port":1}`}
	for _, a := range members {
		for _, b := range members {
			f.Add("{"+a+","+b+"}", "{"+b+"}")
			f.Add("{"+a+"}", "{"+b+"}")
		}
	}
	f.Fuzz(func(t *testing.T, first, second string) {
		whole, parts := nestedRig(t), nestedRig(t)
		for _, body := range []string{first, second} {
			if _, ok := redfish.ReadPatch([]byte(body)); !ok || body == "" {
				continue
			}
			was, leaves := string(whole.read(protocolsAt).Body), leavesOf(t, "", body)
			taken := func(w *wrig, body string) bool {
				return w.write("PATCH", protocolsAt, body).Status == formsA.Done.V.Status
			}
			if !taken(whole, body) {
				if got := string(whole.read(protocolsAt).Body); got != was {
					t.Fatalf("the refused PATCH %s leaves %s, want %s", body, got, was)
				}
				alone := nestedRig(t)
				if len(leaves) > 0 && !slices.ContainsFunc(leaves, func(l leaf) bool { return !taken(alone, l.alone) }) {
					t.Fatalf("the PATCH %s is refused, and none of its members alone", body)
				}
				continue
			}
			if len(leaves) == 0 {
				t.Fatalf("the PATCH %s, which names no property, is taken", body)
			}
			for _, l := range leaves {
				was := string(parts.read(protocolsAt).Body)
				done := taken(parts, l.alone)
				now := parts.read(protocolsAt)
				if l.value == "" {
					if !done || string(now.Body) != was {
						t.Fatalf("the PATCH %s of no member is taken %v and leaves %s, want %s", l.alone, done, now.Body, was)
					}
					continue
				}
				if v, held := valueAt(t, now, l.pointer); !done || !held || !sameJSON(v, l.value) {
					t.Fatalf("the PATCH %s, of %s, is taken %v and reads %s", l.alone, body, done, v)
				}
			}
			if got, want := string(whole.read(protocolsAt).Body), string(parts.read(protocolsAt).Body); !sameJSON(got, want) {
				t.Fatalf("the PATCH %s leaves %s, and its members one by one %s", body, got, want)
			}
		}
		next, want := nestedRig(t), string(whole.read(protocolsAt).Body)
		next.binder.calls = whole.binder.called() // what the machine holds is in no snapshot of the controller
		if err := next.sim.Restore(whole.sim.Save()); err != nil || string(next.read(protocolsAt).Body) != want {
			t.Fatalf("restored after %s and %s (%v): %s, want %s", first, second, err, next.read(protocolsAt).Body, want)
		}
	})
}

// leaf is a member that a body sets: its pointer, its value, "" for an object without a member, and the body that sets it alone.
type leaf struct{ pointer, value, alone string }

// leavesOf are the members that the object body sets, at pointer, by a walk of this test's own.
func leavesOf(t *testing.T, pointer, body string) []leaf {
	t.Helper()
	var members map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &members); err != nil {
		t.Fatal(err)
	}
	if len(members) == 0 && pointer != "" {
		return []leaf{{pointer: pointer, alone: "{}"}}
	}
	var out []leaf
	for key, v := range members {
		if strings.Contains(key, "@odata.") || strings.Contains(key, "@Redfish.") {
			continue // an annotation sets nothing
		}
		at, value := pointer+"/"+strings.NewReplacer("~", "~0", "/", "~1").Replace(key), strings.TrimSpace(string(v))
		in := []leaf{{at, value, value}}
		if value[0] == '{' {
			in = leavesOf(t, at, value)
		}
		name, _ := json.Marshal(key)
		for _, l := range in {
			l.alone = "{" + string(name) + ":" + l.alone + "}"
			out = append(out, l)
		}
	}
	return out
}
