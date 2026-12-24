// SPDX-License-Identifier: BSD-3-Clause

package importer_test

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/ingest/importer"
)

// withHeader is a native answer of {} with its header name set to value alone.
func withHeader(path, name, value string) rec {
	r := native(path, `{}`)
	r.headers = append(slices.DeleteFunc(r.headers, func(h answerer.Header) bool { return h.Name == name }),
		answerer.Header{Name: name, Value: value})
	return r
}

// linking is a body whose @odata.id is id, linking each of links.
func linking(id string, links ...string) string {
	var b strings.Builder
	fmt.Fprintf(&b, `{"@odata.id": %q`, id)
	for i, l := range links {
		fmt.Fprintf(&b, `, "L%d": {"@odata.id": %q}`, i, l)
	}
	return b.String() + "}"
}

// slashPair is p answered in both slash forms, each body naming its form.
func slashPair(p string) []rec {
	return []rec{native(p, `{"Name": "unslashed"}`), native(p+"/", `{"Name": "slashed"}`)}
}

func reversed(recs []rec) []rec {
	out := slices.Clone(recs)
	slices.Reverse(out)
	return out
}

func TestRecordStatus(t *testing.T) {
	t.Run("T-REPLAY-001", func(t *testing.T) {
		machines.Each(t, nil, legStatus)
		const partial = `{"@odata.id": "/redfish/v1/Systems/Partial", "Id": "Partial", ` +
			`"error": {"code": "Base.1.12.InternalError", "message": "x"}}`
		failures := []struct {
			r    rec
			form importer.BodyClass
		}{
			{failed(root+"/Gone", 404, "application/json", `{"error": {"code": "Base.1.12.ResourceNotFound"}}`),
				importer.FormRedfish},
			{failed(root+"/Fabrics/Fabric_0", 404, "text/html",
				"<html><head><title>404 Not Found</title></head><body><h1>404 Not Found</h1></body></html>\n"),
				importer.FormHTML},
			{failed(root+"/Chassis/Missing", 404, "", ""), importer.FormEmpty},
			{failed(root+"/Chassis/Typed", 404, "application/json", ""), importer.FormEmpty},
			{failed(root+"/PowerEquipment/PowerShelves/1", 404, "text/plain", "Not Found"), importer.FormText},
			{failed(root+"/Systems/Partial", 500, "application/json", partial), importer.FormRedfish},
			{failed(root+"/Chassis/NotReady", 503, "application/json",
				`{"error": {"code": "Base.1.12.ServiceNotReady"}}`), importer.FormRedfish},
			{failed(root+"/Chassis/1/Sensors/Faulted", 500, "application/json",
				`{"error": {"code": "Base.1.12.InternalError", "@Message.ExtendedInfo": [{"MessageId": `+
					`"Base.1.12.ResourceInStandby"}]}}`), importer.FormRedfish},
			{failed(root+"/Odd", 404, "application/json", `{"Id": "not an error"}`), importer.FormOther},
			{failed(root+"/Listed", 404, "application/json", `[{"error": {}}]`), importer.FormOther},
			{failed(root+"/Misnamed", 404, "application/json", "<html>404</html>"), importer.FormOther},
			{failed(root+"/Shouted", 404, "TEXT/HTML", "<HTML>404</HTML>"), importer.FormHTML},
			{failed(root+"/Bare", 404, "text/html; charset=iso-8859-1", "Not Found"), importer.FormHTML},
			{failed(root+"/Disguised", 404, "text/plain", "<html>404</html>"), importer.FormText},
			{failed(root+"/Moved", 301, "", ""), importer.FormEmpty},
			{failed(root+"/Early", 102, "", ""), importer.FormEmpty},
		}
		recs := []rec{native(root, serviceRoot)}
		for _, f := range failures {
			recs = append(recs, f.r)
		}
		s, _ := fromRecs(t, byMarked(), recs...)
		if got := paths(s.Resources()); !slices.Equal(got, []string{root}) {
			t.Errorf("resources %q, want the one 200 alone", got)
		}
		if r, _ := s.Resource(root); r.Form != "" {
			t.Errorf("a resource has the failure form %q", r.Form)
		}
		if got := paths(s.Failures()); len(got) != len(failures) || !slices.IsSorted(got) {
			t.Errorf("failures %q, want %d by path", got, len(failures))
		}
		for _, f := range failures {
			got, ok := find(s.Failures(), f.r.path)
			switch {
			case !ok:
				t.Errorf("%s: not imported as a failure", f.r.path)
				continue
			case got.Status != f.r.status:
				t.Errorf("%s: status %d, want %d", f.r.path, got.Status, f.r.status)
			case string(got.Body) != f.r.body:
				t.Errorf("%s: body %q, want the captured bytes", f.r.path, got.Body)
			case got.Form != f.form:
				t.Errorf("%s: form %q, want %q", f.r.path, got.Form, f.form)
			}
			if _, ok := s.Resource(f.r.path); ok {
				t.Errorf("%s: a %d answer is also a resource", f.r.path, f.r.status)
			}
		}
		t.Run("a blank body", func(t *testing.T) {
			recs := []rec{native(root, serviceRoot), failed(root+"/Blank", 404, "", "\n"),
				failed(root+"/Spaced", 404, "text/html", " \t\n")}
			s, _ := fromRecs(t, byMarked(), recs...)
			for _, p := range []string{root + "/Blank", root + "/Spaced"} {
				if f, ok := find(s.Failures(), p); !ok || f.Form != importer.FormEmpty {
					t.Errorf("%s: form %q (found %v), want empty", p, f.Form, ok)
				}
			}
		})
	})
}

