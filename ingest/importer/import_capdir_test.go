// SPDX-License-Identifier: BSD-3-Clause

package importer_test

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/platform/answerer"
	"github.com/sineferro/tyto/testing/fixtures"
	"github.com/sineferro/tyto/testing/machines"
	"github.com/sineferro/tyto/testing/testkit"
)

func TestCaptureDirectory(t *testing.T) {
	t.Run("T-REPLAY-008", func(t *testing.T) {
		machines.Each(t, nil, legDirectory)
		path := passesDir(t)
		dir, _ := imported(t, path, byMarked())
		recs, _, err := fixtures.Records(dmtfDir, 1, when, nil)
		if err != nil {
			t.Fatal(err)
		}
		mem, _, err := importer.ImportRecords(recs, byMarked())
		if err != nil {
			t.Fatal(err)
		}
		sameStores(t, mem, dir)
		d, err := capdir.OpenCapture(path, capdir.DefaultTotal)
		if err != nil {
			t.Fatal(err)
		}
		timings := map[string]capdir.Timing{}
		// The root is read in the session phase, and the crawl never reads it again.
		for _, r := range d.Requests {
			if r.Phase == "crawl" || r.Phase == "session" && r.Method == "GET" && r.URL == root+"/" {
				timings[r.URL] = r.Timing
			}
		}
		d.Close()
		duplicates := 0
		for _, r := range dir.Resources() {
			if want, ok := timings[r.Path]; r.Timing == nil || !ok || *r.Timing != want {
				t.Errorf("%s: timing %+v, want the crawl line's %+v", r.Path, r.Timing, want)
			}
			if repeated(r.Headers) {
				duplicates++
			}
		}
		if duplicates == 0 {
			t.Error("the directory's headers came back merged")
		}
		for _, r := range mem.Resources() {
			if r.Timing != nil {
				t.Errorf("%s: records gave a timing", r.Path)
			}
		}
		if len(dir.Probes()) != len(d.Probes) {
			t.Errorf("%d probes imported, the directory lists %d", len(dir.Probes()), len(d.Probes))
		}
		for _, p := range dir.Probes() {
			if (p.Outcome == "sent") != (p.Answer != nil) {
				t.Errorf("probe %s, %s: answer %v", p.ID, p.Outcome, p.Answer != nil)
			}
		}
		if v, ok := dir.Volatile(); !ok || len(v.Resources) == 0 {
			t.Errorf("the directory's second pass was not imported: %v, %d", ok, len(v.Resources))
		}
		if len(mem.Probes()) != 0 {
			t.Error("records gave probes")
		}
		if _, ok := mem.Volatile(); ok {
			t.Error("records gave a second pass")
		}
	})
}

const (
	ports   = root + "/Systems/RELAY_Board_0/Processors/ACC_1/Ports"
	chassis = root + "/Chassis"
)

var (
	expanded     = relayed(ports, `{"Members":[{"Id":"Link_0","Metrics":{"RXBytes":1}}]}`)
	topSkip      = failed(chassis, 501, "application/json", `{"error":{"code":"Base.1.12.QueryNotSupportedOnResource"}}`)
	unauthorised = failed(chassis, 401, "application/json", `{"error":{"code":"Base.1.12.AccessDenied"}}`)
	gone         = failed(root+"/Gone", 404, "text/html", "<html>404</html>")
)

// probeSpec is a crawl and four sent probes, and one not applicable.
func probeSpec() dirSpec {
	return dirSpec{family: markedFamily, fetches: []fetch{
		crawled(native(root, serviceRoot)),
		crawled(native(chassis, `{"Members":[]}`)),
		crawled(relayed(ports, `{"Members":[{"@odata.id":"/x"}]}`)),
		{phase: "probe", url: ports + "?$expand=.($levels=2)", answer: expanded},
		{phase: "probe", url: chassis + "?$top=1&$skip=1", answer: topSkip},
		{phase: "probe", url: root + "/Gone", answer: gone},
		{phase: "probe", url: chassis, answer: unauthorised},
	}, probes: []capdir.Probe{
		{ID: "ports-expand-2", Target: ports, Outcome: "sent", Seq: new(4)},
		{ID: "top-skip", Target: chassis, Outcome: "sent", Seq: new(5)},
		{ID: "unknown-path", Target: root + "/Gone", Outcome: "sent", Seq: new(6)},
		{ID: "no-credentials", Target: chassis, Outcome: "sent", Seq: new(7)},
		{ID: "sensors-expand-1", Outcome: "not-applicable"},
	}}
}

