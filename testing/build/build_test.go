// SPDX-License-Identifier: BSD-3-Clause

package build_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/roost"
	"github.com/sineferro/tyto/testing/build"
	"github.com/sineferro/tyto/testing/machines"
)

// machine has a controller of each encoding and ETag: own (compact, its ETag a hash in the body), far (sorted, its
// ETag a hash of path and body, skewed), weak, bare (no ETag) and pretty (indented); and error forms page and error.
const machine = `apiVersion: tyto/v1
kind: Machine
family: plain
switches: [off]
styles:
  own:
    etag: {digits: 8, quoted: true, inBody: true}
    contentType: application/json
    headers: [[ETag, "${etag}"], [Allow, "${allow}"], [Allow, "${allow}", twice], [Content-Type, "${type}"],
      [Content-Length, "${length}"], [Link, "${link}"], [Date, "${date}"], [X-Fixed, "1"]]
  far:
    encoding: sorted
    skew: {behind: 5s, spread: 3s}
    etag: {withPath: true, digits: 6, upper: true, quoted: true}
    headers: [[ETag, "${etag}"], [Date, "${skewed}"]]
  weak:
    etag: {digits: 4, quoted: true, weak: true, inBody: true}
    headers: [[ETag, "${etag}"]]
  bare:
    etag: {digits: 4, seeded: true}
    headers: [[ETag, "${etag}"]]
  pretty:
    encoding: indented
    headers: [[Date, "${date}"]]
  wide:
    encoding: indented
    indent: 4
    headers: [[Date, "${date}"]]
errors:
  page: {contentType: text/html, body: "<p>none</p>", headers: [[Content-Type, "${type}"], [Content-Length, "${length}"]]}
  error: {contentType: application/json, headers: [[Content-Type, "${type}"], [Date, "${date}"]]}
errorCodes: {code: C., messageId: M., message: failed}
answers:
  unauthorized: {status: 401, form: error, error: {code: Denied, messageId: ResourceAtUriUnauthorized, args: ["${path}", No]},
    first: [[WWW-Authenticate, x]]}
  missing: [{under: /redfish/v1/Far/, form: error}, {under: "", form: page}]
  select: ["@odata.id", "@odata.etag"]
  top: {status: 501, form: error, error: {code: NotHere, messageId: QueryNotSupportedOnResource, args: ["${path}"]}}
  only: true
  expand: true
  notModified: {form: page, paths: [/redfish/v1]}
hostOff:
  dark: [far]
  status: 503
  form: error
  edits: [{path: /redfish/v1/Thing, pointer: /Power/0/State, value: "Off"}]
failures:
  - {path: /redfish/v1/Gone, status: 404, form: page}
  - {path: /redfish/v1/Bad, status: 400, form: error, error: {code: Bad, messageId: InvalidObject, args: [/redfish/v1/Bad]}}
resources:
  - path: /redfish/v1
    style: own
    allow: GET
    body: {Thing: {"@odata.id": /redfish/v1/Thing}, Links: {Far: {"@odata.id": /redfish/v1/Far/1}}}
  - path: /redfish/v1/Thing
    style: own
    allow: GET, PATCH
    marks: [twice]
    build: Thing
    version: v1_0_0
    body: {Name: thing, Power: [{State: "On"}], Far: {"@odata.id": /redfish/v1/Far/1}}
  - {path: /redfish/v1/Given, style: own, allow: GET, build: Thing, version: v1_0_0, body: {"@odata.id": /x, Id: mine, Name: g}}
  - {path: /redfish/v1/Far/1, style: far, allow: GET, build: Far, version: v1_2_3, body: {Zed: {b: 2, a: 1}, Alpha: 1.50}}
  - {path: /redfish/v1/Far/2, style: far, allow: GET, build: Far, version: v1_2_3, body: {Zed: {b: 2, a: 1}, Alpha: 1.50}}
  - {path: /redfish/v1/Lone, style: far, allow: GET, body: {"@odata.id": /redfish/v1/Lone}}
  - {path: /redfish/v1/Weak, style: weak, allow: GET, body: {"@odata.id": /redfish/v1/Weak}}
  - {path: /redfish/v1/$metadata, style: own, allow: GET, contentType: application/xml, text: "<x/>"}
  - {path: /redfish/v1/Bare, style: bare, allow: GET, body: {a: 1}}
  - {path: /redfish/v1/Pretty, style: pretty, allow: GET, body: {a: [1]}}
  - {path: /redfish/v1/Wide, style: wide, allow: GET, body: {a: [1]}}
  - path: /redfish/v1/Things
    style: own
    allow: GET
    collection: {type: ThingCollection, name: Things, members: [/redfish/v1/Thing]}
  - path: /redfish/v1/Quiet
    style: own
    allow: GET
    collection: {type: ThingCollection, name: Quiet, undescribed: true}
`