func TestRecordHeaders(t *testing.T) {
	t.Run("T-REPLAY-002", func(t *testing.T) {
		machines.Each(t, nil, legHeaders)
		twice := func(path, name string, values ...string) rec {
			r := native(path, `{}`)
			r.headers = slices.DeleteFunc(r.headers, func(h answerer.Header) bool { return h.Name == name })
			for _, v := range values {
				r.headers = append(r.headers, answerer.Header{Name: name, Value: v})
			}
			return r
		}
		cases := []struct {
			r      rec
			name   string
			values []string
			merged bool
		}{
			{twice(root+"/Systems/RELAY_Board_0", "Allow", "GET", "PATCH"), "Allow", []string{"GET", "PATCH"}, true},
			{twice(root+"/Systems/RELAY_Board_1", "Allow", "GET", "GET"), "Allow", []string{"GET", "GET"}, true},
			{twice(root+"/Chassis/1", "Link", "</a>; rel=describedby", "</a>; rel=describedby"), "Link",
				[]string{"</a>; rel=describedby", "</a>; rel=describedby"}, true},
			{twice(root+"/Chassis/2", "Allow", "GET, PATCH"), "Allow", []string{"GET, PATCH"}, false},
			{twice(root+"/Chassis/3", "Allow", "GET, PATCH, GET, PATCH"), "Allow", []string{"GET, PATCH, GET, PATCH"}, false},
			{twice(root+"/Chassis/4", "Allow", "GET, PATCH, "), "Allow", []string{"GET, PATCH, "}, false},
			{twice(root+"/Chassis/5", "X-Empty", ""), "X-Empty", []string{""}, false},
		}
		var recs []rec
		for _, c := range cases {
			recs = append(recs, c.r)
		}
		s, _ := fromRecs(t, byMarked(), recs...)
		for _, c := range cases {
			got, ok := s.Resource(c.r.path)
			if !ok {
				t.Errorf("%s: not imported", c.r.path)
				continue
			}
			var values []string
			for _, h := range got.Headers {
				if h.Name == c.name {
					values = append(values, h.Value)
				}
			}
			if !slices.Equal(values, c.values) {
				t.Errorf("%s: %s kept as %q, want each as it arrived, %q", c.r.path, c.name, values, c.values)
			}
			if got.Merged != c.merged {
				t.Errorf("%s: merged %v, want %v", c.r.path, got.Merged, c.merged)
			}
		}
	})
}

