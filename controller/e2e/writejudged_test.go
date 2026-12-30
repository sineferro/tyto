// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/machinetest"
)

func TestResetTakesPostOnly(t *testing.T) {
	forFamilies(t, func(f family, w *wrig) {
		for _, m := range []string{"PATCH", "PUT", "DELETE"} {
			wantStatus(t, w.write(m, reset1, resetBody("ForceOff")), http.StatusMethodNotAllowed, "%s: %s of a reset", f.name, m)
		}
		w.wantNoCommand("a reset by any method but POST")
		w.sim.Lockdown(true)
		w.wantRefusal("PATCH of a reset in lockdown", w.write("PATCH", reset1, resetBody("ForceOff")), f.forms.Lockdown)
		w.wantNoCommand("a PATCH of a reset in lockdown")
	})
}

// assetPin pins the first system's asset tag.
type assetPin struct{}

func (assetPin) Over(path string, body []byte) ([]byte, []string) {
	if path != sys1 {
		return body, nil
	}
	return []byte(strings.Replace(string(body), `"AssetTag":""`, `"AssetTag":"pinned"`, 1)), []string{tag}
}

func (assetPin) Write(string, []controller.Property) bool { return false }

func TestStoreUnderPin(t *testing.T) {
	w := writeRig(t, families[0], controller.WithPins(assetPin{}, false))
	w.wantDone("PATCH of a pinned stored property", w.write("PATCH", sys1, `{"AssetTag":"stored"}`))
	w.wantStore("the PATCH under the pin", kept(sys1, tag, `"stored"`))
	a := w.read(sys1)
	if v, _ := valueAt(t, a, tag); v != `"pinned"` || !a.Pinned {
		t.Errorf("the pinned asset tag reads %s, marked %v; want the pin's value, marked", v, a.Pinned)
	}
	w.wantDone("PATCH of a resource with no pin", w.write("PATCH", syslog, `{"SyslogServer":"192.0.2.7"}`))
	a = w.read(syslog)
	if v, _ := valueAt(t, a, "/SyslogServer"); v != `"192.0.2.7"` || a.Pinned {
		t.Errorf("an unpinned stored value reads %s, marked %v; want the stored value, unmarked", v, a.Pinned)
	}
}

// facilityPin pins a member in the Syslog facility, an array that the store holds whole.
type facilityPin struct{}

func (facilityPin) Over(path string, body []byte) ([]byte, []string) {
	if path != syslog {
		return body, nil
	}
	return []byte(strings.Replace(string(body), `"Facility":[{"Level":1}]`, `"Facility":[{"Level":7}]`, 1)),
		[]string{"/Facility/0/Level"}
}

func (facilityPin) Write(string, []controller.Property) bool { return false }

func TestStoreAbovePin(t *testing.T) {
	tree := writeTree()
	res := tree[syslog]
	res.Body = []byte(strings.Replace(string(res.Body), `"Facility":null`, `"Facility":[{"Level":1}]`, 1))
	tree[syslog] = res
	w := writeRigOn(t, families[0], tree, controller.WithPins(facilityPin{}, false))
	w.wantDone("PATCH of an array holding a pinned member", w.write("PATCH", syslog,
		`{"Facility":[{"Level":3}],"SyslogServer":"192.0.2.7"}`))
	a := w.read(syslog)
	if v, _ := valueAt(t, a, "/Facility"); v != `[{"Level":7}]` || !a.Pinned {
		t.Errorf("the pinned member reads %s, marked %v; want the pin's 7, marked", v, a.Pinned)
	}
	if v, _ := valueAt(t, a, "/SyslogServer"); v != `"192.0.2.7"` {
		t.Errorf("a stored value beside the pin reads %s, want the stored one", v)
	}
}

// attributesPin pins the BIOS settings' attributes whole.
type attributesPin struct{}

func (attributesPin) Over(path string, body []byte) ([]byte, []string) {
	if path != biosPending {
		return body, nil
	}
	return []byte(`{"@odata.id":"` + biosPending + `","Attributes":{"QuietBoot":"pinned"}}`), []string{"/Attributes"}
}

func (attributesPin) Write(string, []controller.Property) bool { return false }

func TestStoreBelowPin(t *testing.T) {
	w := writeRig(t, families[0], controller.WithPins(attributesPin{}, false))
	w.wantDone("PATCH of a property under a pinned object", w.write("PATCH", biosPending, `{"Attributes":{"QuietBoot":"x"}}`))
	a := w.read(biosPending)
	if v, _ := valueAt(t, a, "/Attributes/QuietBoot"); v != `"pinned"` || !a.Pinned {
		t.Errorf("a stored value under a pinned object reads %s, marked %v; want the pin's, marked", v, a.Pinned)
	}
}