func TestCaptureDirectoryProbes(t *testing.T) {
	t.Run("T-REPLAY-009", func(t *testing.T) {
		st, _ := imported(t, captureDir(t, probeSpec()), importer.Options{})
		for _, c := range []struct {
			path, query string
			want        rec
		}{
			{ports, "$expand=.($levels=2)", expanded},
			{chassis, "$top=1&$skip=1", topSkip},
		} {
			got, ok := st.Query(c.path, c.query)
			if !ok || got.Status != c.want.status || string(got.Body) != c.want.body {
				t.Errorf("%s?%s: %d %q (found %v), want %d %q", c.path, c.query, got.Status, got.Body, ok, c.want.status,
					c.want.body)
			}
		}
		for _, q := range [][2]string{{ports, "$expand=.($levels=1)"}, {ports, "%24expand=.(%24levels%3D2)"},
			{ports, "$EXPAND=.($LEVELS=2)"}, {ports, "$expand=.($levels=2)&"}, {ports, ""}, {chassis, "$top=1"},
			{root + "/Gone", ""}} {
			if _, ok := st.Query(q[0], q[1]); ok {
				t.Errorf("%s?%s answered, though no such query was captured", q[0], q[1])
			}
		}
		if r, ok := st.Resource(chassis); !ok || r.Status != 200 || string(r.Body) != `{"Members":[]}` {
			t.Errorf("a probe's answer replaced the crawl's at %s: %d %q", chassis, r.Status, r.Body)
		}
		if r, ok := st.Resource(ports); !ok || string(r.Body) != `{"Members":[{"@odata.id":"/x"}]}` {
			t.Errorf("the expand replaced the collection's body: %q", r.Body)
		}
		if _, ok := find(st.Failures(), root+"/Gone"); ok {
			t.Error("a probe's 404 was kept as a crawled failure")
		}
		want := map[capdir.ProbeID]*rec{"ports-expand-2": &expanded, "top-skip": &topSkip, "unknown-path": &gone,
			"no-credentials": &unauthorised, "sensors-expand-1": nil}
		var ids []capdir.ProbeID
		for _, p := range st.Probes() {
			ids = append(ids, p.ID)
			w := want[p.ID]
			switch {
			case w == nil && p.Answer != nil:
				t.Errorf("probe %s, not sent, has an answer", p.ID)
			case w != nil && (p.Answer == nil || p.Answer.Status != w.status || string(p.Answer.Body) != w.body):
				t.Errorf("probe %s: answer %+v, want %d %q", p.ID, p.Answer, w.status, w.body)
			}
		}
		order := []capdir.ProbeID{"ports-expand-2", "top-skip", "unknown-path", "no-credentials", "sensors-expand-1"}
		if !slices.Equal(ids, order) {
			t.Errorf("probes %q, want %q", ids, order)
		}
	})
}

// A probe keeps the If-None-Match it sent, when it sent one, as the tag a conditional read must match.
func TestProbeTag(t *testing.T) {
	notModified := failed(root, 304, "", "")
	sending := func(sent ...[2]string) dirSpec {
		return dirSpec{family: markedFamily, fetches: []fetch{
			crawled(native(root, serviceRoot)),
			{phase: "probe", url: root, answer: notModified, sent: sent, noBody: true},
			{phase: "probe", url: root + "/Gone", answer: gone, sent: [][2]string{{"X-Tyto", `"t"`}}},
		}, probes: []capdir.Probe{
			{ID: "root-if-none-match", Target: root, Outcome: "sent", Seq: new(2)},
			{ID: "unknown-path", Target: root + "/Gone", Outcome: "sent", Seq: new(3)},
		}}
	}
	tags := func(s dirSpec) map[capdir.ProbeID]string {
		st, _ := imported(t, captureDir(t, s), importer.Options{})
		out := map[capdir.ProbeID]string{}
		for _, p := range st.Probes() {
			out[p.ID] = p.Tag
		}
		return out
	}
	t.Run("the tag sent is kept", func(t *testing.T) {
		got := tags(sending([2]string{"if-none-match", `"abc123"`}))
		if got["root-if-none-match"] != `"abc123"` || got["unknown-path"] != "" {
			t.Errorf("tags %q, want the conditional probe's alone", got)
		}
	})
	t.Run("no tag, or two, is none", func(t *testing.T) {
		for _, sent := range [][][2]string{nil, {{"If-None-Match", `"a"`}, {"If-None-Match", `"b"`}}} {
			if got := tags(sending(sent...)); got["root-if-none-match"] != "" {
				t.Errorf("sent %q: tag %q, want none", sent, got["root-if-none-match"])
			}
		}
	})
}