func TestRecordBody(t *testing.T) {
	t.Run("T-REPLAY-003", func(t *testing.T) {
		machines.Each(t, nil, legBodies)
		const big = "1152921504606846976" // 2^60, past a float64's exact integers
		bodies := map[string]string{
			root + "/Chassis/1/Sensors/Temp": `{"Reading":12.0,"Big":` + big + `,"List":[1.0,2,3.50]}`,
			root + "/Chassis/1/Sensors/Fan": "{\n    \"Reading\": 12.0,\n    \"Big\": " + big +
				",\n    \"Nested\": {\n        \"A\": [\n            1.0\n        ]\n    }\n}",
			root + "/Chassis/1/Sensors/Odd":  "{ \"Reading\" :12.0 , \"Big\":" + big + " }\n\t",
			root + "/Chassis/1/Sensors/Same": `{"Reading":12.0,"Big":` + big + `,"List":[1.0,2,3.50]}` + "\n",
		}
		var recs []rec
		for _, p := range slices.Sorted(maps.Keys(bodies)) {
			recs = append(recs, native(p, bodies[p]))
		}
		s, _ := fromRecs(t, byMarked(), recs...)
		for p, want := range bodies {
			got, ok := s.Resource(p)
			if !ok {
				t.Errorf("%s: not imported", p)
				continue
			}
			if !bytes.Equal(got.Body, []byte(want)) {
				t.Errorf("%s: body %q, want the file's bytes %q", p, got.Body, want)
			}
		}
		a, _ := s.Resource(root + "/Chassis/1/Sensors/Temp")
		b, _ := s.Resource(root + "/Chassis/1/Sensors/Same")
		if bytes.Equal(a.Body, b.Body) {
			t.Errorf("bodies that differ by a trailing newline were stored alike")
		}
	})
}

// slashCase is a dump of slash pairs, and what it keeps: each alias to its kept path, each kept path to its body.
type slashCase struct {
	name    string
	recs    []rec
	aliases map[string]string
	bodies  map[string]string
}

func TestRecordFragments(t *testing.T) {
	t.Run("T-REPLAY-004", func(t *testing.T) {
		cases := []slashCase{
			{"the root links a slashed form",
				slices.Concat([]rec{native(root, linking(root, root+"/Systems/", root+"/Chassis"))},
					slashPair(root+"/Systems"), slashPair(root+"/Chassis")),
				map[string]string{root + "/Systems": root + "/Systems/", root + "/Chassis/": root + "/Chassis"},
				map[string]string{root + "/Systems/": "slashed", root + "/Chassis": "unslashed"}},
			{"the root links itself slashed",
				[]rec{native(root, linking(root+"/")), native(root+"/", linking(root+"/"))},
				map[string]string{root + "/": root}, map[string]string{root: root}},
			{"a pair the root does not link",
				append([]rec{native(root, linking(root))}, slashPair(root+"/Managers")...),
				map[string]string{root + "/Managers/": root + "/Managers"},
				map[string]string{root + "/Managers": "unslashed"}},
			{"a pair the root links in both forms",
				append([]rec{native(root, linking(root, root+"/Managers/", root+"/Managers"))}, slashPair(root+"/Managers")...),
				map[string]string{root + "/Managers/": root + "/Managers"},
				map[string]string{root + "/Managers": "unslashed"}},
		}
		for _, c := range cases {
			for _, order := range []string{"in order", "reversed"} {
				t.Run(c.name+", "+order, func(t *testing.T) {
					recs := c.recs
					if order == "reversed" {
						recs = reversed(recs)
					}
					s, _ := fromRecs(t, byMarked(), recs...)
					want := slices.Sorted(maps.Keys(c.bodies))
					if !slices.Contains(want, root) {
						want = slices.Insert(want, 0, root)
					}
					if got := paths(s.Resources()); !slices.Equal(got, want) {
						t.Errorf("resources %q, want %q", got, want)
					}
					for kept, body := range c.bodies {
						if r, _ := s.Resource(kept); !strings.Contains(string(r.Body), body) {
							t.Errorf("%s: body %q, want the %s form's", kept, r.Body, body)
						}
					}
					for alias, kept := range c.aliases {
						if got, ok := s.Alias(alias); !ok || got != kept {
							t.Errorf("alias %s: %q, %v, want %q", alias, got, ok, kept)
						}
					}
				})
			}
		}
		t.Run("fragments and near misses", func(t *testing.T) {
			recs := []rec{
				native(root, serviceRoot),
				native(root+"/Chassis/1", `{"Id": "1"}`),
				native(root+"/Chassis/1#/Thermal", `{"Id": "1"}`),
				native(root+"/Managers/1#/Links", `{"Id": "1"}`),
				native(root+"/Chassis/2", `{"Id": "2"}`),
				native(root+"/Chassis/2//", `{"Id": "2"}`),
			}
			s, _ := fromRecs(t, byMarked(), recs...)
			want := []string{root, root + "/Chassis/1", root + "/Chassis/2", root + "/Chassis/2//"}
			if got := paths(s.Resources()); !slices.Equal(got, want) {
				t.Errorf("resources %q, want %q", got, want)
			}
			for _, p := range []string{root + "/Chassis/1", root + "/Chassis/1#/Thermal", root + "/Managers/1",
				root + "/Chassis/2//", root + "/Chassis/2"} {
				if got, ok := s.Alias(p); ok {
					t.Errorf("%s: an alias of %q, though no slash pair answered", p, got)
				}
			}
			for _, r := range append(s.Resources(), s.Failures()...) {
				if strings.Contains(r.Path, "#") {
					t.Errorf("fragment %s kept", r.Path)
				}
			}
		})
	})
}