func TestStoredAdditions(t *testing.T) {
	for _, c := range []struct{ what, path, captured, patch, want string }{
		{"two members a body lacks", syslog, `{"EnableSyslog":false}`, `{"SyslogServer":"a","SyslogTag":"b"}`,
			`{"EnableSyslog":false,"SyslogServer":"a","SyslogTag":"b"}`},
		{"two members an empty body lacks", syslog, ` {} `, `{"SyslogServer":"a","SyslogTag":"b"}`,
			` {"SyslogServer":"a","SyslogTag":"b"} `},
		{"two members an empty nested object lacks", biosPending, `{"Attributes":{ }}`,
			`{"Attributes":{"QuietBoot":"x","Banner":"y"}}`, `{"Attributes":{ "QuietBoot":"x","Banner":"y"}}`},
	} {
		tree := writeTree()
		tree[c.path] = allowing("GET, PATCH", c.captured)
		w := writeRigOn(t, families[0], tree)
		w.wantDone(c.what, w.write("PATCH", c.path, c.patch))
		if got := string(w.read(c.path).Body); got != c.want {
			t.Errorf("%s: the body served is %s, want %s", c.what, got, c.want)
		}
	}
}

func TestStoredOverlap(t *testing.T) {
	tree := writeTree()
	tree[syslog] = allowing("GET, PATCH", `{"Facility":[{"Level":1}],"SyslogServer":""}`)
	ws := writesWith(formsA, &recBinder{})
	ws.Properties = map[controller.Place]controller.WriteRule{
		{Path: syslog, Pointer: "/Facility"}:         {Class: controller.WriteStored},
		{Path: syslog, Pointer: "/Facility/0/Level"}: {Class: controller.WriteStored},
		{Path: syslog, Pointer: "/Facility/0/Unit"}:  {Class: controller.WriteStored},
	}
	w := writeRigOn(t, families[0], tree, controller.WithWrites(ws))
	state := controller.Durable{Store: []controller.StoredValue{kept(syslog, "/Facility", `[{"Level":3}]`),
		kept(syslog, "/Facility/0/Level", `5`), kept(syslog, "/Facility/0/Unit", `"u"`)}}
	if err := w.sim.Restore(state); err != nil {
		t.Fatal(err)
	}
	if got, want := string(w.read(syslog).Body), `{"Facility":[{"Level":3}],"SyslogServer":""}`; got != want {
		t.Errorf("places within a stored array are served as %s, want the array's value alone, %s", got, want)
	}
}

func TestRestoreOfFailure(t *testing.T) {
	const failed = "/redfish/v1/Managers/1/Oem/Vendor/Failed"
	tree := writeTree()
	tree[failed] = controller.Resource{Status: 500, Header: []wire.Header{{Name: "Allow", Value: "GET, PATCH"}},
		Body: []byte(`{"A":1}`)}
	ws := writesWith(formsA, &recBinder{})
	ws.Properties = map[controller.Place]controller.WriteRule{{Path: failed, Pointer: "/A"}: {Class: controller.WriteStored},
		{Path: syslog, Pointer: "/SyslogServer"}: {Class: controller.WriteStored}}
	w := writeRigOn(t, families[0], tree, controller.WithWrites(ws))
	if err := w.sim.Restore(controller.Durable{Store: []controller.StoredValue{kept(failed, "/A", `2`)}}); !errors.Is(err,
		controller.ErrDurable) {
		t.Errorf("restore at a place captured as a failure = %v, want ErrDurable", err)
	}
	state := controller.Durable{Store: []controller.StoredValue{kept(syslog, "/SyslogServer", `"a"`)}}
	if err := w.sim.Restore(state); err != nil {
		t.Errorf("restore at a place captured whole = %v", err)
	}
}

const syslogTag = `"5e1f"`

// etagged is the write tree with the Syslog resource captured under an ETag, and a binding that retags a changed
// body.
func etagged(t *testing.T, opts ...controller.Option) (*wrig, string) {
	t.Helper()
	tree := writeTree()
	res := tree[syslog]
	res.Header = append(slices.Clone(res.Header), wire.Header{Name: "ETag", Value: syslogTag})
	tree[syslog] = res
	b := controller.WithBinding(controller.Binding{ETag: func(string) profile.ETag { return profile.ETag{Digits: 24} }})
	return writeRigOn(t, families[0], tree, append([]controller.Option{b}, opts...)...), string(res.Body)
}

