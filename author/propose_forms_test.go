// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/format/capdir"
	"github.com/sineferro/roost/format/machinefile"
	"github.com/sineferro/roost/format/roostdir"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/redfish"
	"github.com/sineferro/roost/wire"
	"github.com/sineferro/tyto/author/authortest"
	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/ingest/importer"
	"go.yaml.in/yaml/v3"
)

// notDecoded is the part of the case that watches the decoder, which only the tagged build can do.
var notDecoded func(*testing.T)

func TestProposedForms(t *testing.T) {
	t.Run("T-ROOST-061", func(t *testing.T) {
		droppedCases(t)
		if notDecoded != nil {
			t.Run("a body over 4 KiB is judged before it is decoded", notDecoded)
		}
		t.Run("a header's value is proposed where it is a form, and blank or cut where it is not", func(t *testing.T) {
			for _, c := range []struct {
				name, value, want string
				whole             bool
			}{
				{"Content-Length", "99", "12", true},
				{"Date", "Fri, 02 Jan 2026 03:04:11 GMT", "", false},
				{"Date", "yesterday", "", false},
				{"content-type", "application/json; charset=utf-8", "application/json; charset=utf-8", true},
				{"Content-Type", "application/json; site=lab7", "", false},
				{"Content-Type", strings.Repeat("a", 64) + "/" + strings.Repeat("b", 64) + "; charset=" + strings.Repeat("c", 64),
					strings.Repeat("a", 64) + "/" + strings.Repeat("b", 64) + "; charset=" + strings.Repeat("c", 64), true},
				{"Content-Type", strings.Repeat("a", 65) + "/json", "", false},
				{"Content-Type", "application/" + strings.Repeat("b", 65), "", false},
				{"Content-Type", "application/json; charset=" + strings.Repeat("c", 65), "", false},
				{"OData-Version", "4.0", "4.0", true},
				{"OData-Version", "lab7", "", false},
				{"WWW-Authenticate", "Basic", "Basic", true},
				{"WWW-Authenticate", `Basic realm="lab7"`, "Basic", false},
				{"WWW-Authenticate", `"lab7"`, "", false},
				{"Cache-Control", "no-cache, max-age=0", "no-cache, max-age=0", true},
				{"X-Frame-Options", "SAMEORIGIN", "SAMEORIGIN", true},
				{"Server", "lab7", "", false},
			} {
				if got, whole := formedValue(c.name, c.value, 12); got != c.want || whole != c.whole {
					t.Errorf("%s: %q gives %q, %v, want %q, %v", c.name, c.value, got, whole, c.want, c.whole)
				}
			}
		})
		t.Run("a header whose name is past the bound is cut, and said to be", func(t *testing.T) {
			long := strings.Repeat("X", 65)
			hs := []wire.Header{{Name: long, Value: "1"}, {Name: "OData-Version", Value: "4.0"}}
			got, notes, _ := stating(headsOf(hs, 0), nil, false, 0)
			if len(got) != 1 || len(notes) != 1 || strings.Contains(notes[0], long) {
				t.Errorf("stating = %v, %v; want the long name cut and said without its text", got, notes)
			}
		})
		t.Run("a body keeps its members and forms, its other texts blank", func(t *testing.T) {
			for _, c := range []struct{ name, body, want string }{
				{"an error", `{"error":{"code":"Base.1.4.0.GeneralError","message":"lab7 failed","@Message.ExtendedInfo":` +
					`[{"@odata.type":"#Message.v1_1_1.Message","MessageId":"Base.1.4.Unauthorized","Severity":"Critical",` +
					`"MessageArgs":["/x",2],"Ok":true,"None":null}]}}`,
					`{"error":{"code":"Base.1.4.0.GeneralError","message":"","@Message.ExtendedInfo":[{"@odata.type":` +
						`"#Message.v1_1_1.Message","MessageId":"Base.1.4.Unauthorized","Severity":"Critical",` +
						`"MessageArgs":["",0],` +
						`"Ok":true,"None":null}]}}`},
				{"a registry's name past its bound", `{"code":"` + strings.Repeat("Lab", 20) + `.1.4.0.GeneralError"}`,
					`{"code":""}`},
				{"a type past the bound", `{"@odata.type":"#` + strings.Repeat("Lab", 20) + `.Lab"}`, `{"@odata.type":""}`},
				{"a dotted name that is no registry's", `{"host":"lab7.example.net","id":"Base.x.GeneralError"}`,
					`{"host":"","id":""}`},
				{"the empty object", `{}`, `{}`},
				{"html is no object", `<html>lab7</html>`, ""},
				{"none", ``, ""},
				{"over 4 KiB", `{"a":"` + strings.Repeat("x", 4<<10) + `"}`, ""},
			} {
				got, notes := formedBody([]byte(c.body))
				if got != c.want || (c.want == "" && c.body != "") != (len(notes) == 1) {
					t.Errorf("%s: %q, %v, want %q", c.name, got, notes, c.want)
				}
			}
			long := strings.Repeat("Lab", 22)
			if got, notes := formedBody([]byte(`{"a":{"` + long + `":"x"}}`)); got != "" || len(notes) != 1 ||
				strings.Contains(notes[0], long) {
				t.Errorf("a member's name past the bound: %q, %v; want the body left to be written", got, notes)
			}
		})
		t.Run("codes and message ids are proposed as the registry prefix they all follow, or judged", func(t *testing.T) {
			for _, c := range []struct {
				names []string
				want  string
			}{
				{[]string{"Base.1.4.0.GeneralError"}, "Base.1.4.0."},
				{[]string{"Base.1.4.ResourceA", "Base.1.4.ResourceB"}, "Base.1.4."},
				{[]string{"Base.1.4.0.A", "Base.1.5.0.B"}, ""},
				{[]string{"GeneralError"}, ""},
				{[]string{strings.Repeat("Lab", 20) + ".1.4.0.A"}, ""},
				{nil, ""},
			} {
				v, notes := prefixed(c.names, "codes")
				got, _ := v.(Map)
				if c.want == "" && (v != nil || len(notes) != 1) || c.want != "" && (len(got) != 2 || got[0].Val != c.want) {
					t.Errorf("%v: %v, %v, want %q", c.names, v, notes, c.want)
				}
			}
		})
		t.Run("a page is a typed collection's members with a link to the next", func(t *testing.T) {
			const typed = `"@odata.type":"#LogEntryCollection.LogEntryCollection",`
			first := `{` + typed + `"Members":[],"Members@odata.nextLink":"/x?$skip=1"}`
			if got := pagedType(importer.Resource{Body: []byte(first), Defect: redfish.DuplicateName}); got != "" {
				t.Errorf("a broken body: %q, want it not read", got)
			}
			for _, c := range []struct{ name, body, want string }{
				{"a first page", first, "LogEntryCollection"},
				{"the last page", `{` + typed + `"Members":[]}`, ""},
				{"a link with no members", `{` + typed + `"Members@odata.nextLink":"/x?$skip=1"}`, ""},
				{"members of no type", `{"Members":[],"Members@odata.nextLink":"/x?$skip=1"}`, ""},
				{"a link that is no text", `{` + typed + `"Members":[],"Members@odata.nextLink":1}`, ""},
				{"a type that is no OData type", `{"@odata.type":"#LogEntryCollection.Lab7 host","Members":[],` +
					`"Members@odata.nextLink":"/x?$skip=1"}`, ""},
			} {
				if got := pagedType(importer.Resource{Body: []byte(c.body)}); got != c.want {
					t.Errorf("%s: %q, want %q", c.name, got, c.want)
				}
			}
		})
		t.Run("a signal's name is numbered past those taken, and a pattern that takes every number ends the search",
			func(t *testing.T) {
				taken := map[string]bool{"chassis.chassis-1-a": true, "chassis.chassis-1-a-2": true}
				if got, ok := signalName("/redfish/v1/Chassis/1#/A", func(id string) bool { return taken[id] }); !ok ||
					got != "chassis.chassis-1-a-3" {
					t.Errorf("signalName = %q, %v; want the first free number", got, ok)
				}
				if got, ok := signalName("/redfish/v1/Chassis/1#/A", func(string) bool { return true }); ok || got != "" {
					t.Errorf("signalName with every name taken = %q, %v; want none", got, ok)
				}
			})
		t.Run("the tags' form is their most common count, their case, and the digest most of them are", func(t *testing.T) {
			bodies := []string{`{"a":1}`, `{"a":2}`, `{"a":3}`}
			digest := func(path, body string, n int, withPath bool) string {
				return (&machinefile.ETag{Digits: n, WithPath: withPath}).Digest(path, []byte(body))
			}
			tagged := func(n int, withPath bool, form func(i int, tag string) string) []importer.Resource {
				var rs []importer.Resource
				for i, b := range bodies {
					p := fmt.Sprintf("/redfish/v1/R%d", i)
					rs = append(rs, importer.Resource{Path: p, Body: []byte(b),
						Headers: []importer.Header{{Name: "ETag", Value: form(i, digest(p, b, n, withPath))}}})
				}
				return rs
			}
			quoted := func(_ int, tag string) string { return `"` + tag + `"` }
			// of is so many answers, the first of them tagged with a digest of their body, the rest with none.
			of := func(n, digests, count int) []importer.Resource {
				var rs []importer.Resource
				for i := range count {
					b := fmt.Sprintf(`{"a":%d}`, i)
					tag := digest("", b, n, false)
					if i >= digests {
						tag = strings.Repeat("c0ffee01", 8)[:n]
					}
					rs = append(rs, importer.Resource{Path: "/r", Body: []byte(b),
						Headers: []importer.Header{{Name: "ETag", Value: `"` + tag + `"`}}})
				}
				return rs
			}
			drawn := "0123456789abcdef"
			for _, c := range []struct {
				name   string
				rs     []importer.Resource
				want   string
				judged int
				needs  []string
			}{
				{"every tag a digest of its body", tagged(16, false, quoted), "digits 16", 0, nil},
				{"of its path and body", tagged(12, true, quoted), "digits 12", 0, []string{"etag-with-path"}},
				{"most a digest, one drawn", tagged(16, false, func(i int, tag string) string {
					return `"` + map[bool]string{true: drawn, false: tag}[i == 2] + `"`
				}), "digits 16", 1, nil},
				{"one a digest, the rest drawn", tagged(16, false, func(i int, tag string) string {
					return `"` + map[bool]string{true: drawn, false: tag}[i > 0] + `"`
				}), "digits 16 seeded", 1, nil},
				{"half a digest", of(16, 2, 4), "digits 16", 1, nil},
				{"more than chance a digest, under half", of(16, 5, 11), "digits 16", 1, nil},
				{"under half a digest, of few digits", of(4, 5, 11), "digits 4 seeded", 1, nil},
				{"none a digest", of(16, 0, 4), "digits 16 seeded", 1, nil},
				{"upper case", tagged(16, false, func(_ int, tag string) string { return `"` + strings.ToUpper(tag) + `"` }),
					"digits 16 upper", 0, nil},
				{"cases mixed", tagged(16, false, func(i int, tag string) string {
					return `"` + map[bool]string{true: "ABCDEF0123456789", false: tag}[i == 0] + `"`
				}), "digits 16", 1, nil},
				{"weak and unquoted", tagged(16, false, func(i int, tag string) string {
					return map[bool]string{true: `W/"` + tag + `"`, false: tag}[i == 0]
				}), "digits 16", 0, []string{"etag-weak", "etag-unquoted"}},
				{"the tag in the body as in the head", []importer.Resource{{Path: "/r",
					Body: []byte(`{"@odata.etag":"\"abcd\""}`), Headers: []importer.Header{{Name: "ETag", Value: `"abcd"`}}}},
					"digits 4 seeded inBody header", 1, nil},
				{"the tag in the body in another form than the head's", []importer.Resource{{Path: "/r",
					Body: []byte(`{"@odata.etag":"W/\"abcd\""}`), Headers: []importer.Header{{Name: "ETag", Value: `"abcd"`}}}},
					"digits 4 seeded", 2, nil},
				{"no body to test the tags by", []importer.Resource{{Path: "/r",
					Headers: []importer.Header{{Name: "ETag", Value: `"abcd"`}}}}, "digits 4 seeded, by hand", 1, nil},
				{"a broken body is not read", []importer.Resource{{Path: "/r", Defect: "duplicate-name",
					Body:    []byte(`{"@odata.etag":"\"abcd\"","@odata.etag":"\"abcd\""}`),
					Headers: []importer.Header{{Name: "ETag", Value: `"abcd"`}}}, tagged(4, false, quoted)[0]},
					"digits 4", 0, nil},
				{"two counts of digits, as many each: the fewer digits", append(tagged(16, false, quoted)[:1],
					tagged(12, false, quoted)[1]), "digits 12", 1, nil},
				{"no hex tag", []importer.Resource{{Path: "/r", Headers: []importer.Header{{Name: "ETag", Value: `"x-y"`}}}},
					"", 1, nil},
			} {
				var v Map
				from, judged, needs := profile.Capture, []string{"no tag is hex"}, []string(nil)
				tally := newTally()
				for _, r := range c.rs {
					tally.add(r, header(r.Headers, "ETag"))
				}
				if len(tally.digits) > 0 {
					v, from, judged, needs = tally.form(tally.shows())
				}
				got := ""
				for _, m := range v {
					got += fmt.Sprintf(" %s", m.Key)
					switch m.Key {
					case "digits":
						got += fmt.Sprintf(" %d", m.Val)
					case "inBody":
						got += fmt.Sprintf(" %s", m.Val)
					}
				}
				if from == profile.Manual {
					got += ", by hand"
				}
				if strings.TrimSpace(got) != c.want || len(judged) != c.judged || !slices.Equal(needs, c.needs) {
					t.Errorf("%s: %q, %v, %v; want %q, %d judgements, %v", c.name, got, judged, needs, c.want, c.judged,
						c.needs)
				}
			}
		})
		t.Run("a not-found head is proposed where it is not the controller's own, without the headers a family refuses",
			func(t *testing.T) {
				hs := func(pairs ...string) []wire.Header {
					var out []wire.Header
					for i := 0; i+1 < len(pairs); i += 2 {
						out = append(out, wire.Header{Name: pairs[i], Value: pairs[i+1]})
					}
					return out
				}
				own := hs("Content-Type", "application/json", "Content-Length", "9", "OData-Version", "4.0", "Date", "x")
				var many []string
				for i := range 70 {
					many = append(many, fmt.Sprintf("X-H%d", i), "")
				}
				// headOf is the head proposed of the not-found answer headed probe in form f, and the judgements on it.
				headOf := func(probe, own []wire.Header, f profile.Form) (List, []string) {
					var hs []importer.Header
					for _, h := range probe {
						hs = append(hs, importer.Header{Name: h.Name, Value: h.Value})
					}
					sh := missedShapeOf(importer.Resource{Status: 404, Form: generate.FormClass(f), Headers: hs}, own)
					if sh.body != f.String() || (len(sh.heads) == 0) == (len(sh.own) == 0) {
						t.Errorf("shape %+v, want the form %s and one head", sh, f)
					}
					v, blank, _ := stating(sh.heads, nil, false, 0)
					return v, append(blank, sh.notes...)
				}
				if v, _ := headOf(hs("Content-Length", "0", "Date", "y", "Content-Type", "application/json"),
					hs("Content-Length", "9", "Date", "x"), profile.Redfish); v != nil {
					t.Errorf("an own head with no type, the type of the form after it: %v, want none", v)
				}
				var past []importer.Header
				for _, h := range hs(many...) {
					past = append(past, importer.Header{Name: h.Name, Value: h.Value})
				}
				if sh := missedShapeOf(importer.Resource{Status: 404, Form: importer.FormEmpty, Headers: past},
					hs(many...)); len(sh.own) != 64 || len(sh.notes) != 0 {
					t.Errorf("an own head past the bound: %d headers, %v; want it cut with no word, as it is not proposed",
						len(sh.own), sh.notes)
				}
				far := importer.Resource{Controller: "far", Headers: []importer.Header{{Name: "Content-Type",
					Value: "application/json"}, {Name: "Pragma", Value: "no-cache"}}}
				bmc := importer.Resource{Headers: []importer.Header{{Name: "Content-Type", Value: "application/json"},
					{Name: "OData-Version", Value: "4.0"}}}
				page := importer.Resource{Headers: []importer.Header{{Name: "Content-Type", Value: "text/html"}}}
				if got := ownHead([]importer.Resource{page, far, bmc}, "bmc"); len(got) != 2 || got[1].Name != "OData-Version" {
					t.Errorf("own head %v, want the BMC's first JSON answer's", got)
				}
				for _, c := range []struct {
					name   string
					probe  []wire.Header
					form   profile.Form
					want   string
					judged int
				}{
					{"another head", hs("Content-Length", "0", "Date", "y"), profile.Empty,
						"[[Content-Length 0] [Date ]]", 1},
					{"the own head, typed for the form", hs("Content-Length", "0", "OData-Version", "4.0", "Date", "y"),
						profile.Empty, "", 0},
					{"the own head of a Redfish error", own, profile.Redfish, "", 0},
					{"the own head of a page", hs("Content-Type", "text/html", "Content-Length", "9", "OData-Version", "4.0",
						"Date", "x"), profile.Page, "", 0},
					{"another type", hs("Content-Type", "application/json; charset=utf-8", "Content-Length", "9",
						"OData-Version", "4.0", "Date", "x"), profile.Redfish,
						"[[Content-Type application/json; charset=utf-8] [Content-Length 0] [OData-Version 4.0] [Date ]]", 1},
					{"headers a family refuses", hs("Content-Length", "0", "ETag", `"1"`, "Allow", "GET", "Link", "<x>",
						"Transfer-Encoding", "chunked"), profile.Empty, "[[Content-Length 0]]", 0},
					{"more headers than a head holds", hs(many...), profile.Empty, "", 2},
				} {
					v, judged := headOf(c.probe, own, c.form)
					got := ""
					if v != nil {
						got = fmt.Sprint(v)
					}
					if c.name == "more headers than a head holds" {
						if len(v) != 64 || len(judged) != c.judged {
							t.Errorf("%s: %d headers, %v; want 64, %d judgements", c.name, len(v), judged, c.judged)
						}
						continue
					}
					if got != c.want || len(judged) != c.judged {
						t.Errorf("%s: %s, %v; want %s, %d judgements", c.name, got, judged, c.want, c.judged)
					}
				}
			})
		t.Run("a role's path is proposed only where it names its parts as every unit of a model does", func(t *testing.T) {
			for p, want := range map[string]bool{
				"/redfish/v1/Systems/1": true, "/redfish/v1/Systems/System.Unit.1": true, "/redfish/v1/Chassis/Board_0": true,
				"/redfish/v1/UpdateService/FirmwareInventory/BMC": true, "/redfish/v1/Systems/437XR1138R2": false,
				"/redfish/v1/Chassis/1U": false, "/redfish/v1/Systems/SN123456": false,
				"/redfish/v1/Systems/node-07": false, "/redfish/v1/Systems/rack-x-12": false, "/redfish/v1/Systems/name12": false,
				"/redfish/v1/Systems/QWERTY": false, "/redfish/v1/Systems/deadbeef": false, "/redfish/v1/Chassis/GPU_7": true,
			} {
				if got := unitPath(p); got != want {
					t.Errorf("unitPath(%s) = %v, want %v", p, got, want)
				}
			}
		})
		t.Run("the marks proposed name the most answers with the fewest marks, and the answers they leave are counted",
			func(t *testing.T) {
				tagged := func(tag string, more ...answerer.Header) []answerer.Header {
					return append([]answerer.Header{{Name: "Content-Type", Value: "application/json; charset=utf-8"},
						{Name: "ETag", Value: tag}}, more...)
				}
				// A page with no content type, which no mark names.
				page := []answerer.Header{{Name: "Content-Length", Value: "0"}}
				for _, c := range []struct {
					name   string
					heads  [][]answerer.Header
					want   string
					judged string
				}{
					{"every answer by its tag", [][]answerer.Header{tagged(`"0123456789abcdef"`), tagged(`"fedcba9876543210"`)},
						"etag: 16\n", ""},
					{"a page no mark names", [][]answerer.Header{tagged(`"0123456789abcdef"`), tagged(`"fedcba9876543210"`),
						page}, "etag: 16\n", "1 answers keep no controller by these marks: say whose they are, " +
						"by the shape of their ETag: 1 none"},
					{"tags of two lengths: the more common", [][]answerer.Header{tagged(`"0123456789ab"`),
						tagged(`"0123456789abcdef"`), tagged(`"fedcba9876543210"`)}, "etag: 16\n",
						"1 quoted hex of 12 digits, which no marks state"},
					{"no mark at all", [][]answerer.Header{{{Name: "ETag", Value: `"0123456789abcdef"`}}}, "",
						"share no mark: name their controllers and the marks of each, by the shape of their ETag: 1 quoted"},
				} {
					v, judged := fingerprintOf(c.heads)
					got := ""
					if v != nil {
						got = string(Emit(v))
					}
					if got != c.want || (c.judged == "") != (len(judged) == 0) ||
						len(judged) > 0 && !strings.Contains(judged[0], c.judged) {
						t.Errorf("%s: %q, %v; want %q judged %q", c.name, got, judged, c.want, c.judged)
					}
				}
			})
		t.Run("a controller's own answers are read: its probe answer, and its not-found answers of another form",
			func(t *testing.T) {
				far := func(r importer.Resource) importer.Resource { r.Controller = "far"; return r }
				page := importer.Resource{Status: http.StatusNotFound, Form: importer.FormHTML}
				empty := importer.Resource{Status: http.StatusNotFound, Form: importer.FormEmpty}
				fails := []importer.Resource{page, far(empty), empty, far(empty), {Status: http.StatusGone,
					Form: importer.FormEmpty}}
				if got := otherForms(fails, "bmc", importer.FormHTML); got != 1 {
					t.Errorf("the BMC's not-found answers of another form: %d, want 1", got)
				}
				if got := otherForms(fails, "far", importer.FormHTML); got != 2 {
					t.Errorf("far's: %d, want 2", got)
				}
				bmc, other := page, far(empty)
				ps := []importer.Probe{{ID: capdir.ProbeUnknownPath, Answer: &other}, {ID: capdir.ProbeNoCredentials},
					{ID: capdir.ProbeUnknownPath, Answer: &bmc}}
				if got := probeOf(ps, capdir.ProbeUnknownPath, "bmc"); got != &bmc {
					t.Errorf("the BMC's probe answer: %+v, want its own", got)
				}
				if got := probeOf(ps, capdir.ProbeNoCredentials, "bmc"); got != nil {
					t.Errorf("a probe not answered: %+v, want none", got)
				}
			})
		t.Run("a broken body is declared only at a path a set can declare it at", func(t *testing.T) {
			const set = "platforms/p/controllers/bmc/L1.yaml"
			r, err := roostdir.Open(authortest.Empty(t))
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			for at, declared := range map[string]bool{"/redfish/v1/Managers/1": true, "/redfish/v1/Managers/": false,
				"/redfish/v1/Managers/1?$skip=1": true} {
				p := &proposer{o: &opened{name: "cap", roost: r, rep: importer.Report{Undeclared: []importer.Undeclared{
					{At: at, Breaks: redfish.DuplicateName, Answers: 1}}}, sets: bound{names: []held{{file: set}}}},
					docs: map[string]*yaml.Node{set: nil}}
				p.defect(Gap{Class: Defect, File: set, Pointer: shown(at), Count: 1})
				if len(p.out) != 1 || (p.out[0].Value != nil) != declared || (len(p.out[0].Judgements) == 0) != declared {
					t.Errorf("%s: %+v, want declared %v, else judged", at, p.out, declared)
				}
			}
		})
		t.Run("an error body's envelope is wrapped, direct, or neither", func(t *testing.T) {
			for _, c := range []struct {
				code string
				ids  []string
				want string
			}{
				{"Base.1.4.0.GeneralError", []string{"Base.1.4.InternalError"}, "wrapped"},
				{"Base.1.4.0.InternalError", []string{"Base.1.4.InternalError"}, "direct"},
				{"Base.1.4.0.GeneralError", []string{"Base.1.4.GeneralError"}, ""},
				{"Base.1.4.0.GeneralError", []string{"Base.1.4.A", "Base.1.4.B"}, ""},
				{"Base.1.4.0.GeneralError", nil, ""},
				{"", []string{"Base.1.4.A"}, ""},
			} {
				if got := envelopeOf(c.code, c.ids); got != c.want {
					t.Errorf("%s %v: %q, want %q", c.code, c.ids, got, c.want)
				}
			}
		})
	})
}