func TestRecordSessionsAndLogs(t *testing.T) {
	t.Run("T-REPLAY-005", func(t *testing.T) {
		const sessions = root + "/SessionService/Sessions"
		collection := func(typ, count string, members int) string {
			var m []string
			for i := range members {
				m = append(m, fmt.Sprintf(`{"@odata.id": "/x/%d"}`, i))
			}
			return fmt.Sprintf(`{%s"Members@odata.count": %s, "Members": [%s]}`, typ, count, strings.Join(m, ", "))
		}
		const logType = `"@odata.type": "#LogEntryCollection.LogEntryCollection", `
		truncated := map[string]bool{
			root + "/Managers/1/LogServices/Log1/Entries": true,
			root + "/Systems/1/LogServices/SEL/Entries":   false,
			root + "/Chassis":                             false,
			root + "/Oem/History":                         true,
			root + "/Systems/1/LogServices/Event/Entries": true,
			root + "/Systems/1/LogServices/A/Entries":     false,
			root + "/Systems/1/LogServices/B/Entries":     false,
			root + "/Systems/1/LogServices/C/Entries":     false,
			sessions: false,
		}
		recs := []rec{
			native(root+"/SessionService", `{"Sessions": {"@odata.id": "/redfish/v1/SessionService/Sessions"}}`),
			native(sessions, `{"Members@odata.count": 2, "Members": [{"@odata.id": "/redfish/v1/SessionService/Sessions/a1"}, `+
				`{"@odata.id": "/redfish/v1/SessionService/Sessions/b2"}]}`),
			failed(sessions+"/a1", 404, "application/json", `{"error": {"code": "Base.1.12.ResourceNotFound"}}`),
			native(sessions+"/b2", `{"Id": "b2", "UserName": "crawler"}`),
			native(sessions+"/b2/Extra", `{}`),
			native(root+"/Managers/1/LogServices/Log1/Entries", collection(logType, "10", 2)),
			native(root+"/Systems/1/LogServices/SEL/Entries", collection(logType, "2", 2)),
			native(root+"/Chassis", collection("", "5", 1)),
			native(root+"/Oem/History", collection(logType, "3", 1)),
			native(root+"/Systems/1/LogServices/Event/Entries", collection("", "3", 1)),
			native(root+"/Systems/1/LogServices/A/Entries", collection(logType, `"9"`, 1)),
			native(root+"/Systems/1/LogServices/B/Entries", collection(logType, `{"n": 9}`, 1)),
			native(root+"/Systems/1/LogServices/C/Entries", collection(logType, "-4", 1)),
		}
		s, _ := fromRecs(t, byMarked(), recs...)
		want := append(slices.Collect(maps.Keys(truncated)), root+"/SessionService", sessions+"/b2/Extra")
		slices.Sort(want)
		if got := paths(s.Resources()); !slices.Equal(got, want) {
			t.Errorf("resources %q, want %q", got, want)
		}
		for _, r := range append(s.Resources(), s.Failures()...) {
			if rest, ok := strings.CutPrefix(r.Path, sessions+"/"); ok && !strings.Contains(rest, "/") {
				t.Errorf("session record %s kept", r.Path)
			}
		}
		for p, cut := range truncated {
			if r, ok := s.Resource(p); !ok || r.Truncated != cut {
				t.Errorf("%s: truncated %v (found %v), want %v", p, r.Truncated, ok, cut)
			}
		}
		t.Run("the collection served slashed", func(t *testing.T) {
			s, _ := fromRecs(t, byMarked(), native(sessions+"/", `{"Members": []}`))
			if _, ok := s.Resource(sessions + "/"); !ok {
				t.Errorf("the session collection, slashed, was dropped as a session: %q", paths(s.Resources()))
			}
		})
	})
}