func TestStoredBytes(t *testing.T) {
	w, captured := etagged(t)
	w.wantDone("PATCH of the values captured", w.write("PATCH", syslog, `{"SyslogServer":"","SyslogPortNumber":514}`))
	if a := w.read(syslog); string(a.Body) != captured || valueOf(a, "ETag") != syslogTag {
		t.Errorf("after a PATCH of the captured values the body is %s tagged %s, want the capture's bytes and tag",
			a.Body, valueOf(a, "ETag"))
	}
	w.wantDone("PATCH of a new value", w.write("PATCH", syslog, `{"SyslogServer":"192.0.2.7"}`))
	want := strings.Replace(captured, `"SyslogServer":""`, `"SyslogServer":"192.0.2.7"`, 1)
	if a := w.read(syslog); string(a.Body) != want || valueOf(a, "ETag") == syslogTag {
		t.Errorf("after a PATCH of a new value the body is %s tagged %s, want %s freshly tagged", a.Body,
			valueOf(a, "ETag"), want)
	}
	w.wantDone("PATCH of a property the body lacks", w.write("PATCH", syslog, `{"SyslogTag":"t/1"}`))
	want = strings.TrimSuffix(want, "}") + `,"SyslogTag":"t/1"}`
	if a := w.read(syslog); string(a.Body) != want {
		t.Errorf("after a PATCH of a property the body lacks the body is %s, want %s", a.Body, want)
	}
}

func TestStoredNestedBytes(t *testing.T) {
	w := writeRig(t, families[0])
	captured := string(w.read(biosPending).Body)
	w.wantDone("PATCH of two nested values", w.write("PATCH", biosPending,
		`{"Attributes":{"QuietBoot":"Disabled","Banner":"y"}}`))
	want := strings.Replace(strings.Replace(captured, `"QuietBoot":"Enabled"`, `"QuietBoot":"Disabled"`, 1),
		`"Banner":"x"`, `"Banner":"y"`, 1)
	if got := string(w.read(biosPending).Body); got != want {
		t.Errorf("after a PATCH of nested values the body is %s, want %s", got, want)
	}
}

// answers is a capture's reader with conditional answers and answers to queries, keyed by path and tag or query.
type answers struct {
	captured
	cond, asked map[string]controller.Resource
}

func (a answers) Resource(path string) (controller.Resource, bool) {
	r, ok := a.Captured(path)
	return r, ok && r.Status/100 == 2
}
func (answers) NotReady(string) ([]byte, bool)    { return nil, false }
func (answers) Expands() []controller.QueryAnswer { return nil }
func (a answers) Asked(path, raw string) (controller.Resource, bool) {
	r, ok := a.asked[path+"?"+raw]
	return r, ok
}
func (a answers) Conditional(path, tag string) (controller.Resource, bool) {
	r, ok := a.cond[path+" "+tag]
	return r, ok
}

func TestStoredConditionalReads(t *testing.T) {
	const query = "$select=SyslogServer"
	tree := writeTree()
	from := answers{captured: tree,
		cond:  map[string]controller.Resource{syslog + " " + syslogTag: {Status: 304}},
		asked: map[string]controller.Resource{syslog + "?" + query: {Status: 200, Body: []byte(`{"SyslogServer":""}`)}}}
	w, _ := etagged(t, controller.WithQueries(controller.Reads{From: from}))
	conditional := func() controller.Answer {
		return w.do("GET", syslog, "", basicFor(admin), wire.Header{Name: "If-None-Match", Value: syslogTag})
	}
	queried := func() controller.Answer {
		return w.sim.Do(context.Background(), &controller.Request{Method: "GET", Path: syslog, RawQuery: query,
			Header: []wire.Header{basicFor(admin)}})
	}
	if got := conditional(); got.Status != 304 {
		t.Errorf("a conditional read of the captured body = %d, want the captured 304", got.Status)
	}
	if got := queried(); string(got.Body) != `{"SyslogServer":""}` {
		t.Errorf("a query of the captured body = %d %s, want the captured answer", got.Status, got.Body)
	}
	w.wantDone("PATCH of the server", w.write("PATCH", syslog, `{"SyslogServer":"192.0.2.7"}`))
	if got := conditional(); got.Status != 200 || !strings.Contains(string(got.Body), "192.0.2.7") {
		t.Errorf("a conditional read after the PATCH = %d %s, want the stored body", got.Status, got.Body)
	}
	if got := queried(); !strings.Contains(string(got.Body), "192.0.2.7") {
		t.Errorf("a query after the PATCH = %d %s, want it answered from the stored body", got.Status, got.Body)
	}
	w.wantDone("PATCH of the server back", w.write("PATCH", syslog, `{"SyslogServer":""}`))
	if got := conditional(); got.Status != 304 {
		t.Errorf("a conditional read once the store holds the captured bytes = %d, want the captured 304", got.Status)
	}
}