// rewriteProbes replaces a sanitized directory's probes.jsonl with probes.
func rewriteProbes(t *testing.T, dir string, probes []capdir.Probe) {
	t.Helper()
	var b bytes.Buffer
	for _, p := range probes {
		line, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(append(line, '\n'))
	}
	if err := os.WriteFile(filepath.Join(dir, "probes.jsonl"), b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A probe line is held to the request it names: a reference to no line, to a line of another phase or another target,
// or shared by two probes is refused; outcomes that sent nothing, a sent probe that got no answer, and gaps in the
// sequence are taken.
func TestProbeReferences(t *testing.T) {
	sound := probeSpec().probes
	with := func(i int, p capdir.Probe) []capdir.Probe {
		out := slices.Clone(sound)
		out[i] = p
		return out
	}
	for _, c := range []struct {
		name   string
		probes []capdir.Probe
	}{
		{"a seq that names no line", with(0, capdir.Probe{ID: "ports-expand-2", Target: ports, Outcome: "sent", Seq: new(99)})},
		{"a seq that names a crawl line", with(0, capdir.Probe{ID: "ports-expand-2", Target: ports, Outcome: "sent",
			Seq: new(3)})},
		{"a target that is not its line's", with(1, capdir.Probe{ID: "top-skip", Target: root + "/Systems", Outcome: "sent",
			Seq: new(5)})},
		{"two probes on one seq", with(1, capdir.Probe{ID: "top-skip", Target: ports, Outcome: "sent", Seq: new(4)})},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := captureDir(t, probeSpec())
			if s, _ := imported(t, dir, importer.Options{}); len(s.Probes()) != len(sound) {
				t.Errorf("the sound directory imported %d probes, want %d", len(s.Probes()), len(sound))
			}
			rewriteProbes(t, dir, c.probes)
			refused(t, dir, importer.Options{}, importer.ErrMalformed)
		})
	}
	t.Run("outcomes that sent nothing", func(t *testing.T) {
		dir := captureDir(t, probeSpec())
		rewriteProbes(t, dir, append(slices.Clone(sound), capdir.Probe{ID: "root-if-none-match", Outcome: "unsent"},
			capdir.Probe{ID: "processor-expand-3", Target: ports, Outcome: "interrupted"}))
		s, _ := imported(t, dir, importer.Options{})
		if len(s.Probes()) != len(sound)+2 {
			t.Fatalf("%d probes imported, want %d", len(s.Probes()), len(sound)+2)
		}
		for _, p := range s.Probes()[len(sound):] {
			if p.Answer != nil {
				t.Errorf("probe %s, %s, has an answer", p.ID, p.Outcome)
			}
		}
	})
	t.Run("a sent probe with no answer, after a gap", func(t *testing.T) {
		ds := probeSpec()
		ds.seqs = []int{1, 2, 3, 10, 11, 12, 20}
		ds.fetches[6] = fetch{phase: "probe", url: chassis}
		ds.probes = []capdir.Probe{
			{ID: "ports-expand-2", Target: ports, Outcome: "sent", Seq: new(10)},
			{ID: "top-skip", Target: chassis, Outcome: "sent", Seq: new(11)},
			{ID: "unknown-path", Target: root + "/Gone", Outcome: "sent", Seq: new(12)},
			{ID: "no-credentials", Target: chassis, Outcome: "sent", Seq: new(20)},
		}
		s, _ := imported(t, captureDir(t, ds), importer.Options{})
		if got, ok := s.Query(ports, "$expand=.($levels=2)"); !ok || string(got.Body) != expanded.body {
			t.Errorf("after a gap, the expand was not imported: %q (found %v)", got.Body, ok)
		}
		var answered []capdir.ProbeID
		for _, p := range s.Probes() {
			if p.Answer != nil {
				answered = append(answered, p.ID)
			}
		}
		if want := []capdir.ProbeID{"ports-expand-2", "top-skip", "unknown-path"}; !slices.Equal(answered, want) {
			t.Errorf("probes answered %q, want %q: the probe with no answer has none", answered, want)
		}
	})
}

// A query is held to its exact text: a path crawled bare and with a query keeps both apart, an empty query after
// "?" is its own answer, and the last of two answers to one query counts. Store.Queries lists them by path and query.
func TestQueries(t *testing.T) {
	const systems, chassisOnly = root + "/Systems", root + "/Chassis/1"
	ds := dirSpec{family: markedFamily, fetches: []fetch{
		crawled(native(root, serviceRoot)),
		crawled(native(systems, `{"Name":"bare"}`)),
		{phase: "crawl", url: systems + "?$top=1", answer: native(systems, `{"Name":"query"}`)},
		{phase: "crawl", url: chassisOnly + "?", answer: native(chassisOnly, `{"Name":"empty query"}`)},
		{phase: "crawl", url: chassisOnly + "?$top=1", answer: native(chassisOnly, `{"Name":"top"}`)},
		{phase: "probe", url: ports + "?only", answer: native(ports, `{"Name":"first"}`)},
		{phase: "probe", url: ports + "?only", answer: native(ports, `{"Name":"last"}`)},
	}, probes: []capdir.Probe{
		{ID: "only", Target: ports, Outcome: "sent", Seq: new(6)},
		{ID: "only-again", Target: ports, Outcome: "sent", Seq: new(7)},
	}}
	s, _ := imported(t, captureDir(t, ds), importer.Options{})
	for _, c := range []struct{ path, query, body string }{
		{systems, "$top=1", "query"}, {chassisOnly, "", "empty query"}, {ports, "only", "last"},
	} {
		if r, ok := s.Query(c.path, c.query); !ok || !strings.Contains(string(r.Body), c.body) {
			t.Errorf("%s?%s: %q (found %v), want the %s answer", c.path, c.query, r.Body, ok, c.body)
		}
	}
	if r, ok := s.Resource(systems); !ok || !strings.Contains(string(r.Body), "bare") {
		t.Errorf("%s: %q (found %v), want the bare answer", systems, r.Body, ok)
	}
	for _, p := range []string{chassisOnly, chassisOnly + "?", systems + "?$top=1"} {
		if _, ok := s.Resource(p); ok {
			t.Errorf("%s: a query answer was kept as a resource", p)
		}
	}
	if _, ok := s.Query(systems, ""); ok {
		t.Errorf("%s: the bare answer was kept as an empty query", systems)
	}
	var listed [][2]string
	for _, q := range s.Queries() {
		listed = append(listed, [2]string{q.Path, q.Query})
		if r, ok := s.Query(q.Path, q.Query); !ok || !bytes.Equal(r.Body, q.Body) {
			t.Errorf("%s?%s listed with a body Query does not give", q.Path, q.Query)
		}
	}
	if want := [][2]string{{chassisOnly, ""}, {chassisOnly, "$top=1"}, {systems, "$top=1"}, {ports, "only"}}; !slices.Equal(
		listed, want) {
		t.Errorf("queries %q, want %q", listed, want)
	}
	for _, r := range s.Resources() {
		if r.Query != "" {
			t.Errorf("resource %s names query %q", r.Path, r.Query)
		}
	}
}