func TestRecordAnswering(t *testing.T) {
	t.Run("T-REPLAY-006", func(t *testing.T) {
		machines.Each(t, []string{"relay", "host-off"}, legAnswering)
		disagreeing := relayed(root+"/Systems/RELAY_Board_0/Processors/GPU_1", `{}`)
		disagreeing.headers = append(disagreeing.headers[:3], answerer.Header{Name: "Content-Type", Value: jsonCharset})
		badFailure := disagreeing
		badFailure.path, badFailure.status = root+"/Systems/RELAY_Board_0/Processors/GPU_2", 500
		want := map[string]answerer.ID{
			root + "/Systems/1":                                      answerer.BMC,
			root + "/Systems/RELAY_Board_0":                          relayCtl,
			root + "/Chassis/RELAY_ACC_1":                            relayCtl,
			root + "/UpdateService/FirmwareInventory/RELAY_FW_ACC_1": answerer.BMC,
			root + "/Chassis/RELAY_Chassis_0":                        answerer.BMC,
			root + "/Chassis/2":                                      relayCtl,
			disagreeing.path:                                         answerer.Unknown,
		}
		recs := []rec{
			native(root+"/Systems/1", `{"Id":"1"}`),
			relayed(root+"/Systems/RELAY_Board_0", `{"Id":"RELAY_Board_0"}`),
			relayed(root+"/Chassis/RELAY_ACC_1", `{"Id":"RELAY_ACC_1"}`),
			stub(root+"/UpdateService/FirmwareInventory/RELAY_FW_ACC_1", "{\n  \"Id\": \"RELAY_FW_ACC_1\"\n}"),
			native(root+"/Chassis/RELAY_Chassis_0", `{"Id":"RELAY_Chassis_0"}`),
			relayed(root+"/Chassis/2", `{"Id":"2"}`),
			disagreeing,
			badFailure,
		}
		s, rep := fromRecs(t, byMarked(), recs...)
		for p, c := range want {
			if r, ok := s.Resource(p); !ok || r.Controller != c {
				t.Errorf("%s: answered by %q (found %v), want %q", p, r.Controller, ok, c)
			}
		}
		if rep.Unknown != 1 {
			t.Errorf("%d unknown fingerprints reported, want the one resource's", rep.Unknown)
		}
	})
}

func TestRecordHostState(t *testing.T) {
	t.Run("T-REPLAY-007", func(t *testing.T) {
		machines.Each(t, nil, legHostState)
		on := []rec{
			native(root+"/Systems", `{"Members": [{"@odata.id": "/redfish/v1/Systems/1"}]}`),
			native(root+"/Systems/1", `{"Id": "1", "PowerState": "On"}`),
			relayed(root+"/Systems/RELAY_Board_0", `{"Id":"RELAY_Board_0","PowerState":"On"}`),
			native(root+"/Systems/1/Bios", `{"PowerState": "Off"}`),
			native(root+"/Chassis/1", `{"PowerState": "Off"}`),
			failed(root+"/Systems/9", 500, "application/json", `{"PowerState": "Off", "error": {}}`),
		}
		off := []rec{
			native(root+"/Systems/1", "{\n  \"PowerState\": \"Off\"\n}"),
			native(root+"/Systems/2", `{"Id": "2"}`),
			native(root+"/Systems/3", `{"PowerState": 1}`),
			native(root+"/Systems/4", `not json "PowerState": "On"`),
		}
		for _, c := range []struct {
			name string
			recs []rec
			want map[string]string
		}{
			{"host on", on, map[string]string{root + "/Systems/1": "On", root + "/Systems/RELAY_Board_0": "On"}},
			{"host off", off, map[string]string{root + "/Systems/1": "Off"}},
		} {
			s, _ := fromRecs(t, byMarked(), c.recs...)
			if got := s.HostState(); !maps.Equal(got, c.want) {
				t.Errorf("%s: host state %v, want %v", c.name, got, c.want)
			}
		}
	})
}