func TestIdentifyUnderLockdown(t *testing.T) {
	forFamilies(t, func(f family, w *wrig) {
		w.sim.Lockdown(true)
		w.wantRefusal("a relayed identify in lockdown", w.write("PATCH", relayedWrite, `{"LocationIndicatorActive":true}`),
			f.forms.Lockdown)
		if seen := w.spy.Seen(); len(seen) != 0 {
			t.Errorf("%s: the relay saw %+v in lockdown, want nothing", f.name, seen)
		}
		w.wantRefusal("IndicatorLED in lockdown", w.write("PATCH", sys1, `{"IndicatorLED":"Lit"}`), f.forms.Lockdown)
		w.wantUnmodelled("IndicatorLED in lockdown")
	})
}

func TestPatchAnnotations(t *testing.T) {
	forFamilies(t, func(f family, w *wrig) {
		w.wantDone("PATCH with annotations", w.write("PATCH", syslog,
			`{"@odata.etag":"W/\"1\"","@odata.type":"#X","@Redfish.Settings":{"A":1},"SyslogServer":"192.0.2.7"}`))
		w.wantStore("the annotated PATCH", kept(syslog, "/SyslogServer", `"192.0.2.7"`))
		w.wantUnmodelled("the annotated PATCH")
		w.wantDone("PATCH beside a property's allowable values", w.write("PATCH", syslog,
			`{"SyslogProtocol@Redfish.AllowableValues":["X"],"SyslogServer":"b"}`))
		w.wantDone("PATCH beside a property's type", w.write("PATCH", syslog,
			`{"SyslogServer@odata.type":"x","SyslogServer":"c"}`))
		w.wantStore("the property-annotated PATCHes", kept(syslog, "/SyslogServer", `"c"`))
		w.wantUnmodelled("the property-annotated PATCHes")
		w.wantRefusal("PATCH of annotations alone", w.write("PATCH", syslog, `{"@odata.etag":"x"}`), f.forms.Malformed)
		w.wantRefusal("PATCH of a name that only looks like an annotation", w.write("PATCH", syslog,
			`{"odata.etag":"x","SyslogServer":"192.0.2.8"}`), f.forms.NotWritable, "odata.etag")
		w.wantUnmodelled("the look-alike", controller.UnmodelledWrite{Method: "PATCH", Path: syslog, Property: "odata.etag",
			Count: 1})
	})
}

func TestGateOrderAcrossBody(t *testing.T) {
	forFamilies(t, func(f family, w *wrig) {
		w.wantRefusal("[value-fail, read-only]", w.write("PATCH", sys1,
			`{"Boot":{"BootSourceOverrideTarget":"Zip"},"PowerState":"Off"}`), f.forms.NotWritable, "PowerState")
		w.wantRefusal("[value-fail, machine effect]", w.write("PATCH", sys1,
			`{"Boot":{"BootSourceOverrideTarget":"Zip"},"LocationIndicatorActive":true}`), f.forms.NotInList, "Zip",
			"Boot/BootSourceOverrideTarget")
		w.wantNoCommand("refused PATCHes")
	})
}

const fanAction = sys1 + "/Actions/Oem/Vendor.Fan"

// fanTree is the write tree with the first system advertising an OEM action the model lacks, and another at a target
// of its own, and a resource whose path is longer than a list entry holds.
func fanTree() captured {
	tree := writeTree()
	res := tree[sys1]
	res.Body = []byte(strings.Replace(string(res.Body), `"Actions":{`,
		`"Actions":{"Oem":{"#Vendor.Fan":{"target":"`+fanAction+`"},"#Vendor.Other":{"target":"`+sys1+`/Other"}},`, 1))
	tree[sys1] = res
	tree[longPath] = allowing("GET", `{}`)
	return tree
}

var longPath = "/redfish/v1/Managers/1/" + strings.Repeat("x", 300)