// A directory's duplicates are kept as received and flagged; its host state is its bodies', not its metadata's.
func TestCaptureDirectoryDetails(t *testing.T) {
	twice := native(root+"/Chassis/1", `{}`)
	twice.headers = append(twice.headers, answerer.Header{Name: "allow", Value: "GET"})
	ds := crawlSpec("", markedFamily, native(root, serviceRoot), twice, native(root+"/Systems/1", `{"PowerState":"On"}`))
	ds.hostState = map[string]string{root + "/Systems/1": "Off"}
	s, _ := imported(t, captureDir(t, ds), importer.Options{})
	if r, _ := s.Resource(root + "/Chassis/1"); !r.Merged || !repeated(r.Headers) {
		t.Errorf("Allow and allow: merged %v, headers %q, want both kept and flagged", r.Merged, r.Headers)
	}
	if r, _ := s.Resource(root); r.Merged {
		t.Error("one Allow flagged merged")
	}
	if got, want := s.HostState(), map[string]string{root + "/Systems/1": "On"}; !maps.Equal(got, want) {
		t.Errorf("host state %v, want the body's %v", got, want)
	}
}

// setFormat rewrites the format field of a capture directory's capture.json; an empty value removes the field.
func setFormat(t *testing.T, dir, format string) {
	t.Helper()
	p := filepath.Join(dir, "capture.json")
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	with := []byte(`"format":` + format)
	if format == "" {
		with = nil
	}
	old := []byte(`"format":1`)
	if format == "" {
		old = []byte(`"format":1,`)
	}
	out := bytes.Replace(data, old, with, 1)
	if bytes.Equal(out, data) {
		t.Fatal("capture.json has no format field to rewrite")
	}
	if err := os.WriteFile(p, out, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestVersions(t *testing.T) {
	t.Run("T-REPLAY-010", func(t *testing.T) {
		machines.Each(t, nil, legFormats)
		recs := []rec{native(root, serviceRoot), native(root+"/Systems", `{}`)}
		dir := crawlOf(t, "", markedFamily, recs...)
		if s, _ := imported(t, dir, importer.Options{}); len(s.Resources()) != 2 {
			t.Errorf("format 1 imported %d resources, want 2", len(s.Resources()))
		}
		for _, format := range []string{"2", "0", "-1", "", `"1"`, "1.0", "1e400", "2,\"" + canary + "\":1"} {
			other := crawlOf(t, "", markedFamily, recs...)
			setFormat(t, other, format)
			refused(t, other, importer.Options{}, importer.ErrVersion)
		}
	})
}

func TestSyntheticTwins(t *testing.T) {
	t.Run("T-CAP-082", func(t *testing.T) {
		recs, _, err := fixtures.Records(dmtfDir, 1, when, nil)
		if err != nil {
			t.Fatal(err)
		}
		merged := 0
		for _, r := range recs {
			if repeated(r.Headers) {
				merged++
			}
		}
		// Twins a crawl may read beside a resource: its slash form, and a fragment link to it, answered as it is.
		twins := map[string][]string{root: {root + "/"}, root + "/Chassis": {root + "/Chassis/"},
			root + "/Chassis/1U/Thermal": {root + "/Chassis/1U/Thermal#/Fans/0", root + "/Chassis/1U/Thermal#/Fans/1"}}
		var withTwins []answerer.Record
		for _, r := range recs {
			withTwins = append(withTwins, r)
			for _, p := range twins[r.Path] {
				twin := r
				twin.Path = p
				withTwins = append(withTwins, twin)
			}
		}
		if len(withTwins) != len(recs)+4 || merged == 0 {
			t.Fatalf("%d twins placed and %d records with a repeated header; want 4 and some", len(withTwins)-len(recs), merged)
		}
		recs = withTwins
		dump, _, err := importer.ImportRecords(recs, byMarked())
		if err != nil {
			t.Fatal(err)
		}
		dir, _ := imported(t, twinDir(t), byMarked())
		sameStores(t, dump, dir)
		flagged := 0
		for _, r := range append(dump.Resources(), dump.Failures()...) {
			switch {
			case strings.Contains(r.Path, "#"):
				t.Errorf("fragment %s kept", r.Path)
			case strings.HasSuffix(r.Path, "/"):
				t.Errorf("slash form %s kept beside its pair", r.Path)
			}
			if r.Merged {
				flagged++
			}
		}
		if flagged != merged {
			t.Errorf("%d records flagged merged, want the %d kept records that carry a merged header", flagged, merged)
		}
	})
}

// The split's family is the one given, else the directory's; with neither, no fingerprint is matched.
func TestFamily(t *testing.T) {
	recs := []rec{native(root, serviceRoot), relayed(root+"/Systems/RELAY_Board_0", `{}`)}
	for _, c := range []struct {
		name, dir, given string
		want             answerer.ID
	}{
		{"the directory's", markedFamily, "", relayCtl},
		{"the one given", "", markedFamily, relayCtl},
		{"the one given over the directory's", markedFamily, "other", answerer.Unknown},
		{"neither", "", "", answerer.Unknown},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, rep := imported(t, crawlOf(t, "", c.dir, recs...), importer.Options{Family: c.given})
			if r, ok := s.Resource(root + "/Systems/RELAY_Board_0"); !ok || r.Controller != c.want {
				t.Errorf("answered by %q (found %v), want %q", r.Controller, ok, c.want)
			}
			if wantUnknown := map[bool]int{true: 2, false: 0}[c.want == answerer.Unknown]; rep.Unknown != wantUnknown {
				t.Errorf("%d unknown fingerprints reported, want %d", rep.Unknown, wantUnknown)
			}
		})
	}
}