// A path answered more than once keeps its last answer, whether it succeeded or failed; a slash form that failed beside
// one that answered is a failure of its own, and no pair.
func TestRecordRepeats(t *testing.T) {
	recs := []rec{
		native(root, serviceRoot),
		native(root+"/Chassis/1", `{"Name": "first"}`),
		native(root+"/Chassis/1", `{"Name": "last"}`),
		native(root+"/Chassis/2", `{"Name": "first"}`),
		failed(root+"/Chassis/2", 503, "", ""),
		failed(root+"/Chassis/3", 503, "", ""),
		native(root+"/Chassis/3", `{"Name": "last"}`),
		native(root+"/Managers", `{"Name": "unslashed"}`),
		failed(root+"/Managers/", 404, "", ""),
		failed(root+"/Fabrics", 404, "", ""),
		native(root+"/Fabrics/", `{"Name": "slashed"}`),
	}
	s, _ := fromRecs(t, byMarked(), recs...)
	want := []string{root, root + "/Chassis/1", root + "/Chassis/3", root + "/Fabrics/", root + "/Managers"}
	if got := paths(s.Resources()); !slices.Equal(got, want) {
		t.Errorf("resources %q, want %q", got, want)
	}
	for _, p := range []string{root + "/Chassis/1", root + "/Chassis/3"} {
		if r, _ := s.Resource(p); !strings.Contains(string(r.Body), "last") {
			t.Errorf("%s: body %q, want the last answer's", p, r.Body)
		}
	}
	if got, want := paths(s.Failures()), []string{root + "/Chassis/2", root + "/Fabrics", root + "/Managers/"}; !slices.Equal(
		got, want) {
		t.Errorf("failures %q, want %q", got, want)
	}
	for _, p := range []string{root + "/Managers", root + "/Managers/", root + "/Fabrics", root + "/Fabrics/"} {
		if got, ok := s.Alias(p); ok {
			t.Errorf("%s: an alias of %q, though only one form answered", p, got)
		}
	}
}

// A pair is formed only of two forms that both answered: the service root keeps its unslashed form only when that
// answered, and a root answered only slashed still names the form its links use.
func TestSlashPairs(t *testing.T) {
	for _, c := range []struct {
		name               string
		recs               []rec
		resources, failure []string
		aliases            map[string]string
	}{
		{"the root failed unslashed", []rec{failed(root, 404, "", ""), native(root+"/", serviceRoot)},
			[]string{root + "/"}, []string{root}, nil},
		{"both forms failed", []rec{native(root, serviceRoot), failed(root+"/Gone", 404, "", ""),
			failed(root+"/Gone/", 500, "", "")}, []string{root}, []string{root + "/Gone", root + "/Gone/"}, nil},
		{"a root answered only slashed links a slashed form",
			append([]rec{native(root+"/", linking(root+"/", root+"/Systems/"))}, slashPair(root+"/Systems")...),
			[]string{root + "/", root + "/Systems/"}, nil, map[string]string{root + "/Systems": root + "/Systems/"}},
		{"a root whose own id names a slashed form",
			append([]rec{native(root, linking(root+"/Systems/"))}, slashPair(root+"/Systems")...),
			[]string{root, root + "/Systems"}, nil, map[string]string{root + "/Systems/": root + "/Systems"}},
		{"a form with two slashes beside one with one",
			[]rec{native(root, serviceRoot), native(root+"/Chassis/", `{}`), native(root+"/Chassis//", `{}`)},
			[]string{root, root + "/Chassis/", root + "/Chassis//"}, nil, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, _ := fromRecs(t, byMarked(), c.recs...)
			if got := paths(s.Resources()); !slices.Equal(got, c.resources) {
				t.Errorf("resources %q, want %q", got, c.resources)
			}
			if got := paths(s.Failures()); !slices.Equal(got, c.failure) {
				t.Errorf("failures %q, want %q", got, c.failure)
			}
			for _, r := range c.recs {
				for _, p := range []string{r.path, r.path + "/", strings.TrimSuffix(r.path, "/")} {
					got, ok := s.Alias(p)
					if want, aliased := c.aliases[p]; ok != aliased || got != want {
						t.Errorf("%s: alias %q (%v), want %q (%v)", p, got, ok, want, aliased)
					}
				}
			}
		})
	}
}