func TestUnmodelledRecorded(t *testing.T) {
	for _, f := range families {
		w := writeRigOn(t, f, fanTree())
		w.wantRefusal("a read-only property beside unclassified ones", w.write("PATCH", sys1,
			`{"PowerState":"Off","HostName":"h","LocationIndicatorActive":true}`), f.forms.NotWritable, "PowerState")
		host := controller.UnmodelledWrite{Method: "PATCH", Path: sys1, Property: "HostName", Count: 1}
		lia := controller.UnmodelledWrite{Method: "PATCH", Path: sys1, Property: "LocationIndicatorActive", Count: 1}
		w.wantUnmodelled("a PATCH refused as read-only", host, lia)
		w.write("PATCH", sys1, `{"Boot":{"BootSourceOverrideTarget":"Zip"},"LocationIndicatorActive":true}`)
		lia.Count = 2
		w.wantUnmodelled("a PATCH refused for a value", host, lia)

		w.wantRefusal("an advertised action the model lacks", w.write("POST", fanAction, `{"Mode":"Full"}`),
			f.forms.Unsupported)
		w.wantRefusal("an action advertised at another target", w.write("POST", sys1+"/Actions/Oem/Vendor.Other", `{"A":1}`),
			f.forms.Unsupported)
		for _, m := range []string{"POST", "PUT", "DELETE"} {
			got := w.write(m, syslog, `{"A":1}`)
			if got.Status != http.StatusMethodNotAllowed || valueOf(got, "Allow") != "GET, PATCH" {
				t.Errorf("%s: %s of a resource = %d %v, want the replay's refusal with its Allow", f.name, m, got.Status,
					got.Header)
			}
		}
		w.wantNoCommand("refused writes")
		w.wantStore("refused writes")
		w.wantBound("refused writes")
		w.write("POST", "/redfish/v1/Nothing/Actions/X.Y", `{"A":1}`)
		w.write("PUT", "/redfish/v1/Nothing", `{"A":1}`)
		w.wantUnmodelled("an advertised action, one not advertised, writes the replay refuses and writes of nothing",
			host, lia, controller.UnmodelledWrite{Method: "POST", Path: fanAction, Count: 1},
			controller.UnmodelledWrite{Method: "POST", Path: syslog, Count: 1},
			controller.UnmodelledWrite{Method: "PUT", Path: syslog, Count: 1},
			controller.UnmodelledWrite{Method: "DELETE", Path: syslog, Count: 1})
	}
	t.Run("a listed path is cut to what a list entry holds", func(t *testing.T) {
		w := writeRigOn(t, families[0], fanTree())
		w.write("PUT", longPath, `{"A":1}`)
		w.wantUnmodelled("a PUT of a long path", controller.UnmodelledWrite{Method: "PUT", Path: longPath[:256], Count: 1})
	})
	t.Run("one path and property by two methods is listed twice", func(t *testing.T) {
		tree := writeTree()
		tree[updateService] = allowing("GET, PATCH", `{"@odata.id":"`+updateService+`","HttpPushUri":"`+updateService+`"}`)
		w := writeRigOn(t, families[0], tree)
		w.wantRefusal("an upload", w.writeAs("POST", updateService, []byte{0, 1}, nil), formsA.Unsupported)
		w.wantRefusal("a PATCH of the empty name", w.write("PATCH", updateService, `{"":1}`), formsA.NotWritable)
		w.wantUnmodelled("an upload and a PATCH of one path",
			controller.UnmodelledWrite{Method: "POST", Path: updateService, Count: 1},
			controller.UnmodelledWrite{Method: "PATCH", Path: updateService, Count: 1})
	})
	t.Run("a factory default keeps the list, and clears lockdown and the store", func(t *testing.T) {
		w := writeRig(t, families[0])
		w.write("PATCH", sys1, `{"LocationIndicatorActive":true}`)
		w.wantDone("a stored PATCH", w.write("PATCH", syslog, `{"SyslogServer":"192.0.2.7"}`))
		w.sim.Lockdown(true)
		w.sim.FactoryDefault()
		w.after(bootPause)
		w.wantUnmodelled("after a factory default", controller.UnmodelledWrite{Method: "PATCH", Path: sys1,
			Property: "LocationIndicatorActive", Count: 1})
		w.wantStore("after a factory default")
		w.wantDone("a PATCH after a factory default in lockdown", w.write("PATCH", syslog, `{"EnableSyslog":true}`))
	})
}