// The queries are read in one order, so an input that fails two ways is refused the same way every time.
func TestQueryOrder(t *testing.T) {
	ds := crawlSpec("", markedFamily, native(root, serviceRoot))
	ds.fetches = append(ds.fetches,
		fetch{phase: "crawl", url: root + "/A?$top=1", answer: native(root+"/A", jsonOf(2000))},
		fetch{phase: "crawl", url: root + "/B?$top=1", answer: native(root+"/B", jsonOf(100))})
	dir := captureDir(t, ds)
	total := filesSize(t, dir)
	if s, _, err := importer.Import(dir, limited(importer.Limits{Bytes: total})); err != nil || s == nil {
		t.Fatalf("the sound directory was refused at its total: %v", err)
	}
	rewrite(t, dir, "bodies/3.json", []byte(strings.Replace(jsonOf(100), "a", "b", 1)))
	classes := map[string]int{}
	for range 50 {
		_, _, err := importer.Import(dir, limited(importer.Limits{Bytes: total - 1}))
		classes[errClass(err)]++
	}
	if len(classes) != 1 {
		t.Errorf("refused as %v over 50 imports, want one class", classes)
	}
}

// A capture that stopped short of complete imports with a warning naming its stop in fixed words.
func TestStopReason(t *testing.T) {
	for _, c := range []struct {
		name   string
		stop   capdir.Stop
		warned bool
	}{
		{"complete", "complete", false},
		{"cut by the request cap", "max-requests", true},
		{"no stop recorded", "", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			ds := crawlSpec("", "", native(root, serviceRoot))
			ds.stop = new(c.stop)
			s, rep := imported(t, captureDir(t, ds), importer.Options{})
			if len(s.Resources()) != 1 {
				t.Errorf("%d resources, want the root", len(s.Resources()))
			}
			w := warnings(rep, importer.Incomplete)
			if !c.warned {
				if len(w) != 0 {
					t.Errorf("warnings %+v for a complete capture", w)
				}
				return
			}
			if len(w) != 1 || w[0].Stop != c.stop {
				t.Fatalf("warnings %+v, want one naming stop %q", rep.Warnings, c.stop)
			}
			other := w[0]
			other.Stop = "max-runtime"
			if msg := w[0].String(); !strings.HasPrefix(msg, "importer: ") || !strings.Contains(msg, string(c.stop)) ||
				msg == other.String() {
				t.Errorf("the warning reads %q, want fixed words naming the stop", msg)
			}
		})
	}
}

// What a store lends is what Resources copies, in its order, and costs no copy of a body.
func TestStoreLends(t *testing.T) {
	s, _ := imported(t, captureDir(t, probeSpec()), importer.Options{})
	if lent := slices.Collect(s.Lent()); len(lent) == 0 || !reflect.DeepEqual(lent, s.Resources()) {
		t.Errorf("lent %d resources, want the %d kept", len(lent), len(s.Resources()))
	}
	if n := testing.AllocsPerRun(10, func() {
		for r := range s.Lent() {
			_ = r
		}
	}); n > 1 {
		t.Errorf("reading what is lent allocates %v times", n)
	}
}