// PowerState is taken only as one of the schema's values; anything else leaves the system's state absent.
func TestRecordPowerStates(t *testing.T) {
	var recs []rec
	want := map[string]string{}
	for i, v := range []string{"On", "Off", "PoweringOn", "PoweringOff", "Paused"} {
		p := fmt.Sprintf("%s/Systems/%d", root, i)
		recs, want[p] = append(recs, native(p, `{"PowerState": "`+v+`"}`)), v
	}
	for i, body := range []string{`{"PowerState": "on"}`, `{"PowerState": "Reset"}`, `{"PowerState": ""}`,
		`{"PowerState": "On "}`, `{"PowerState": "` + canary + `"}`} {
		recs = append(recs, native(fmt.Sprintf("%s/Systems/x%d", root, i), body))
	}
	s, _ := fromRecs(t, byMarked(), recs...)
	if got := s.HostState(); !maps.Equal(got, want) {
		t.Errorf("host state %v, want %v", got, want)
	}
}

// A session the crawler made is a direct child of the standard collection, or of the one the root names when that is a
// session collection it answered, each segment compared decoded and without case; nothing deeper is dropped, and a root
// that names anything else is not followed.
func TestRecordSessionCollection(t *testing.T) {
	rootNaming := func(sessions string) rec {
		return native(root, `{"@odata.id": "/redfish/v1", "Links": {"Sessions": {"@odata.id": `+quoted(sessions)+`}}}`)
	}
	const other, std = root + "/AccountService/Sessions", root + "/SessionService/Sessions"
	const typed = `{"@odata.type": "#SessionCollection.SessionCollection", "Members": []}`
	standard := []string{std + "/b2", root + "/sessionservice/SESSIONS/c3", root + "/SessionService/%53essions/d4"}
	named := append([]string{other + "/a1"}, standard...)
	for _, c := range []struct {
		name, sessions string
		collection     rec
		dropped        []string
	}{
		{"another session collection", other, native(other, typed), named},
		{"another session collection, slashed", other + "/", native(other, typed), named},
		{"a collection of no session type", other, native(other, `{"Members": []}`), standard},
		{"a collection that failed", other, failed(other, 404, "application/json", typed), standard},
		{"the root itself", root, native(other, typed), standard},
		{"a path outside the root", "/other/Sessions", native(other, typed), standard},
		{"a query", other + "?x=1", native(other, typed), standard},
		{"another service", "https://bmc.example" + other, native(other, typed), standard},
		{"past its cap", root + "/" + strings.Repeat("S", 1024), native(other, typed), standard},
	} {
		t.Run(c.name, func(t *testing.T) {
			recs := []rec{rootNaming(c.sessions), c.collection, native(other+"/a1", `{"Id": "a1"}`),
				native(other+"/a1/Extra", `{}`), native(root+"/Systems", `{"@odata.type": "#ComputerSystemCollection.C"}`),
				native(root+"/Systems/1", `{}`), native(std, typed), native(std+"/b2/Deep", `{}`)}
			for _, p := range standard {
				recs = append(recs, native(p, `{}`))
			}
			s, _ := fromRecs(t, byMarked(), recs...)
			var want []string
			for _, r := range recs {
				if r.status/100 == 2 && !slices.Contains(c.dropped, r.path) {
					want = append(want, r.path)
				}
			}
			slices.Sort(want)
			if got := paths(s.Resources()); !slices.Equal(got, want) {
				t.Errorf("resources %q, want %q", got, want)
			}
		})
	}
}