func TestEchoedKeys(t *testing.T) {
	forFamilies(t, func(f family, w *wrig) {
		long := strings.Repeat("k", 1000)
		w.wantRefusal("a key of 1000 bytes", w.write("PATCH", sys1, `{"`+long+`":1}`), f.forms.NotWritable, long[:256])
		w.wantUnmodelled("a key of 1000 bytes", controller.UnmodelledWrite{Method: "PATCH", Path: sys1, Property: long[:256],
			Count: 1})
		whole := strings.Repeat("\u00e9", 128)
		w.wantRefusal("a key of 256 bytes", w.write("PATCH", sys1, `{"`+whole+`":1}`), f.forms.NotWritable, whole)
		cut := "a" + strings.Repeat("\u00e9", 128)
		w.wantRefusal("a key whose cut falls inside a character", w.write("PATCH", sys1, `{"`+cut+`":1}`),
			f.forms.NotWritable, cut[:255])
	})
}

func TestUnreadWrites(t *testing.T) {
	forFamilies(t, func(f family, w *wrig) {
		unread := func(method, path string, a controller.Account) controller.Answer {
			return w.sim.Do(context.Background(), &controller.Request{Method: method, Path: path,
				Header: []wire.Header{basicFor(a)}, Unread: true})
		}
		w.wantRefusal("an unread PUT of the push URI", unread("PUT", pushURI, admin), f.forms.Malformed)
		w.wantUnmodelled("an unread PUT of the push URI")
		w.wantRefusal("an unread POST of the push URI", unread("POST", pushURI, admin), f.forms.Unsupported)
		w.wantUnmodelled("an unread POST of the push URI", controller.UnmodelledWrite{Method: "POST", Path: pushURI, Count: 1})
		w.wantRefusal("an unread PUT of a system", unread("PUT", sys1, admin), f.forms.Malformed)
		w.wantRefusal("an unread DELETE of a system", unread("DELETE", sys1, admin), f.forms.Malformed)
		w.wantRefusal("an unread GET by an administrator", unread("GET", sys1, admin), f.forms.Malformed)
		w.wantForm(f.name+": an unread GET by a read-only role", unread("GET", sys1, viewer), f.rules.Forbidden)
	})
}

// infos is each extended message of a refusal, wherever its family writes them.
func infos(t *testing.T, a controller.Answer) []map[string]any {
	t.Helper()
	var body map[string]json.RawMessage
	if err := json.Unmarshal(a.Body, &body); err != nil {
		t.Fatalf("body %q: %v", a.Body, err)
	}
	raw, wrapped := body["error"]
	switch {
	case wrapped:
		var e map[string]json.RawMessage
		_ = json.Unmarshal(raw, &e)
		raw = e["@Message.ExtendedInfo"]
	case len(body) == 1:
		for _, v := range body {
			raw = v
		}
	}
	var out []map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("body %q holds no extended messages: %v", a.Body, err)
	}
	return out
}

var placeholder = regexp.MustCompile(`%[0-9]`)