// Nothing a store hands out but what it lends shares memory with it: lists, headers, bodies, timings, probes' answers,
// host state and the second pass included.
func TestStoreCopies(t *testing.T) {
	ds := probeSpec()
	ds.fetches = append(ds.fetches, fetch{phase: "pass2", url: chassis, answer: native(chassis, `{"Members":[]}`)},
		crawled(native(root+"/Systems/1", `{"PowerState":"On"}`)))
	ds.volatile = &capdir.Volatile{Complete: true, Resources: []capdir.Refetch{{URL: chassis, First: 2, Second: 8,
		Compared: true, Status: 200, Changes: []capdir.Change{{Pointer: "/Members", Kind: "value"}},
		Capped: new(false), ETagChanged: new(false), LengthChanged: new(false)}}}
	s, _ := imported(t, captureDir(t, ds), importer.Options{})
	spoil := func(r *importer.Resource) {
		if len(r.Body) > 0 {
			r.Body[0] = '!'
		}
		if r.Timing != nil {
			r.Timing.Total = -1
		}
	}
	before := s.Resources()
	handed := s.Resources()
	handed[0].Path, handed[0].Headers[0].Name = "/changed", "Changed"
	_ = append(handed[:1], importer.Resource{Path: "/added"})
	s.HostState()[root+"/Systems/1"] = "Off"
	for _, r := range s.Resources() {
		spoil(&r)
	}
	for _, r := range s.Failures() {
		spoil(&r)
	}
	r, _ := s.Resource(chassis)
	spoil(&r)
	q, _ := s.Query(ports, "$expand=.($levels=2)")
	spoil(&q)
	for _, p := range s.Probes() {
		if p.Answer != nil {
			spoil(p.Answer)
		}
	}
	v, _ := s.Volatile()
	v.Resources[0].Changes[0].Kind, *v.Resources[0].Capped = "spoilt", true
	check := func(where string, r importer.Resource) {
		if bytes.HasPrefix(r.Body, []byte("!")) || r.Timing == nil || r.Timing.Total < 0 {
			t.Errorf("%s %s: body %q, timing %+v changed through a returned copy", where, r.Path, r.Body, r.Timing)
		}
	}
	for _, r := range s.Resources() {
		check("resource", r)
	}
	for _, r := range s.Failures() {
		check("failure", r)
	}
	q, _ = s.Query(ports, "$expand=.($levels=2)")
	check("query", q)
	for _, p := range s.Probes() {
		if p.Answer != nil {
			check("probe "+string(p.ID), *p.Answer)
		}
	}
	if after := s.Resources(); !slices.Equal(paths(after), paths(before)) ||
		after[0].Headers[0].Name != before[0].Headers[0].Name {
		t.Errorf("resources %q changed through a returned slice", paths(after))
	}
	if got := s.HostState()[root+"/Systems/1"]; got != "On" {
		t.Errorf("host state %q changed through a returned map", got)
	}
	if v, _ := s.Volatile(); v.Resources[0].Changes[0].Kind != "value" || *v.Resources[0].Capped {
		t.Errorf("the second pass changed through a returned copy: %+v", v.Resources[0])
	}
}

// A capture directory's header value written escaped, as it was no UTF-8, is flagged; others are not.
func TestEscapedHeaders(t *testing.T) {
	odd := native(root+"/Systems", `{}`)
	odd.headers = append(odd.headers, answerer.Header{Name: "X-Odd", Value: "a\xffb"})
	dir, ok := tryCapture(t, crawlSpec("", markedFamily, native(root, serviceRoot), odd))
	if !ok {
		t.Fatal("the writer or the sanitizer refused a header value that is not UTF-8")
	}
	s, _ := imported(t, dir, importer.Options{})
	r, _ := s.Resource(root + "/Systems")
	i := slices.IndexFunc(r.Headers, func(h answerer.Header) bool { return h.Name == "X-Odd" })
	if i < 0 || !slices.Equal(r.Escaped, []int{i}) || r.Headers[i].Value != `a\xffb` {
		t.Errorf("headers %q, escaped %v, want X-Odd alone flagged, as written", r.Headers, r.Escaped)
	}
	if len(r.Escaped) == 1 {
		r.Escaped[0] = -1
	}
	if again, _ := s.Resource(root + "/Systems"); !slices.Equal(again.Escaped, []int{i}) {
		t.Errorf("escaped %v changed through a returned copy", again.Escaped)
	}
	if r, _ := s.Resource(root); r.Escaped != nil {
		t.Errorf("the root flags %v escaped, though every value is UTF-8", r.Escaped)
	}
}