// Report.Unknown counts every 2xx answer kept with no answering controller, a query's answer as much as a resource.
func TestUnknownQueries(t *testing.T) {
	odd := relayed(root+"/Chassis?$top=1", `{}`)
	odd.headers = append(odd.headers, answerer.Header{Name: "X-Pad", Value: "1"})
	odd.headers[1].Value = `"not-hex"`
	recs := []rec{native(root, serviceRoot), native(root+"/Chassis", `{}`), odd,
		failed(root+"/Gone?$top=1", 404, "", "")}
	for _, c := range []struct {
		name string
		opts importer.Options
		want int
	}{
		{"the family's rule", byMarked(), 1},
		{"no family", importer.Options{}, 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, rep := fromRecs(t, c.opts, recs...)
			if rep.Unknown != c.want {
				t.Errorf("%d unknown answering controllers, want %d", rep.Unknown, c.want)
			}
		})
	}
}

// The BMC's generated stubs are BMC answers flagged as generated; nothing else is flagged.
func TestRecordGenerated(t *testing.T) {
	const fw = root + "/UpdateService/FirmwareInventory/RELAY_FW_ACC_1"
	recs := []rec{native(root, serviceRoot), stub(fw, "{\n  \"Id\": \"RELAY_FW_ACC_1\"\n}"),
		stub(fw+"_Compact", `{"Id":"RELAY_FW_ACC_1"}`), relayed(root+"/Chassis/RELAY_ACC_1", "{\n}")}
	s, _ := fromRecs(t, byMarked(), recs...)
	for p, want := range map[string]bool{root: false, fw: true, fw + "_Compact": false, root + "/Chassis/RELAY_ACC_1": false} {
		if r, ok := s.Resource(p); !ok || r.Generated != want {
			t.Errorf("%s: generated %v (found %v), want %v", p, r.Generated, ok, want)
		}
	}
	if r, _ := s.Resource(fw); r.Controller != answerer.BMC {
		t.Errorf("the stub answered by %q, want the BMC", r.Controller)
	}
}

// TestHeaderForms pins that an answer whose header the response writer could not write as it came is refused at
// import: a name that is no token would frame the served answer beside the real header.
func TestHeaderForms(t *testing.T) {
	answered := func(h answerer.Header) rec {
		r := native(root, serviceRoot)
		r.headers = append(r.headers, h)
		return r
	}
	inRecords := func(t *testing.T, h answerer.Header) error {
		_, _, err := importer.ImportRecords(recordsFrom([]rec{answered(h)}), byMarked())
		return err
	}
	inDir := func(t *testing.T, h answerer.Header) error {
		_, _, err := importer.Import(unmarkedDir(t, crawlSpec("", markedFamily, answered(h))), byMarked())
		return err
	}
	for _, c := range []struct {
		name string
		in   func(*testing.T, answerer.Header) error
		h    answerer.Header
	}{
		{"a space after a name", inDir, answerer.Header{Name: "Transfer-Encoding ", Value: "chunked"}},
		{"a tab after a name", inDir, answerer.Header{Name: "Content-Length\t", Value: "4"}},
		{"a separator in a name", inRecords, answerer.Header{Name: "X(Y)", Value: "v"}},
		{"a control byte in a value", inRecords, answerer.Header{Name: "X-Note", Value: "a\x01b"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if err := c.in(t, c.h); !errors.Is(err, importer.ErrMalformed) {
				t.Errorf("refused with %v, want malformed", err)
			}
		})
	}
	t.Run("a token name and a value with a tab and obs-text", func(t *testing.T) {
		h := answerer.Header{Name: "X-Note!", Value: "a\tb\xe9"}
		for _, in := range []func(*testing.T, answerer.Header) error{inRecords, inDir} {
			if err := in(t, h); err != nil {
				t.Errorf("refused: %v", err)
			}
		}
	})
}