func FuzzFormedBody(f *testing.F) {
	for _, s := range []string{
		`{"error":{"code":"Base.1.4.0.GeneralError","message":"x","@Message.ExtendedInfo":[{"a":[1,"b"]}]}}`,
		`{"a":"<\u0000"}`, `<html/>`, ``, `{"a":1e999}`, `[1]`, `{"code":"Base.v1_4_0.GeneralError"}`} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		got, _ := formedBody(b)
		if got == "" {
			return
		}
		var v any
		dec := json.NewDecoder(strings.NewReader(got))
		dec.UseNumber()
		if err := dec.Decode(&v); err != nil || !forms(v) {
			t.Fatalf("formed %q is no JSON holding forms alone: %v", got, err)
		}
		if again, _ := formedBody([]byte(got)); again != got {
			t.Fatalf("formed again %q, not %q", again, got)
		}
	})
}

func FuzzFormedValue(f *testing.F) {
	for _, s := range [][2]string{{"Content-Type", "application/json"}, {"WWW-Authenticate", "Basic realm=\"x\""},
		{"Date", "Fri, 02 Jan 2026 03:04:11 GMT"}, {"OData-Version", "4.0\r\n"}, {"X", "y"}} {
		f.Add(s[0], s[1])
	}
	f.Fuzz(func(t *testing.T, name, value string) {
		got, whole := formedValue(name, value, 7)
		if strings.ContainsAny(got, "\r\n\x00") || len(got) > len(value) && got != "7" {
			t.Fatalf("%q: %q gives %q, which no header holds", name, value, got)
		}
		if whole && got != value && !strings.EqualFold(name, "content-length") {
			t.Fatalf("%q: %q gives %q, said to be the value whole", name, value, got)
		}
		if strings.EqualFold(name, "www-authenticate") && !strings.HasPrefix(value, got) {
			t.Fatalf("%q gives %q, which is not its scheme", value, got)
		}
	})
}