func TestWriteMessages(t *testing.T) {
	forFamilies(t, func(f family, w *wrig) {
		check := func(what string, got controller.Answer, args ...string) {
			t.Helper()
			ms := infos(t, got)
			if len(ms) != 1 {
				t.Fatalf("%s: %s gave %d messages, want one", f.name, what, len(ms))
			}
			m := ms[0]
			text, _ := m["Message"].(string)
			res, _ := m["Resolution"].(string)
			sev, _ := m["MessageSeverity"].(string)
			bare := text
			for _, a := range args {
				bare = strings.ReplaceAll(bare, a, "")
			}
			if text == "" || placeholder.MatchString(bare) || res == "" || sev == "" {
				t.Errorf("%s: %s message %q, resolution %q, severity %q; want all three, the arguments in place", f.name,
					what, text, res, sev)
			}
			var gotArgs []string
			for _, a := range m["MessageArgs"].([]any) {
				gotArgs = append(gotArgs, fmt.Sprint(a))
			}
			if !slices.Equal(gotArgs, args) {
				t.Errorf("%s: %s arguments %q, want %q", f.name, what, gotArgs, args)
			}
			for _, a := range args {
				if !strings.Contains(text, a) {
					t.Errorf("%s: %s message %q lacks its argument %q", f.name, what, text, a)
				}
			}
		}
		check("a read-only property", w.write("PATCH", sys1, `{"PowerState":"Off"}`), "PowerState")
		check("a value not in the list", w.write("PATCH", sys1, `{"Boot":{"BootSourceOverrideTarget":"Zip"}}`), "Zip",
			"Boot/BootSourceOverrideTarget")
		check("a value of another type", w.write("PATCH", syslog, `{"EnableSyslog":"yes"}`), "yes", "EnableSyslog")
		got := w.write("PATCH", syslog, `{"EnableSyslog":"%2"}`)
		check("a value holding a placeholder", got, "%2", "EnableSyslog")
		if !strings.Contains(string(got.Body), "The value '%2' for the property 'EnableSyslog'") {
			t.Errorf("%s: a value holding a placeholder was substituted again: %s", f.name, got.Body)
		}
		long := strings.Repeat("a", 5000)
		check("a value too long", w.write("PATCH", syslog, `{"SyslogServer":"`+long+`"}`), long[:256], "SyslogServer")
		check("a malformed body", w.write("PATCH", syslog, `{}`))
		check("the replay's refusal of a method", w.write("PATCH", reset1, resetBody("On")))
		check("an upload", w.writeAs("POST", simpleURI, []byte{0, 1}, nil), "UpdateService.SimpleUpdate")
		check("a reset the model lacks", w.write("POST", reset2, resetBody("FullPowerCycle")), "ComputerSystem.Reset")
		w.outcome = machine.Invalid
		check("a write the machine refused", w.write("PATCH", sys1, `{"Boot":{"BootSourceOverrideTarget":"Pxe"}}`))
		w.outcome = machine.Applied
		w.sim.Lockdown(true)
		check("a write in lockdown", w.write("PATCH", syslog, `{"EnableSyslog":true}`))
		w.sim.Lockdown(false)
		w.sim.Reset()
		w.wantNotReady("a write while booting", w.write("PATCH", syslog, `{"EnableSyslog":true}`))
		w.after(bootPause)
		if f.forms.Done.V.Form == profile.Redfish {
			check("a write applied", w.write("PATCH", syslog, `{"EnableSyslog":true}`))
		}
	})
}

func TestWritesComplete(t *testing.T) {
	clk := clock.NewDriven(epoch)
	build := func(w controller.Writes) error {
		_, err := controller.New(writeTree(), direct, machinetest.New(clk, nil), clk, controller.WithWrites(w),
			controller.WithBootTime("bmc", 0))
		return err
	}
	if err := build(writesWith(formsA, &recBinder{})); err != nil {
		t.Fatalf("New with every write form = %v", err)
	}
	if err := build(writesWith(formsB, &recBinder{})); err != nil {
		t.Fatalf("New with every write form, an empty one among them = %v", err)
	}
	none := writesWith(formsA, &recBinder{})
	none.Forms.Precondition = profile.Value[profile.Refusal]{}
	if err := build(none); err != nil {
		t.Fatalf("New with no stale-tag form = %v, want it left to the family", err)
	}
	table, err := profile.Families(os.DirFS(filepath.Join("..", "..", "testing", "roost", "families")))
	if err != nil {
		t.Fatal(err)
	}
	built := 0
	for name, p := range table.Defaults {
		if table.Origins[name] != profile.Roost {
			continue // the embedded baseline carries no write forms of its own
		}
		if err := build(writesWith(p.Writes, &recBinder{})); err != nil {
			t.Fatalf("New with the write forms of family %s = %v", name, err)
		}
		built++
	}
	if built == 0 {
		t.Fatal("the test roost holds no family")
	}
	for what, change := range map[string]func(*controller.Writes){
		"a form with no status": func(w *controller.Writes) { w.Forms.Machine = profile.Value[profile.Refusal]{} },
		"no not-ready form":     func(w *controller.Writes) { w.Forms.NotReady = profile.Value[profile.Refusal]{} },
		"no applied form":       func(w *controller.Writes) { w.Forms.Done = profile.Value[profile.Refusal]{} },
		"a stale-tag form that is no answer": func(w *controller.Writes) {
			w.Forms.Precondition = refusalOf(412, profile.Redfish, "Nope")
		},
		"a form naming no Base message": func(w *controller.Writes) {
			w.Forms.NotInList = refusalOf(400, profile.Redfish, "Nope")
		},
		"a form with no Base message": func(w *controller.Writes) {
			w.Forms.Lockdown = refusalOf(423, profile.Redfish, "")
		},
		"a form written as a page":          func(w *controller.Writes) { w.Forms.Malformed = refusalOf(400, profile.Page, "") },
		"a form with a status out of range": func(w *controller.Writes) { w.Forms.Done = refusalOf(99, profile.Empty, "") },
	} {
		w := writesWith(formsA, &recBinder{})
		change(&w)
		if err := build(w); err == nil {
			t.Errorf("New with %s = nil, want an error", what)
		}
	}
}