// What replay needs of a store beside its resources: the family the split used, the BMC image's parts however the
// model reads, each failure by path with the controller that answered it, and the capture's stop.
func TestStoreFacts(t *testing.T) {
	gone := failed(root+"/Chassis/RELAY_Gone", 404, "application/json", `{"error": {}}`)
	gone.headers = append(gone.headers, answerer.Header{Name: "Pragma", Value: "no-cache"})
	recs := append(keyed(quoted("not a model"), quoted(board), quoted(imageName)), native(root, serviceRoot), gone)
	ds := crawlSpec("", markedFamily, recs...)
	ds.stop = new(capdir.Stop("max-runtime"))
	s, rep := imported(t, captureDir(t, ds), importer.Options{})
	if s.Family() != markedFamily {
		t.Errorf("family %q, want the directory's", s.Family())
	}
	if _, ok := s.Key(); ok {
		t.Error("a key derived from a model out of shape")
	}
	if img, ok := s.Image(); !ok || img != (importer.Image{Line: reference.Line, Channel: reference.Channel,
		Version: reference.Version}) {
		t.Errorf("image %+v (found %v), want the reference image's parts", img, ok)
	}
	if f, ok := s.Failure(gone.path); !ok || f.Status != 404 || f.Controller != relayCtl {
		t.Errorf("the failure: %d by %q (found %v), want 404 by the relayed controller", f.Status, f.Controller, ok)
	}
	if _, ok := s.Failure(root); ok {
		t.Error("a resource found as a failure")
	}
	if rep.Stop != "max-runtime" {
		t.Errorf("stop %q, want max-runtime", rep.Stop)
	}
	other, _ := fromRecs(t, importer.Options{Family: "other"}, keyed(quoted(model), quoted(board), quoted("fw-x.img"))...)
	if _, ok := other.Image(); ok || other.Family() != "other" {
		t.Errorf("another family's store: image found %v, family %q", ok, other.Family())
	}
}

// capture reads the service root in its session phase and the crawl then leaves it out, so that answer, the phase's last
// 2xx, is the root's; the crawl's root in either slash form beats it. One form alone is the root, with no alias.
func TestSessionPhaseRoot(t *testing.T) {
	sessionRoot := fetch{phase: "session", url: root, answer: native(root, `{"Name": "session"}`)}
	login := fetch{phase: "session", method: "POST", url: root + "/SessionService/Sessions",
		answer: native(root+"/SessionService/Sessions", `{"Name": "login"}`)}
	busy := fetch{phase: "session", url: root, answer: failed(root, 503, "", "")}
	slashedRoot := fetch{phase: "session", url: root + "/", answer: native(root+"/", `{"Name": "session"}`)}
	systems := crawled(native(root+"/Systems", `{}`))
	for _, c := range []struct {
		name       string
		fetches    []fetch
		kept, want string // the path kept for the root, and whose answer it holds
		resources  []string
	}{
		{"the crawl lacks the root", []fetch{sessionRoot, login, {phase: "session", method: "POST", url: root,
			answer: native(root, `{"Name": "posted"}`)}, systems}, root, "session", []string{root, root + "/Systems"}},
		{"the crawl has the root", []fetch{sessionRoot, login, crawled(native(root, `{"Name": "crawl"}`)), systems}, root,
			"crawl", []string{root, root + "/Systems"}},
		{"the crawl's slashed root", []fetch{sessionRoot, crawled(native(root+"/", `{"Name": "crawl"}`))}, root + "/", "crawl",
			[]string{root + "/"}},
		{"a later failure in the session phase", []fetch{sessionRoot, busy, systems}, root, "session",
			[]string{root, root + "/Systems"}},
		{"a crawl of the root that got no answer", []fetch{sessionRoot, {phase: "crawl", url: root}, systems}, root,
			"session", []string{root, root + "/Systems"}},
		{"a session phase that read the root slashed", []fetch{slashedRoot, systems}, root + "/", "session",
			[]string{root + "/", root + "/Systems"}},
		{"the crawl's root over the session phase's slashed one", []fetch{slashedRoot,
			crawled(native(root, `{"Name": "crawl"}`))}, root, "crawl", []string{root}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, _ := imported(t, captureDir(t, dirSpec{family: markedFamily, fetches: c.fetches}), importer.Options{})
			if r, ok := s.Resource(c.kept); !ok || !strings.Contains(string(r.Body), c.want) || r.Controller != answerer.BMC {
				t.Errorf("%s: %q by %q (found %v), want the %s answer, the BMC's", c.kept, r.Body, r.Controller, ok, c.want)
			}
			if got := paths(s.Resources()); !slices.Equal(got, c.resources) {
				t.Errorf("resources %q, want %q", got, c.resources)
			}
			for _, p := range []string{root, root + "/"} {
				if alias, ok := s.Alias(p); ok {
					t.Errorf("%s: an alias of %s, though one form alone is the root", p, alias)
				}
			}
			if len(s.Failures()) != 0 {
				t.Errorf("failures %q, want none: the session phase's failure is no answer of the crawl", paths(s.Failures()))
			}
		})
	}
}