// forms says whether every text v holds is blank or a form.
func forms(v any) bool {
	switch v := v.(type) {
	case map[string]any:
		for _, x := range v {
			if !forms(x) {
				return false
			}
		}
	case []any:
		for _, x := range v {
			if !forms(x) {
				return false
			}
		}
	case string:
		return v == "" || registryID.MatchString(v) || odataType.MatchString(v) || severities[v]
	}
	return true
}

// droppedCases holds that a proposal says what it leaves rather than dropping it; it runs under the proposal forms'
// case.
func droppedCases(t *testing.T) {
	t.Run("a measure whose place a proposal cannot print is judged, not dropped", func(t *testing.T) {
		p := &proposer{o: &opened{sets: bound{names: []held{{file: "a.yaml"}}}}, rs: []generate.Resource{},
			qs: map[string]*generate.Quantity{}, docs: map[string]*yaml.Node{}}
		p.quantity(Gap{Class: Quantity, File: "a.yaml", Pointer: shown("/redfish/v1/Chassis/1#/Oem/A (B)"), Count: 1})
		if len(p.out) != 1 || p.out[0].Value != nil || len(p.out[0].Judgements) != 1 {
			t.Errorf("proposed %+v, want the measure judged", p.out)
		}
	})
	t.Run("gaps past the bound on a listing are said to be left, and count", func(t *testing.T) {
		dir := authortest.Roost(t, "plain", "cap")
		was := maxGaps
		t.Cleanup(func() { maxGaps = was })
		maxGaps = 1
		all, err := Propose(Request{Roost: dir, Capture: "cap"})
		if err != nil || len(all) != 1 || all[0].More == 0 ||
			!strings.Contains(all[0].Text(), fmt.Sprintf("\n# more: cap %d gaps past the bound", all[0].More)) {
			t.Errorf("Propose = %+v, %v; want the gaps past the bound said", all, err)
		}
		maxGaps = was
		if all, err := Propose(Request{Roost: dir, Capture: "cap"}); err != nil || all[0].More != 0 ||
			strings.Contains(all[0].Text(), "# more:") {
			t.Errorf("Propose = %+v, %v; want nothing said past a bound not reached", all, err)
		}
	})
}