// unanswering is machine with no answers but its resources as they stand.
var unanswering = func() string {
	i, j := strings.Index(machine, "answers:\n"), strings.Index(machine, "hostOff:\n")
	return machine[:i] + machine[j:]
}()

// drawn are seeded values that are the same for every field, so an answer's draws show in it.
type drawn struct{}

func (drawn) Draw(string, string) int            { return 7 }
func (drawn) Hex(_, _ string, digits int) string { return strings.Repeat("ab", digits)[:digits] }

var at = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// treeOf is the tree of the machine body with the switches on.
func treeOf(t *testing.T, body string, on ...string) *build.Tree {
	t.Helper()
	m, err := roost.ReadMachine([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	x, err := m.Expand(on)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := build.New(x)
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

// tagIn is the @odata.etag a compact body ends with, as the body writes it.
func tagIn(body []byte) string {
	_, tag, _ := strings.Cut(string(body), `"@odata.etag":`)
	return strings.TrimSuffix(tag, "}")
}

// etagOf is the ETag a compact body ends with.
func etagOf(body []byte) string {
	var tag string
	_ = json.Unmarshal([]byte(tagIn(body)), &tag) // a body with none has the empty tag
	return tag
}

func TestBodies(t *testing.T) {
	tree := treeOf(t, machine)
	thing := `{"@odata.type":"#Thing.v1_0_0.Thing","@odata.id":"/redfish/v1/Thing","Id":"Thing","Name":"thing",` +
		`"Power":[{"State":"On"}],"Far":{"@odata.id":"/redfish/v1/Far/1"},"@odata.etag":` +
		tagIn(tree.Files["/redfish/v1/Thing"]) + `}`
	for path, want := range map[string]string{
		"/redfish/v1/Thing": thing,
		"/redfish/v1/Given": `{"@odata.type":"#Thing.v1_0_0.Thing","@odata.id":"/x","Id":"mine","Name":"g","@odata.etag":` +
			tagIn(tree.Files["/redfish/v1/Given"]) + `}`,
		"/redfish/v1/Far/1": `{"@odata.id":"/redfish/v1/Far/1","@odata.type":"#Far.v1_2_3.Far","Alpha":1.50,"Id":"1",` +
			`"Zed":{"a":1,"b":2}}`,
		"/redfish/v1/Weak":      `{"@odata.id":"/redfish/v1/Weak","@odata.etag":` + tagIn(tree.Files["/redfish/v1/Weak"]) + `}`,
		"/redfish/v1/Bare":      `{"a":1}`,
		"/redfish/v1/Pretty":    "{\n  \"a\": [\n    1\n  ]\n}",
		"/redfish/v1/Wide":      "{\n    \"a\": [\n        1\n    ]\n}",
		"/redfish/v1/$metadata": "<x/>",
		"/redfish/v1/Things": `{"@odata.type":"#ThingCollection.ThingCollection","@odata.id":"/redfish/v1/Things",` +
			`"Name":"Things",` +
			`"Description":"Things","Members@odata.count":1,"Members":[{"@odata.id":"/redfish/v1/Thing"}],"@odata.etag":` +
			tagIn(tree.Files["/redfish/v1/Things"]) + `}`,
		"/redfish/v1/Quiet": `{"@odata.type":"#ThingCollection.ThingCollection","@odata.id":"/redfish/v1/Quiet","Name":"Quiet",` +
			`"Members@odata.count":0,"Members":[],"@odata.etag":` + tagIn(tree.Files["/redfish/v1/Quiet"]) + `}`,
	} {
		if got := string(tree.Files[path]); got != want {
			t.Errorf("%s:\n%s\nwant\n%s", path, got, want)
		}
	}
}

func TestHeads(t *testing.T) {
	tree := treeOf(t, machine)
	for _, c := range []struct {
		path string
		want [][2]string
	}{
		{"/redfish/v1/Thing", [][2]string{{"ETag", etagOf(tree.Files["/redfish/v1/Thing"])}, {"Allow", "GET, PATCH"},
			{"Allow", "GET, PATCH"}, {"Content-Type", "application/json"},
			{"Content-Length", fmt.Sprint(len(tree.Files["/redfish/v1/Thing"]))},
			{"Link", "<https://redfish.dmtf.org/schemas/v1/Thing.v1_0_0.json>; rel=describedby"},
			{"Date", "Fri, 02 Jan 2026 03:04:05 GMT"}, {"X-Fixed", "1"}}},
		{"/redfish/v1", [][2]string{{"ETag", etagOf(tree.Files["/redfish/v1"])}, {"Allow", "GET"},
			{"Content-Type", "application/json"}, {"Content-Length", fmt.Sprint(len(tree.Files["/redfish/v1"]))},
			{"Link", "</redfish/v1/$metadata>; rel=describedby"}, {"Date", "Fri, 02 Jan 2026 03:04:05 GMT"}, {"X-Fixed", "1"}}},
		{"/redfish/v1/$metadata", [][2]string{{"ETag", `"abababab"`}, {"Allow", "GET"}, {"Content-Type", "application/xml"},
			{"Content-Length", "4"}, {"Link", "</redfish/v1/$metadata>; rel=describedby"},
			{"Date", "Fri, 02 Jan 2026 03:04:05 GMT"}, {"X-Fixed", "1"}}},
		{"/redfish/v1/Bare", [][2]string{{"ETag", "abab"}}},
		{"/redfish/v1/Weak", [][2]string{{"ETag", etagOf(tree.Files["/redfish/v1/Weak"])}}},
		// 5 seconds and 7 % 3 more behind.
		{"/redfish/v1/Lone", [][2]string{{"ETag", "\"" + farTag(t, tree, "/redfish/v1/Lone") + "\""},
			{"Date", "Fri, 02 Jan 2026 03:03:59 GMT"}}},
	} {
		if got := tree.Head(c.path, tree.Files[c.path], at, drawn{}); !slices.Equal(got, c.want) {
			t.Errorf("%s: head\n%v\nwant\n%v", c.path, got, c.want)
		}
	}
	if w := etagOf(tree.Files["/redfish/v1/Weak"]); !strings.HasPrefix(w, `W/"`) {
		t.Errorf("the weak controller's ETag is %s, want it weak", w)
	}
	if a, b := farTag(t, tree, "/redfish/v1/Far/1"), farTag(t, tree, "/redfish/v1/Far/2"); a == b || strings.ToUpper(a) != a {
		t.Errorf("two paths of one body are tagged %s and %s; want them apart, in capitals", a, b)
	}
	other := treeOf(t, strings.Replace(machine, "Name: thing", "Name: other", 1))
	if etagOf(other.Files["/redfish/v1/Thing"]) == etagOf(tree.Files["/redfish/v1/Thing"]) {
		t.Error("two bodies are tagged alike")
	}
	dated := tree.Dated("/redfish/v1/Far/1", [][2]string{{"X", "y"}, {"Date", "then"}}, at, drawn{})
	own := tree.Dated("/redfish/v1/Thing", [][2]string{{"Date", "then"}}, at, drawn{})
	if dated[1][1] != "Fri, 02 Jan 2026 03:03:59 GMT" || own[0][1] != "Fri, 02 Jan 2026 03:04:05 GMT" {
		t.Errorf("dated %v and %v; want the skewed controller behind, the other not", dated, own)
	}
}

// farTag is the ETag far gives path: its digits in capitals.
func farTag(t *testing.T, tree *build.Tree, path string) string {
	t.Helper()
	h := tree.Head(path, tree.Files[path], at, drawn{})
	return strings.Trim(h[0][1], `"`)
}

func TestErrors(t *testing.T) {
	tree := treeOf(t, machine)
	if len(tree.Failing) != 2 || tree.Failing[0].Path != "/redfish/v1/Gone" || string(tree.Failing[0].Body) != "<p>none</p>" {
		t.Fatalf("failing %+v, want the page's body for the first", tree.Failing)
	}
	bad := `{"error":{"code":"C.Bad","message":"failed","@Message.ExtendedInfo":[{"MessageId":"M.InvalidObject",` +
		`"Severity":"Critical","Resolution":"Either the object is malformed or the URI is not correct.  Correct the ` +
		`condition and resubmit the request if it failed.","Message":"The object at '/redfish/v1/Bad' is invalid.",` +
		`"MessageArgs":["/redfish/v1/Bad"],"RelatedProperties":[]}]}}`
	if got := string(tree.Failing[1].Body); got != bad {
		t.Errorf("the error object\n%s\nwant\n%s", got, bad)
	}
	r := tree.Error("page", http.StatusNotFound, []byte("xy"), at)
	if !slices.Equal(r.Headers, [][2]string{{"Content-Type", "text/html"}, {"Content-Length", "2"}}) || r.Status != 404 {
		t.Errorf("an error in the page form: %+v", r)
	}
	refused, ok, err := tree.Refused("/redfish/v1/Thing", at)
	if !ok || err != nil || refused.Status != 401 || refused.Headers[0] != [2]string{"WWW-Authenticate", "x"} ||
		!strings.Contains(string(refused.Body), `"MessageArgs":["/redfish/v1/Thing","No"]`) {
		t.Errorf("refused %+v, %v, %v; want 401 naming the path asked for, its first header put first", refused, ok, err)
	}
	for path, kind := range map[string]string{"/redfish/v1/Far/9": "application/json", "/redfish/v1/Nowhere": "text/html"} {
		if r, ok := tree.Missing(path, at); !ok || r.Status != 404 || r.Headers[0][1] != kind {
			t.Errorf("%s missing: %+v, %v; want a 404 of %s", path, r, ok, kind)
		}
	}
	for _, edit := range []string{"InvalidObject", "ResourceAtUriUnauthorized", "QueryNotSupportedOnResource"} {
		m, err := roost.ReadMachine([]byte(strings.Replace(machine, edit, "NoSuchMessage", 1)))
		if err != nil {
			t.Fatal(err)
		}
		x, err := m.Expand(nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := build.New(x); fmt.Sprint(err) != "build: an error naming no Base registry message" {
			t.Errorf("%s named no message the registry has: %v", edit, err)
		}
	}
	none := treeOf(t, unanswering)
	if _, ok, err := none.Refused("/redfish/v1/Thing", at); ok || err != nil {
		t.Errorf("a machine of no refusal refused: %v", err)
	}
	if _, ok := none.Missing("/redfish/v1/Nowhere", at); ok {
		t.Error("a machine of no missing answer answered one")
	}
}

func TestReply(t *testing.T) {
	tree := treeOf(t, machine)
	crawled := func(p string) build.Response {
		return build.Response{Status: 200, Body: tree.Files[p], Headers: tree.Head(p, tree.Files[p], at, drawn{})}
	}
	later := at.Add(time.Hour)
	reply := func(tr *build.Tree, q build.Request) (build.Response, bool) {
		t.Helper()
		r, ok, err := tr.Reply(q, tr.Files, crawled(q.Target), later, drawn{})
		if err != nil {
			t.Fatal(err)
		}
		return r, ok
	}
	thingTag := tagIn(tree.Files["/redfish/v1/Thing"])
	for _, c := range []struct {
		name string
		q    build.Request
		body string
		code int
	}{
		{"a $select answers with the members it names", build.Request{Target: "/redfish/v1/Thing", Query: "$select=Name"},
			`{"@odata.id":"/redfish/v1/Thing","@odata.etag":` + thingTag + `}`, 200},
		{"a $select of a sorted controller is sorted", build.Request{Target: "/redfish/v1/Far/1", Query: "$select=Name"},
			`{"@odata.id":"/redfish/v1/Far/1"}`, 200},
		{"a $top is refused with an error naming the path", build.Request{Target: "/redfish/v1/Thing", Query: "$top=1"},
			"", 501},
		{"only is the resource as it stands, dated now", build.Request{Target: "/redfish/v1/Thing", Query: "only"},
			string(tree.Files["/redfish/v1/Thing"]), 200},
		{"$expand inlines what the body names, but its links", build.Request{Target: "/redfish/v1",
			Query: "$expand=.($levels=1)"}, `{"Thing":` + string(tree.Files["/redfish/v1/Thing"]) +
			`,"Links":{"Far":{"@odata.id":"/redfish/v1/Far/1"}},"@odata.etag":` + tagIn(tree.Files["/redfish/v1"]) + `}`, 200},
		{"a conditional read of what has not changed is 304", build.Request{Target: "/redfish/v1",
			IfNoneMatch: etagOf(tree.Files["/redfish/v1"]), Conditional: true}, "", 304},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, ok := reply(tree, c.q)
			if !ok || r.Status != c.code || c.body != "" && string(r.Body) != c.body {
				t.Errorf("Reply = %d %s, %v; want %d %s", r.Status, r.Body, ok, c.code, c.body)
			}
			if now := [2]string{"Date", later.Format(http.TimeFormat)}; c.q.Query == "only" && !slices.Contains(r.Headers, now) {
				t.Errorf("only answered with %v, want it dated now", r.Headers)
			}
		})
	}
	if r, ok := reply(tree, build.Request{Target: "/redfish/v1/Thing", Query: "$top=1"}); ok &&
		!strings.Contains(string(r.Body), `"code":"C.NotHere"`) {
		t.Errorf("the $top error %s, want the machine's code", r.Body)
	}
	for name, q := range map[string]build.Request{
		"a conditional read of what has changed": {Target: "/redfish/v1", IfNoneMatch: `"x"`, Conditional: true},
		"a read sending no If-None-Match":        {Target: "/redfish/v1"},
		"a conditional read of a path not named": {Target: "/redfish/v1/Thing",
			IfNoneMatch: etagOf(tree.Files["/redfish/v1/Thing"]),
			Conditional: true},
		"an $expand of no level": {Target: "/redfish/v1", Query: "$expand=.($levels=x)"},
	} {
		if r, ok := reply(tree, q); ok {
			t.Errorf("%s: answered %d, want the resource as it stands", name, r.Status)
		}
	}
	none := treeOf(t, unanswering)
	for _, q := range []string{"$select=Name", "$top=1", "only", "$expand=.($levels=1)"} {
		if r, ok := reply(none, build.Request{Target: "/redfish/v1", Query: q}); ok {
			t.Errorf("a machine answering no %s answered %d", q, r.Status)
		}
	}
	if r, ok := reply(none, build.Request{Target: "/redfish/v1", IfNoneMatch: etagOf(none.Files["/redfish/v1"]),
		Conditional: true}); ok {
		t.Errorf("a machine answering no conditional read answered %d", r.Status)
	}
}

func TestShut(t *testing.T) {
	tree := treeOf(t, machine)
	thing := tree.Files["/redfish/v1/Thing"]
	if err := tree.Shut([]byte("off")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/redfish/v1/Far/1", "/redfish/v1/Far/2", "/redfish/v1/Lone"} {
		if _, ok := tree.Files[p]; ok {
			t.Errorf("%s answers with the host off; its controller is dark", p)
		}
	}
	var failing []string
	for _, f := range tree.Failing[2:] {
		if f.Status != 503 || f.Kind != "error" || string(f.Body) != "off" {
			t.Errorf("%s fails %d in %s with %q; want the host-off form", f.Path, f.Status, f.Kind, f.Body)
		}
		failing = append(failing, f.Path)
	}
	if !slices.Equal(failing, []string{"/redfish/v1/Far/1"}) {
		t.Errorf("failing with the host off %v; want the dark resource another body links, alone", failing)
	}
	want := strings.Replace(string(thing), `"State":"On"`, `"State":"Off"`, 1)
	if got := string(tree.Files["/redfish/v1/Thing"]); got != want {
		t.Errorf("the edited body\n%s\nwant\n%s, its ETag as it was", got, want)
	}
	for name, edit := range map[string][2]string{
		"a pointer the body lacks":   {"pointer: /Power/0/State", "pointer: /Power/1/State"},
		"an index that is no number": {"pointer: /Power/0/State", "pointer: /Power/x/State"},
		"a pointer that is none":     {"pointer: /Power/0/State", "pointer: Power"},
		"an edit of a text":          {"path: /redfish/v1/Thing, pointer", "path: /redfish/v1/$metadata, pointer"},
	} {
		if err := treeOf(t, strings.Replace(machine, edit[0], edit[1], 1)).Shut(nil); err == nil {
			t.Errorf("%s: the host went off", name)
		}
	}
	before, rest, _ := strings.Cut(machine, "hostOff:\n")
	_, after, _ := strings.Cut(rest, "failures:\n")
	noOff := before + "failures:\n" + after
	if err := treeOf(t, noOff).Shut(nil); err == nil {
		t.Error("a machine of no host-off form went off")
	}
}

// FuzzTree holds a machine's tree to its word: whatever a machine file holds, if it reads and expands, its tree builds
// or is refused, and every answer it then makes is made without a panic.
func FuzzTree(f *testing.F) {
	f.Add([]byte(machine))
	f.Add([]byte(unanswering))
	f.Add([]byte(strings.Replace(machine, "ResourceAtUriUnauthorized", "NoSuchMessage", 1)))
	f.Add([]byte(strings.Replace(machine, "pointer: /Power/0/State", "pointer: /Power/9", 1)))
	f.Add([]byte(strings.Replace(machine, "first: [[WWW-Authenticate, x]]", "first: [[x]]", 1)))
	f.Fuzz(func(t *testing.T, data []byte) {
		m, err := roost.ReadMachine(data)
		if err != nil {
			return
		}
		x, err := m.Expand(nil)
		if err != nil {
			return
		}
		tree, err := build.New(x)
		if err != nil {
			return
		}
		for p, body := range tree.Files {
			r := build.Response{Status: 200, Body: body, Headers: tree.Head(p, body, at, drawn{})}
			for _, q := range []string{"", "$select=x", "$top=1", "only", "$expand=.($levels=2)"} {
				_, _, _ = tree.Reply(build.Request{Target: p, Query: q, Conditional: true}, tree.Files, r, at, drawn{})
			}
			_ = tree.Dated(p, r.Headers, at, drawn{})
		}
		_, _, _ = tree.Refused("/redfish/v1/x", at)
		_, _ = tree.Missing("/redfish/v1/x", at)
		for _, f := range tree.Failing {
			_ = tree.Error(f.Kind, f.Status, f.Body, at)
		}
		_ = tree.Shut([]byte("off"))
	})
}

// FuzzMachine holds a machine file to its word end to end: whatever it holds, it is refused quoting nothing, or it
// builds in every variant a run builds, one at a time, writing what is linear in what was read, in a bounded time; an
// error naming no Base registry message is the one thing the builder refuses.
func FuzzMachine(f *testing.F) {
	f.Add([]byte(machine))
	f.Add([]byte(unanswering))
	own, _ := filepath.Glob(filepath.Join(machines.Own(f), "machines", "*.yaml"))
	for _, p := range own {
		if data, err := os.ReadFile(p); err == nil {
			f.Add(data)
		}
	}
	for _, edit := range [][2]string{
		{"pointer: /Power/0/State", "pointer: /Power/9"}, {"Name: thing", "Name: True"}, {"Alpha: 1.50", "Alpha: 0x10"},
		{"path: /redfish/v1/Gone", "path: /redfish/v1/Thing"}, {"first: [[WWW-Authenticate, x]]", "first: [[x]]"},
		{"ResourceAtUriUnauthorized", "HUNTER2"}, {"family: plain", "family: plain\nidentity: &a []"},
	} {
		f.Add([]byte(strings.Replace(machine, edit[0], edit[1], 1)))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		start := time.Now()
		m, err := roost.ReadMachine(data)
		if err != nil {
			if strings.Contains(err.Error(), "HUNTER2") {
				t.Fatalf("refused quoting the file: %v", err)
			}
			return
		}
		for _, on := range append([][]string{nil}, variantsOf(m)...) {
			x, err := m.Expand(on)
			if err != nil {
				t.Fatalf("a machine read does not expand with %v: %v", on, err)
			}
			tree, err := build.New(x)
			if fmt.Sprint(err) == "build: an error naming no Base registry message" {
				return
			}
			if err != nil {
				t.Fatalf("a machine read does not build with %v: %v", on, err)
			}
			written := 0
			for p, body := range tree.Files {
				written += len(body)
				for _, h := range tree.Head(p, body, at, drawn{}) {
					written += len(h[0]) + len(h[1])
				}
			}
			for _, f := range tree.Failing {
				written += len(f.Body)
			}
			if written > 128*len(data)+64<<10 {
				t.Fatalf("a variant of a %d-byte machine wrote %d bytes", len(data), written)
			}
		}
		if took := time.Since(start); took > 5*time.Second {
			t.Fatalf("a %d-byte machine took %v to build", len(data), took)
		}
	})
}

// variantsOf is each switch of m on alone, as a run builds them.
func variantsOf(m *roost.Oracle) [][]string {
	var out [][]string
	for _, s := range m.Switches {
		out = append(out, []string{s})
	}
	return out
}