func TestReportCrawl(t *testing.T) {
	t.Run("a capture directory's crawl caps are the ones it records", func(t *testing.T) {
		path := passesDir(t)
		d, err := capdir.OpenCapture(path, capdir.DefaultTotal)
		if err != nil {
			t.Fatal(err)
		}
		want := d.Capture.Limits
		d.Close()
		if want.LogEntries == 0 || want.MaxLinks == 0 {
			t.Fatalf("the capture records caps %+v: a zero Crawl would pass", want)
		}
		if _, rep := imported(t, path, byMarked()); rep.Crawl == nil || !reflect.DeepEqual(*rep.Crawl, want) {
			t.Errorf("Crawl = %+v, want %+v", rep.Crawl, want)
		}
	})
	t.Run("records held in memory were crawled under no caps", func(t *testing.T) {
		recs, _, err := fixtures.Records(dmtfDir, 1, when, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, rep, err := importer.ImportRecords(recs, byMarked())
		if err != nil {
			t.Fatal(err)
		}
		if rep.Crawl != nil {
			t.Errorf("Crawl = %+v, want none", rep.Crawl)
		}
	})
}

func TestReportTaken(t *testing.T) {
	t.Run("a capture directory was taken when its run began", func(t *testing.T) {
		path := passesDir(t)
		d, err := capdir.OpenCapture(path, capdir.DefaultTotal)
		if err != nil {
			t.Fatal(err)
		}
		start, end := d.Capture.Start, d.Capture.End
		d.Close()
		if start.Equal(end) {
			t.Fatal("the run's start and end are one time: a Taken from either would pass")
		}
		_, rep := imported(t, path, byMarked())
		if start.IsZero() || !rep.Taken.Equal(start) {
			t.Errorf("Taken = %v, want the run's start %v", rep.Taken, start)
		}
	})
	t.Run("records held in memory were taken at no time", func(t *testing.T) {
		recs, _, err := fixtures.Records(dmtfDir, 1, when, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, rep, err := importer.ImportRecords(recs, byMarked())
		if err != nil {
			t.Fatal(err)
		}
		if !rep.Taken.IsZero() {
			t.Errorf("Taken = %v, want none", rep.Taken)
		}
	})
}

// A body a capture decoded keeps the coding it came in, as an answer and as a query's; one that came as it is has none.
func TestCaptureDirectoryCoding(t *testing.T) {
	const systems = root + "/Systems"
	ds := dirSpec{family: markedFamily, fetches: []fetch{
		crawled(native(root, serviceRoot)),
		{phase: "crawl", url: systems, answer: native(systems, `{"Name":"coded"}`), coding: "gzip"},
		{phase: "crawl", url: systems + "?$top=1", answer: native(systems, `{"Name":"query"}`), coding: "deflate"},
	}}
	s, _ := imported(t, captureDir(t, ds), importer.Options{})
	if r, ok := s.Resource(systems); !ok || r.Coding != "gzip" {
		t.Errorf("%s: coding %q (found %v), want gzip", systems, r.Coding, ok)
	}
	if r, ok := s.Query(systems, "$top=1"); !ok || r.Coding != "deflate" {
		t.Errorf("%s?$top=1: coding %q (found %v), want deflate", systems, r.Coding, ok)
	}
	if r, ok := s.Resource(root); !ok || r.Coding != "" {
		t.Errorf("%s: coding %q (found %v), want none", root, r.Coding, ok)
	}
}

// The directory that the fixtures write of a crawl is read as the sanitizer's output is, each header as it arrived.
func TestCrawlOfFixtures(t *testing.T) {
	const root = "/redfish/v1"
	dir := filepath.Join(t.TempDir(), "crawl")
	testkit.Must(t, fixtures.Crawl(dir, []answerer.Record{
		{Path: root, Status: 200, Body: []byte(`{"@odata.id":"/redfish/v1"}`), Headers: []answerer.Header{
			{Name: "Allow", Value: "GET"}, {Name: "Allow", Value: "HEAD"}, {Name: "X-Raw", Value: "caf\xe9 \\"},
			{Name: "Content-Length", Value: "26"}}},
		{Path: root + "/Gone", Status: 404, Headers: []answerer.Header{{Name: "Content-Length", Value: "0"}}},
	}, time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), "", ""))
	s, _, err := importer.Import(dir, importer.Options{Family: "dmtf"})
	testkit.Must(t, err)
	r, ok := s.Resource(root)
	if !ok || len(r.Headers) != 4 || r.Headers[1].Value != "HEAD" || !r.Merged || len(s.Failures()) != 1 {
		t.Errorf("imported %+v (found %v) and %d failures, want the crawl's headers, repeated, and one failure", r, ok,
			len(s.Failures()))
	}
	if !slices.Equal(r.Escaped, []int{2}) {
		t.Errorf("headers %v are escaped, want the third alone, whose value is not UTF-8", r.Escaped)
	}
}