func TestRestoreValues(t *testing.T) {
	for _, c := range []struct {
		what, value string
		taken       bool
	}{
		{"arrays seven deep", strings.Repeat("[", 7) + strings.Repeat("]", 7), true},
		{"arrays eight deep", strings.Repeat("[", 8) + strings.Repeat("]", 8), false},
		{"arrays two thousand deep", strings.Repeat("[", 2000) + strings.Repeat("]", 2000), false},
		{"an object with a name twice", `{"a":1,"a":2}`, false},
		{"a surrogate pair", `"\ud83d\ude00"`, true},
		{"a lone surrogate", `"\ud800"`, false},
		{"a lone surrogate in an array", `["x","\udc00"]`, false},
	} {
		err := writeRig(t, families[0]).sim.Restore(controller.Durable{Store: []controller.StoredValue{
			kept(syslog, "/Facility", c.value)}})
		if c.taken && err != nil || !c.taken && !errors.Is(err, controller.ErrDurable) {
			t.Errorf("restore of %s = %v, want it taken %v", c.what, err, c.taken)
		}
	}
	t.Run("a stored place in a resource not captured is refused", func(t *testing.T) {
		const gone = "/redfish/v1/Managers/1/Oem/Vendor/Gone"
		props := map[controller.Place]controller.WriteRule{{Path: gone, Pointer: "/A"}: {Class: controller.WriteStored}}
		for p, r := range properties {
			props[p] = r
		}
		ws := writesWith(formsA, &recBinder{})
		ws.Properties = props
		w := writeRig(t, families[0], controller.WithWrites(ws))
		if err := w.sim.Restore(controller.Durable{Store: []controller.StoredValue{kept(gone, "/A", `1`)}}); !errors.Is(err,
			controller.ErrDurable) {
			t.Errorf("restore at a place in no captured resource = %v, want ErrDurable", err)
		}
		state := controller.Durable{Store: []controller.StoredValue{kept(syslog, "/SyslogTag", `1`)}}
		if err := w.sim.Restore(state); err != nil {
			t.Errorf("restore at a place the captured resource lacks = %v, want it taken", err)
		}
	})
}

func TestBodyReadOnce(t *testing.T) {
	tree := writeTree()
	var sb strings.Builder
	sb.WriteString(`{"@odata.id":"` + biosPending + `","Attributes":{`)
	for i := range 3000 {
		fmt.Fprintf(&sb, `"Attr%04d":"Enabled%04d",`, i, i)
	}
	sb.WriteString(`"QuietBoot":"Enabled"}}`)
	tree[biosPending] = allowing("GET, PATCH", sb.String())
	var pb strings.Builder
	pb.WriteString(`{"Attributes":{`)
	for i := range 4000 {
		fmt.Fprintf(&pb, `"X%04d":"v",`, i)
	}
	pb.WriteString(`"QuietBoot":"Enabled"}}`)
	w := writeRigOn(t, families[0], tree)
	body, parsed := []byte(pb.String()), handed(t, pb.String())
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	got := w.writeAs("PATCH", biosPending, body, parsed)
	runtime.ReadMemStats(&after)
	w.wantRefusal("4000 unknown attributes", got, formsA.NotWritable, "Attributes/X0000")
	// Reading the 75 KB body once per property allocates gigabytes; once per write, a few megabytes.
	if n := after.TotalAlloc - before.TotalAlloc; n > 64<<20 {
		t.Errorf("one PATCH of 4000 attributes allocated %d MB, want the body read once", n>>20)
	}
}

// An advertised action no capability takes is answered alike whether or not a reset runs, a body the view refused
// included: unsupported, and recorded.
func TestActionNoCapabilityTakes(t *testing.T) {
	body := []byte(`{"Mode":"Full","Mode":"Auto"}`)
	for name, resets := range map[string]controller.Behaviour{"no reset": nil, "a reset": resetSet(nil)} {
		ws := writesWith(families[0].forms, nil)
		ws.Resets = resets
		w := writeRigOn(t, families[0], fanTree(), controller.WithWrites(ws))
		w.wantRefusal(name, w.writeAs("POST", fanAction, body, nil), families[0].forms.Unsupported)
		w.wantUnmodelled(name, controller.UnmodelledWrite{Method: "POST", Path: fanAction, Count: 1})
	}
}
