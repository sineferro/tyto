// SPDX-License-Identifier: BSD-3-Clause

package fixtures_test

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/tyto/ingest/answerer"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/marker"
	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/testing/fixtures"
	"github.com/sineferro/tyto/testing/machines"
)

type wantFailure struct {
	path, contentType string
	status            int
	body              func(b []byte) bool
}

var wantFailures = []wantFailure{
	{"/redfish/v1/Fabrics/Fabric_0", "text/html", 404, func(b []byte) bool {
		return strings.Contains(strings.ToLower(string(b)), "<html") && strings.Contains(string(b), "404")
	}},
	{"/redfish/v1/CompositionService/Retired", "", 404, func(b []byte) bool { return len(b) == 0 }},
	{"/redfish/v1/PowerEquipment/PowerShelves/1", "text/plain", 404, func(b []byte) bool { return string(b) == "Not Found" }},
	{"/redfish/v1/Systems/Partial", "application/json", 500, func(b []byte) bool {
		var v struct {
			ID    string         `json:"@odata.id"`
			Error map[string]any `json:"error"`
		}
		return json.Unmarshal(b, &v) == nil && v.ID != "" && v.Error != nil
	}},
	{"/redfish/v1/Chassis/NotReady", "application/json", 503, func(b []byte) bool {
		var v struct{ Error map[string]any }
		return json.Unmarshal(b, &v) == nil && v.Error != nil && strings.Contains(string(b), "Base.1.12.ServiceNotReady") &&
			!strings.Contains(string(b), "ExtendedInfo")
	}},
}

var fragmentLink = regexp.MustCompile(`"@odata\.id"\s*:\s*"([^"#]*#[^"]*)"`)

// repeatsOf gives the raw dump's extra records: the resources the service root links at its top
// level, which get a trailing-slash repeat, and the fragment links in the bodies served.
func repeatsOf(t *testing.T, files map[string][]byte, dead map[string]bool) (
	slash map[string]bool, fragments map[string][]string,
) {
	t.Helper()
	var root map[string]any
	if err := json.Unmarshal(files["/redfish/v1"], &root); err != nil {
		t.Fatal(err)
	}
	slash = map[string]bool{"/redfish/v1": true}
	for _, v := range root {
		if obj, ok := v.(map[string]any); ok {
			if id, ok := obj["@odata.id"].(string); ok {
				slash[strings.TrimSuffix(id, "/")] = true
			}
		}
	}
	fragments = map[string][]string{}
	for p, body := range files {
		if dead[p] {
			continue
		}
		for _, m := range fragmentLink.FindAllStringSubmatch(string(body), -1) {
			parent := parentOf(m[1])
			if !slices.Contains(fragments[parent], m[1]) {
				fragments[parent] = append(fragments[parent], m[1])
			}
		}
	}
	if len(fragments) == 0 {
		t.Fatal("the mockup has no fragment links to repeat")
	}
	for _, f := range fragments {
		slices.Sort(f)
	}
	return slash, fragments
}

func sessionMembers(t *testing.T, files map[string][]byte) map[string]bool {
	t.Helper()
	var coll struct {
		Members []struct {
			ID string `json:"@odata.id"`
		}
	}
	if err := json.Unmarshal(files["/redfish/v1/SessionService/Sessions"], &coll); err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, m := range coll.Members {
		out[m.ID] = true
	}
	if len(out) == 0 {
		t.Fatal("the mockup has no sessions to make dead")
	}
	return out
}

func underSensors(p string) bool { return slices.Contains(strings.Split(p, "/"), "Sensors") }

var (
	bmcSet = []string{
		"Date", "Content-Type", "Content-Length", "ETag", "Link", "Allow", "OData-Version", "Cache-Control", "Vary",
	}
	relayedSet = []string{"Date", "Content-Type", "Content-Length", "ETag", "Allow", "Allow", "Cache-Control"}
	etag24     = regexp.MustCompile(`^"[0-9a-f]{24}"$`)
	etag10     = regexp.MustCompile(`^"[0-9a-f]{10}"$`)
)

// expectedPaths lists the raw dump's records in order, from the mockup alone.
func expectedPaths(t *testing.T, files map[string][]byte) []string {
	t.Helper()
	slash, fragments := repeatsOf(t, files, sessionMembers(t, files))
	var want []string
	for _, p := range slices.Sorted(maps.Keys(files)) {
		want = append(want, p)
		if slash[p] {
			want = append(want, p+"/")
		}
		want = append(want, fragments[p]...)
	}
	return want
}

func checkValues(t *testing.T, r answerer.Record, want map[string]string) {
	t.Helper()
	for name, v := range want {
		if got, _ := header(r.Headers, name); got != v {
			t.Errorf("%s: %s %q, want %q", r.Path, name, got, v)
		}
	}
}

func checkRawDump(t *testing.T, dir string) {
	t.Helper()
	d, _ := rawFrom(t, dir, 1)
	files := mockupFiles(t, dir)
	// The crawl fetches what the root and the seeds reach, so it holds a subset of the mockup's paths, and a 404 for a
	// seed the mockup lacks.
	want := map[string]bool{}
	for _, p := range expectedPaths(t, files) {
		want[p] = true
	}
	var kept []answerer.Record
	for _, r := range d.Records {
		switch {
		case want[r.Path]:
			kept = append(kept, r)
		case r.Status != 404:
			t.Errorf("%s: a record the mockup does not hold", r.Path)
		}
	}
	d.Records = kept

	byPath := map[string]answerer.Record{}
	etags := map[string]string{}
	for _, r := range d.Records {
		byPath[r.Path] = r
		if cl, _ := header(r.Headers, "Content-Length"); cl != strconv.Itoa(len(r.Body)) {
			t.Errorf("%s: Content-Length %q for a %d-byte body", r.Path, cl, len(r.Body))
		}
		date, _ := header(r.Headers, "Date")
		if when, err := http.ParseTime(date); err != nil || when.After(now) || !when.After(now.Add(-time.Hour)) {
			t.Errorf("%s: Date %q (%v), want within the hour before the clock", r.Path, date, err)
		}
		base := parentOf(r.Path)
		if base != r.Path {
			p := byPath[base]
			if r.Status != p.Status || !slices.Equal(r.Headers, p.Headers) || !bytes.Equal(r.Body, p.Body) {
				t.Errorf("repeat %s differs from %s", r.Path, base)
			}
			continue
		}
		if etag, ok := header(r.Headers, "ETag"); ok {
			if other, seen := etags[etag]; seen {
				t.Errorf("%s and %s share the ETag %s", other, r.Path, etag)
			}
			etags[etag] = r.Path
		}
		switch {
		case underSensors(base):
			if r.Status != 200 || !bytes.Equal(r.Body, files[base]) {
				t.Errorf("%s: %d, or not the mockup's bytes", r.Path, r.Status)
			}
			if got := headerNames(r.Headers); !slices.Equal(got, relayedSet) {
				t.Errorf("%s: relayed headers %v, want %v", r.Path, got, relayedSet)
			}
			if etag, _ := header(r.Headers, "ETag"); !etag10.MatchString(etag) {
				t.Errorf("%s: ETag %q, want 10 quoted hex digits", r.Path, etag)
			}
			checkValues(t, r, map[string]string{
				"Content-Type": "application/json", "Allow": "GET, PATCH", "Cache-Control": "no-store",
			})
			if n := len(headerValues(r.Headers, "Allow")); n != 2 {
				t.Errorf("%s: Allow given %d times, want twice, as the relayed controller writes it", r.Path, n)
			}
		default:
			if r.Status != 200 || !bytes.Equal(r.Body, files[base]) {
				t.Errorf("%s: %d, or not the mockup's bytes", r.Path, r.Status)
			}
			if got := headerNames(r.Headers); !slices.Equal(got, bmcSet) {
				t.Errorf("%s: headers %v, want %v", r.Path, got, bmcSet)
			}
			if etag, _ := header(r.Headers, "ETag"); !etag24.MatchString(etag) {
				t.Errorf("%s: ETag %q, want 24 quoted hex digits", r.Path, etag)
			}
			contentType := "application/json;charset=utf-8"
			if base == "/redfish/v1/$metadata" {
				contentType = "application/xml"
			}
			checkValues(t, r, map[string]string{"Content-Type": contentType, "Link": "</redfish/v1/$metadata>; rel=describedby",
				"Allow": "GET, HEAD", "OData-Version": "4.0", "Cache-Control": "no-store", "Vary": "Accept"})
		}
	}
	if !slices.ContainsFunc(d.Records, func(r answerer.Record) bool { return underSensors(r.Path) }) {
		t.Error("no record answered by the relayed controller")
	}
}

// awkwardMockup adds what the plain mockup lacks: a top-level root link that is not an @odata.id,
// a link with both a trailing slash and a fragment to a resource the root links, an expanded
// session member, a dead session holding a fragment link, and an index.xml outside $metadata.
func awkwardMockup(t *testing.T) string {
	t.Helper()
	dir := copyMockup(t, filepath.Join(t.TempDir(), "awkward"))
	rootFile := filepath.Join(dir, "index.json")
	data, err := os.ReadFile(rootFile)
	if err != nil {
		t.Fatal(err)
	}
	data = bytes.Replace(data, []byte("{"), []byte(`{"Extra": {"@odata.nextLink": "/redfish/v1/Managers/BMC"}, `), 1)
	if err := os.WriteFile(rootFile, data, 0o600); err != nil {
		t.Fatal(err)
	}
	addResource(t, dir, "Pages", `{"@odata.id": "/redfish/v1/Pages", "Members": [], `+
		`"Members@odata.nextLink": "/redfish/v1/Pages?$skip=1", "Oem": {"@odata.nextLink": "/redfish/v1/Pages?$skip=2"}, `+
		`"Deep": `+strings.Repeat(`{"a": `, 63)+"1"+
		strings.Repeat("}", 63)+`}`)
	addResource(t, dir, "Oddities", `{"@odata.id": "/redfish/v1/Oddities", `+
		`"A": {"@odata.id": "/redfish/v1/Chassis/#/Members/1"}, "B": {"@odata.id": "/redfish/v1/Chassis#/Members/0"}, `+
		`"C": {"@odata.id": "/redfish/v1/Nowhere"}, "Media": {"Image": "/redfish/v1/Nowhere"}, `+
		`"D": {"@odata.id": "/redfish/v1/Nowhere#/x"}, "E": {"@odata.id": "/redfish/v1/Elsewhere/"}, `+
		`"F": {"@odata.id": "/redfish/v1/Odd%2Fities"}, "G": {"@odata.id": "/redfish/v1//Oddities"}, `+
		`"H": {"@odata.id": "/redfish/v1/Gone#/x"}}`)
	addResource(t, dir, "SessionService/Sessions", `{"@odata.id": "/redfish/v1/SessionService/Sessions", "Members": [`+
		`{"@odata.id": "/redfish/v1/SessionService/Sessions/1234567890ABCDEF", `+
		`"Links": {"Account": {"@odata.id": "/redfish/v1/AccountService"}}}, `+
		`{"@odata.id": "/redfish/v1/SessionService/Sessions/1234567890ABCDEG"}]}`)
	addResource(t, dir, "SessionService/Sessions/1234567890ABCDEF",
		`{"@odata.id": "/redfish/v1/SessionService/Sessions/1234567890ABCDEF", `+
			`"Oem": {"@odata.id": "/redfish/v1/AccountService#/Dead"}}`)
	reachable(t, dir, "Oddities", "Pages")
	if err := os.MkdirAll(filepath.Join(dir, "Chassis", "Stray"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Chassis", "Stray", "index.xml"), []byte("<Stray/>"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// checkScripted requires each scripted failure, once a body links it, to be fetched in its own form: its status, the
// failures' header set and its content type and body.
func checkScripted(t *testing.T) {
	t.Helper()
	plant := &fixtures.Plant{}
	for i, f := range wantFailures {
		plant.Edits = append(plant.Edits, fixtures.Add{Path: "/redfish/v1", Member: "Scripted" + strconv.Itoa(i),
			JSON: `{"@odata.id": "` + f.path + `"}`})
	}
	recs, _, err := fixtures.Records(mockup, 1, now, plant)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range wantFailures {
		i := slices.IndexFunc(recs, func(r answerer.Record) bool { return r.Path == f.path })
		if i < 0 {
			t.Errorf("%s: linked, yet not fetched", f.path)
			continue
		}
		r := recs[i]
		names := []string{"Date", "Content-Type", "Content-Length"}
		if f.contentType == "" {
			names = []string{"Date", "Content-Length"}
		}
		if got := headerNames(r.Headers); !slices.Equal(got, names) {
			t.Errorf("%s: headers %v, want %v", r.Path, got, names)
		}
		if ct, _ := header(r.Headers, "Content-Type"); r.Status != f.status || ct != f.contentType || !f.body(r.Body) {
			t.Errorf("%s: %d %q %q, want the scripted %d %q", r.Path, r.Status, ct, r.Body, f.status, f.contentType)
		}
	}
}

func TestRawDump(t *testing.T) {
	t.Run("T-STUB-210", func(t *testing.T) {
		checkRawDump(t, mockup)
		checkScripted(t)
		machines.Each(t, nil, eachVariant(rawDumpHolds))
	})
	t.Run("awkward links", func(t *testing.T) { checkRawDump(t, awkwardMockup(t)) })
}

func contentType(hs [][2]string) string {
	for _, h := range hs {
		if strings.EqualFold(h[0], "Content-Type") {
			return h[1]
		}
	}
	return ""
}

func checkCaptureDir(t *testing.T, mockupDir string) {
	t.Helper()
	raw, _ := rawFrom(t, mockupDir, 1)
	dir, d := dirFrom(t, mockupDir, 1)

	served := map[string]answerer.Record{}
	for _, r := range raw.Records {
		if parentOf(r.Path) == r.Path {
			served[r.Path] = r
		}
	}
	for i, req := range d.Requests {
		if req.Seq != i+1 || req.Method != "GET" && req.Phase != "session" || req.Reason != http.StatusText(req.Status) {
			t.Errorf("request %d: %d %s %s %d %q", i, req.Seq, req.Method, req.URL, req.Status, req.Reason)
			continue
		}
		// The root is read first, without credentials, as capture's first request is.
		want := [][2]string{{"Host", "bmc.example"}, {"X-Auth-Token", "<redacted:32>"}}
		if i == 0 {
			want = [][2]string{{"Host", "bmc.example"}}
			if req.Phase != "session" || req.URL != "/redfish/v1/" {
				t.Errorf("the first line is %s %s, want the root read by capture's session phase", req.Phase, req.URL)
			}
		}
		if req.Method != "GET" {
			continue // the login and the logout
		}
		if !slices.Equal(req.ReqHeaders, want) {
			t.Errorf("%s: request headers %v, want %v", req.URL, req.ReqHeaders, want)
		}
		r, ok := served[strings.TrimSuffix(req.URL, "/")]
		body, err := d.Body(req)
		switch {
		case err != nil:
			t.Errorf("%s: %v", req.URL, err)
		case !ok:
			// Only what the mockup lacks and capture would ask for is answered without a record: 404.
			if req.Status != http.StatusNotFound || len(body) != 0 {
				t.Errorf("%s: no record in the crawl, yet answered %d with %d bytes", req.URL, req.Status, len(body))
			}
			continue
		case req.Phase == "crawl" || i == 0:
			if req.Status != r.Status || !bytes.Equal(body, r.Body) {
				t.Errorf("%s: answer differs from the crawl's", req.URL)
			}
			// A 404 for a path the mockup lacks is dated by the form's own draw, so its Date is not compared.
			got, want := asArrived(req.RespHeaders), r.Headers
			if r.Status == http.StatusNotFound {
				drop := func(h answerer.Header) bool { return h.Name == "Date" }
				got, want = slices.DeleteFunc(got, drop), slices.DeleteFunc(slices.Clone(want), drop)
			}
			if !slices.Equal(got, want) {
				t.Errorf("%s: headers %v are %v, want the crawl's %v", req.URL, req.RespHeaders, got, want)
			}
		}
		if underSensors(req.URL) {
			allows := 0
			for _, h := range req.RespHeaders {
				if h == [2]string{"Allow", "GET, PATCH"} {
					allows++
				}
			}
			if allows != 2 {
				t.Errorf("%s: %d Allow: GET, PATCH headers, want the two unmerged", req.URL, allows)
			}
		}
		extensions := map[string]string{"text/html": ".html", "text/plain": ".txt", "application/xml": ".xml", "": ".bin"}
		wantFile := extensions[contentType(req.RespHeaders)]
		if wantFile == "" {
			wantFile = ".json"
		}
		if want := "bodies/" + strconv.Itoa(req.Seq) + wantFile; len(body) > 0 && (req.Body == nil || req.Body.File != want) {
			t.Errorf("%s: body file %+v, want %s", req.URL, req.Body, want)
		}
	}
	const (
		log1  = "/redfish/v1/Systems/437XR1138R2/LogServices/Log1/Entries"
		store = "/redfish/v1/UpdateService/LocalImageStore"
	)
	for _, want := range []capdir.Link{
		{From: "/redfish/v1/Systems/437XR1138R2/VirtualMedia/CD2", Pointer: "/Image", Raw: store + "/49", Key: store + "/49",
			Action: "skipped", Rule: "image"},
		// Capture reads the store's member before the virtual media that names it as an image.
		{From: store, Pointer: "/Members/0/@odata.id", Raw: store + "/49", Key: store + "/49", Action: "fetched"},
		{From: store + "/49", Pointer: "/@odata.id", Raw: store + "/49", Key: store + "/49", Action: "fetched"},
		// A page the mockup lacks is requested, as capture requests it, and answered 404.
		{From: log1, Pointer: "/@odata.nextLink", Raw: log1 + "?$skiptoken=2", Key: log1 + "?$skiptoken=2", Action: "fetched"},
		{From: "/redfish/v1/Chassis/1U/EnvironmentMetrics", Pointer: "/TemperatureCelsius/DataSourceUri",
			Raw: "/redfish/v1/Chassis/1U/Sensors/CPU1Temp", Key: "/redfish/v1/Chassis/1U/Sensors/CPU1Temp", Action: "skipped",
			Rule: "uri"},
		{From: "/redfish/v1/SessionService/Sessions", Pointer: "/Members/0/@odata.id",
			Raw: "/redfish/v1/SessionService/Sessions/1234567890ABCDEF",
			Key: "/redfish/v1/SessionService/Sessions/1234567890ABCDEF", Action: "skipped", Rule: "session"},
	} {
		if !slices.Contains(linksOf(t, d), want) {
			t.Errorf("links.jsonl has no %+v", want)
		}
	}
	if !slices.ContainsFunc(d.Requests, func(r capdir.Request) bool { return r.URL == store+"/49" }) {
		t.Errorf("the record %s/49 has no request line", store)
	}
	for _, action := range []capdir.Action{"fetched", "fragment", "external", "skipped"} {
		if !slices.ContainsFunc(linksOf(t, d), func(l capdir.Link) bool { return l.Action == action }) {
			t.Errorf("no %s link in links.jsonl", action)
		}
	}
	// A complete crawl leaves nothing unfetched: capture writes that only of a run it stopped.
	if slices.ContainsFunc(linksOf(t, d), func(l capdir.Link) bool { return l.Action == "unfetched" }) {
		t.Error("an unfetched link in a complete crawl")
	}

	for i, req := range d.Requests {
		if req.Timing.TTFB > req.Timing.Total || req.Reused != (i > 0) ||
			i > 0 && (req.Timing.DNS != 0 || req.Timing.Connect != 0 || req.Timing.TLS != 0) {
			t.Errorf("%s: timing %+v, reused %v", req.URL, req.Timing, req.Reused)
		}
	}
	if first := d.Requests[0].Timing; first.DNS == 0 || first.Connect == 0 || first.TLS == 0 || first.Total == 0 {
		t.Errorf("the first request paid for no lookup, connection or handshake: %+v", first)
	}
	const system = "/redfish/v1/Systems/437XR1138R2"
	got := d.Capture
	// What the run's clock, settings and handshake make is held to its shape; the rest is held whole below.
	if !got.End.After(got.Start) || got.Limits.MaxMembers == nil || *got.Limits.MaxMembers != 2000 ||
		got.TLS.Subject != "CN=bmc.example" || got.TLS.Version == "" || got.TLS.LeafSHA256 == "" ||
		got.Guards.Backoff != 0 || got.Guards.Errors != 0 || got.Skew == nil {
		t.Errorf("the run's end %v, member cap %v, certificate %+v, guards %+v and skew %+v are not those of a clean run",
			got.End, got.Limits.MaxMembers, got.TLS, got.Guards, got.Skew)
	}
	want := capdir.Capture{Format: 1, Tool: marker.Fixtures.Name(), Start: now, End: got.End,
		Target: "https://bmc.example", PlatformID: "fixture-" + filepath.Base(mockupDir), Role: "bmc", Stop: "complete",
		Auth: "session", Logout: "ok", Pass2: "none", Probes: capdir.Probes{Catalogue: 1}, Limits: got.Limits, TLS: got.TLS,
		Guards: got.Guards, Skew: got.Skew,
		// Capture writes the cap of every log entry collection it reaches, in the order it reaches them, the
		// system's power state before and after, and the session count it finds.
		Caps: []capdir.Cap{{Collection: system + "/LogServices/Log1/Entries", Pages: 2, Entries: 2, Count: new(2)},
			{Collection: "/redfish/v1/Managers/BMC/LogServices/Log/Entries", Pages: 1, Entries: 1, Count: new(1)}},
		HostState: capdir.HostState{Start: map[string]string{system: "On"}, End: map[string]string{system: "On"},
			Changed: new(false)},
		Sessions: capdir.Sessions{Start: &capdir.SessionCount{Count: 2}, End: &capdir.SessionCount{Count: 2}}}
	// The caps come in the order the crawl reaches them; here they are held as a set.
	byCollection := func(x, y capdir.Cap) int { return strings.Compare(x.Collection, y.Collection) }
	got.Caps = slices.SortedFunc(slices.Values(got.Caps), byCollection)
	want.Caps = slices.SortedFunc(slices.Values(want.Caps), byCollection)
	if got, wantJSON := mustJSON(t, got), mustJSON(t, want); got != wantJSON {
		t.Errorf("capture.json =\n%s\nwant\n%s", got, wantJSON)
	}
	if v := mustJSON(t, d.Volatile); v != `{"complete":false,"resources":[]}` {
		t.Errorf("volatile.json = %s, want it as capture creates it", v)
	}
	if _, err := os.Lstat(filepath.Join(dir, "journal")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the build holds a journal (%v), want none: a complete capture holds none", err)
	}

	data, err := os.ReadFile(filepath.Join(dir, marker.Name))
	if err != nil {
		t.Fatal(err)
	}
	var m struct{ Tool string }
	if json.Unmarshal(data, &m) != nil || m.Tool != marker.Fixtures.Name() {
		t.Errorf("marker %q, want tool %s", data, marker.Fixtures.Name())
	}
}

func TestCaptureDirectory(t *testing.T) {
	t.Run("T-STUB-211", func(t *testing.T) {
		checkCaptureDir(t, mockup)
		machines.Each(t, nil, eachVariant(captureHolds))
	})
	t.Run("T-STUB-222", func(t *testing.T) {
		link := func(from, pointer, raw string, action capdir.Action, rule capdir.Rule) capdir.Link {
			return capdir.Link{From: from, Pointer: pointer, Raw: raw, Key: redfish.ParseRef(raw).Key, Action: action,
				Rule: rule}
		}
		const a, b, c, z, gone = "/redfish/v1/A", "/redfish/v1/B", "/redfish/v1/C", "/redfish/v1/Z", "/redfish/v1/Gone"
		ref := func(member, raw string) string { return `"` + member + `": {"@odata.id": "` + raw + `"}` }
		target := func(action, raw string) string { return `"#` + action + `": {"target": "` + raw + `"}` }
		plainA := func(k string) string { return ref("L", k) + ", " + ref("S", k+"/") + ", " + ref("F", k+"#/x") }
		plainB := func(k string) string { return `"Actions": {` + target("K.Do", k) + `}` }
		upload := func(k string) string { return `"HttpPushUri": "` + k + `"` }
		info := func(k string) string { return `"@Redfish.ActionInfo": "` + k + `"` }
		for _, tc := range []struct {
			name, k, bodyA, bodyB, bodyC, record string
			want                                 []capdir.Link
		}{
			{"a record after the tainting body looks forward", z, plainA(z), plainB(z), "", "", []capdir.Link{
				link(a, "/L/@odata.id", z, "skipped", "action"),
				link(a, "/S/@odata.id", z+"/", "alias", ""),
				link(a, "/F/@odata.id", z+"#/x", "fragment", ""),
				link(b, "/Actions/#K.Do/target", z, "skipped", "action"),
				link(c, "/L/@odata.id", z, "skipped", "action"),
				link(c, "/F/@odata.id", z+"#/y", "skipped", "action")}},
			{"a record before it is not tainted", "/redfish/v1/AA", plainA("/redfish/v1/AA"), plainB("/redfish/v1/AA"), "", "",
				[]capdir.Link{
					link(a, "/L/@odata.id", "/redfish/v1/AA", "fetched", ""),
					link(a, "/S/@odata.id", "/redfish/v1/AA/", "alias", ""),
					link(a, "/F/@odata.id", "/redfish/v1/AA#/x", "fragment", ""),
					link(b, "/Actions/#K.Do/target", "/redfish/v1/AA", "skipped", "action"),
					link(c, "/L/@odata.id", "/redfish/v1/AA", "fetched", ""),
					link(c, "/F/@odata.id", "/redfish/v1/AA#/y", "fragment", "")}},
			{"an upload URI an @odata.id names is fetched, whichever is read first", z, ref("L", z) + ", " +
				ref("F", z+"#/x"), upload(z), ref("F", z+"#/y") + ", " + ref("L", z), "", []capdir.Link{
				link(a, "/L/@odata.id", z, "fetched", ""),
				link(a, "/F/@odata.id", z+"#/x", "fragment", ""),
				link(b, "/HttpPushUri", z, "skipped", "upload"),
				link(c, "/F/@odata.id", z+"#/y", "fragment", ""),
				link(c, "/L/@odata.id", z, "fetched", "")}},
			{"an upload URI read first is lifted by a later @odata.id", z, upload(z), ref("F", z+"#/x") + ", " + info(z),
				ref("L", z), "", []capdir.Link{
					link(a, "/HttpPushUri", z, "skipped", "upload"),
					link(b, "/F/@odata.id", z+"#/x", "fragment", ""),
					link(b, "/@Redfish.ActionInfo", z, "fetched", ""),
					link(c, "/L/@odata.id", z, "fetched", "")}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				dir := copyMockup(t, filepath.Join(t.TempDir(), "mockup"))
				addResource(t, dir, "A", "{"+tc.bodyA+"}")
				addResource(t, dir, "B", "{"+tc.bodyB+"}")
				addResource(t, dir, "C", "{"+cmp.Or(tc.bodyC, ref("L", tc.k)+", "+ref("F", tc.k+"#/y"))+"}")
				addResource(t, dir, strings.TrimPrefix(tc.k, "/redfish/v1/"), cmp.Or(tc.record, `{"Name": "K"}`))
				// The crawl reads A, B and C in that order; a key whose record comes first is read between A and B.
				if strings.HasPrefix(tc.k, "/redfish/v1/AA") {
					reachable(t, dir, "A", "AA", "B", "C")
				} else {
					reachable(t, dir, "A", "B", "C")
				}
				_, d := dirFrom(t, dir, 1)
				var got []capdir.Link
				for _, l := range linksOf(t, d) {
					if l.From == a || l.From == b || l.From == c || l.From == tc.k {
						got = append(got, l)
					}
				}
				if !reflect.DeepEqual(got, tc.want) {
					t.Errorf("the links of A, B and C are\n%s\nwant\n%s", mustJSON(t, got), mustJSON(t, tc.want))
				}
				// The key is requested when a link fetches it; a key tainted before it is read never is.
				read := slices.ContainsFunc(tc.want, func(l capdir.Link) bool { return l.Key == tc.k && l.Action == "fetched" })
				if got := slices.ContainsFunc(d.Requests, func(r capdir.Request) bool { return r.URL == tc.k }); got != read {
					t.Errorf("%s has a request line: %v, want %v", tc.k, got, read)
				}
			})
		}
	})
	t.Run("the clock in UTC to the whole second", func(t *testing.T) {
		offset := now.In(time.FixedZone("CET", 3600)).Add(123456789 * time.Nanosecond)
		for _, form := range forms {
			want, got := filepath.Join(t.TempDir(), "want"), filepath.Join(t.TempDir(), "got")
			if _, err := fixtures.Build(mockup, want, form, 1, now, nil); err != nil {
				t.Fatal(err)
			}
			if _, err := fixtures.Build(mockup, got, form, 1, offset, nil); err != nil {
				t.Fatal(err)
			}
			if !maps.EqualFunc(outputFiles(t, want), outputFiles(t, got), bytes.Equal) {
				t.Errorf("form %d: a clock off UTC and off the second built another output", form)
			}
		}
	})
	t.Run("the platform id names the mockup a symlink leads to", func(t *testing.T) {
		abs, err := filepath.Abs(mockup)
		if err != nil {
			t.Fatal(err)
		}
		_, d := dirFrom(t, mustSymlink(t, abs, filepath.Join(t.TempDir(), "link")), 1)
		if d.Capture.PlatformID != "fixture-public-rackmount1" {
			t.Fatalf("platform id %q, want fixture-public-rackmount1", d.Capture.PlatformID)
		}
	})
}

func TestDeterminism(t *testing.T) {
	t.Run("T-STUB-214", func(t *testing.T) {
		_, a := rawFrom(t, mockup, 7)
		_, b := rawFrom(t, mockup, 7)
		if fa, fb := filesUnder(t, a), filesUnder(t, b); !maps.EqualFunc(fa, fb, bytes.Equal) {
			t.Error("two crawl directories from the same seed differ")
		}
		dirA, _ := dirFrom(t, mockup, 7)
		dirB, _ := dirFrom(t, mockup, 7)
		if fa, fb := filesUnder(t, dirA), filesUnder(t, dirB); !maps.EqualFunc(fa, fb, bytes.Equal) {
			t.Error("two capture directories from the same seed differ")
		}

		one, _ := rawFrom(t, mockup, 7)
		other, _ := rawFrom(t, mockup, 8)
		if len(one.Records) != len(other.Records) {
			t.Fatalf("another seed: %d records against %d", len(one.Records), len(other.Records))
		}
		datesDiffer := false
		for i, r := range one.Records {
			o := other.Records[i]
			if r.Path != o.Path || r.Status != o.Status || !bytes.Equal(r.Body, o.Body) ||
				!slices.Equal(headerNames(r.Headers), headerNames(o.Headers)) {
				t.Fatalf("record %d: %s %d against %s %d; another seed changed the structure",
					i, r.Path, r.Status, o.Path, o.Status)
			}
			if e1, ok := header(r.Headers, "ETag"); ok {
				if e2, _ := header(o.Headers, "ETag"); e1 == e2 {
					t.Errorf("%s: ETag %s under both seeds", r.Path, e1)
				}
			}
			d1, _ := header(r.Headers, "Date")
			d2, _ := header(o.Headers, "Date")
			datesDiffer = datesDiffer || d1 != d2
		}
		if !datesDiffer {
			t.Error("another seed left every Date the same")
		}

		for _, form := range append(slices.Clone(forms), fixtures.LocalTrace) {
			outA, mA := plantedBuild(t, form, fixtures.Default())
			outB, mB := plantedBuild(t, form, fixtures.Default())
			if !maps.EqualFunc(outputFiles(t, outA), outputFiles(t, outB), bytes.Equal) {
				t.Errorf("form %d: two planted builds from the same seed differ", form)
			}
			if len(mA) == 0 {
				t.Errorf("form %d: a planted build gave no manifest entries", form)
			}
			if !reflect.DeepEqual(mA, mB) {
				t.Errorf("form %d: two planted builds from the same seed gave different manifests", form)
			}
		}
	})
	t.Run("a resource added moves no other record's values", func(t *testing.T) {
		grown := copyMockup(t, filepath.Join(t.TempDir(), "grown"))
		extra := `{"@odata.id": "/redfish/v1/Chassis/1U/SensorsOld", "Name": "a sibling named like Sensors"}`
		addResource(t, grown, "Chassis/1U/SensorsOld", extra)
		before, _ := rawFrom(t, mockup, 7)
		after, _ := rawFrom(t, grown, 7)
		old := map[string]answerer.Record{}
		for _, r := range before.Records {
			old[r.Path] = r
		}
		for _, r := range after.Records {
			if r.Path == "/redfish/v1/Chassis/1U/SensorsOld" {
				if got := headerNames(r.Headers); !slices.Equal(got, bmcSet) {
					t.Errorf("SensorsOld: headers %v; only a Sensors element is relayed, want %v", got, bmcSet)
				}
				continue
			}
			if o, ok := old[r.Path]; !ok || !slices.Equal(o.Headers, r.Headers) || !bytes.Equal(o.Body, r.Body) {
				t.Errorf("%s changed when another resource was added", r.Path)
			}
		}
	})
}

func TestRefusedInputs(t *testing.T) {
	t.Run("T-STUB-215", func(t *testing.T) {
		tmp := t.TempDir()
		repo := gitRepo(t)
		ignored := copyMockup(t, filepath.Join(repo, "raw", "m"))
		marked := copyMockup(t, filepath.Join(tmp, "marked"))
		plantMarker(t, marked)
		for name, c := range map[string]struct {
			input  func() string
			reason string
		}{
			"under captures": {func() string { return copyMockup(t, filepath.Join(tmp, "captures", "x")) }, "captures"},
			"ignored by git": {func() string { return ignored }, "ignored by git"},
			"below a directory git ignores": {func() string {
				return copyMockup(t, filepath.Join(repo, "raw", "a", "b", "m"))
			}, "ignored by git"},
			"a symlink to a directory git ignores": {func() string {
				return mustSymlink(t, ignored, filepath.Join(repo, "innocent"))
			}, "ignored by git"},
			"a symlink from outside the work tree to one": {func() string {
				return mustSymlink(t, ignored, filepath.Join(tmp, "innocent"))
			}, "ignored by git"},
			"a symlink to a marked tree": {func() string {
				return mustSymlink(t, marked, filepath.Join(tmp, "clean-looking"))
			}, marker.Name},
			"marked at its root": {func() string { return marked }, marker.Name},
			"marked below": {func() string {
				p := copyMockup(t, filepath.Join(tmp, "below"))
				plantMarker(t, filepath.Join(p, "Chassis", "1U", "Sensors"))
				return p
			}, marker.Name},
			"marked two levels above": {func() string {
				plantMarker(t, filepath.Join(tmp, "above"))
				return copyMockup(t, filepath.Join(tmp, "above", "a", "mockup"))
			}, marker.Name},
		} {
			t.Run(name, func(t *testing.T) {
				in := c.input()
				for _, form := range forms {
					out := filepath.Join(t.TempDir(), "out")
					_, err := fixtures.Build(in, out, form, 1, now, nil)
					if err == nil || !strings.Contains(err.Error(), c.reason) {
						t.Fatalf("form %d: Build = %v, want a refusal naming %s", form, err, c.reason)
					}
					if _, err := os.Lstat(out); !errors.Is(err, fs.ErrNotExist) {
						t.Fatalf("form %d: a refused Build created its output (%v)", form, err)
					}
				}
			})
		}
		for name, input := range map[string]func() string{
			"a name only like captures":   func() string { return copyMockup(t, filepath.Join(tmp, "captures-old", "m")) },
			"in a work tree, not ignored": func() string { return copyMockup(t, filepath.Join(repo, "kept", "m")) },
			"a symlink to one not ignored": func() string {
				return mustSymlink(t, copyMockup(t, filepath.Join(repo, "kept", "n")), filepath.Join(repo, "link"))
			},
			"a symlink to a clean mockup": func() string {
				abs, _ := filepath.Abs(mockup)
				return mustSymlink(t, abs, filepath.Join(tmp, "link"))
			},
		} {
			t.Run(name, func(t *testing.T) {
				in := input()
				for _, form := range forms {
					out := filepath.Join(t.TempDir(), "out")
					if _, err := fixtures.Build(in, out, form, 1, now, nil); err != nil {
						t.Fatalf("form %d: Build = %v, want it built", form, err)
					}
					if info, err := os.Stat(out); err != nil || !info.IsDir() {
						t.Fatalf("form %d: output %v, %v", form, info, err)
					}
				}
			})
		}
		t.Run("git not installed", func(t *testing.T) {
			t.Setenv("PATH", t.TempDir())
			for _, form := range forms {
				out := filepath.Join(t.TempDir(), "out")
				_, err := fixtures.Build(mockup, out, form, 1, now, nil)
				if err == nil || !strings.Contains(err.Error(), "cannot be checked against git") {
					t.Fatalf("form %d: Build = %v, want a refusal that git cannot check it", form, err)
				}
				if _, err := os.Lstat(out); !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("form %d: a refused Build created its output (%v)", form, err)
				}
			}
		})
		t.Run("an output that exists", func(t *testing.T) {
			for _, form := range forms {
				file := filepath.Join(t.TempDir(), "taken")
				if err := os.WriteFile(file, []byte("keep"), 0o600); err != nil {
					t.Fatal(err)
				}
				emptyDir := t.TempDir()
				for _, out := range []string{file, emptyDir} {
					if _, err := fixtures.Build(mockup, out, form, 1, now, nil); err == nil {
						t.Errorf("form %d into %s: Build = nil, want a refusal", form, out)
					}
				}
				if data, _ := os.ReadFile(file); string(data) != "keep" {
					t.Errorf("form %d: a refused Build changed the existing file to %q", form, data)
				}
				if entries, _ := os.ReadDir(emptyDir); len(entries) != 0 {
					t.Errorf("form %d: a refused Build wrote into the existing directory", form)
				}
			}
		})
		t.Run("a form it does not know", func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "out")
			if _, err := fixtures.Build(mockup, out, fixtures.Form(0), 1, now, nil); err == nil {
				t.Fatal("Build = nil, want a refusal")
			}
		})
	})
	tmp := t.TempDir()
	outside := filepath.Join(tmp, "outside")
	addResource(t, outside, ".", `{"@odata.id": "/redfish/v1/Leak", "Name": "outside the mockup"}`)
	for name, c := range map[string]struct {
		input  func() string
		reason string
	}{
		"a body that is not JSON": {func() string {
			m := copyMockup(t, filepath.Join(tmp, "broken"))
			addResource(t, m, "Chassis/Broken", `{"@odata.id": "/redfish/v1/Chassis/Broken", `)
			return m
		}, "Chassis/Broken"},
		"a body nested deeper than 64 levels": {func() string {
			m := copyMockup(t, filepath.Join(tmp, "deep"))
			addResource(t, m, "Chassis/Deep", strings.Repeat(`{"a": `, 65)+"1"+strings.Repeat("}", 65))
			return m
		}, "Chassis/Deep"},
		"no session collection": {func() string {
			m := copyMockup(t, filepath.Join(tmp, "sessionless"))
			if err := os.RemoveAll(filepath.Join(m, "SessionService", "Sessions")); err != nil {
				t.Fatal(err)
			}
			return m
		}, "session collection"},
		"a symlink to a mockup below a marker": {func() string {
			plantMarker(t, filepath.Join(tmp, "marked-above"))
			m := copyMockup(t, filepath.Join(tmp, "marked-above", "mockup"))
			return mustSymlink(t, m, filepath.Join(tmp, "unmarked-link"))
		}, marker.Name},
		"a file that resolves outside the mockup": {func() string {
			m := copyMockup(t, filepath.Join(tmp, "leaky"))
			if err := os.MkdirAll(filepath.Join(m, "Leak"), 0o700); err != nil {
				t.Fatal(err)
			}
			mustSymlink(t, filepath.Join(outside, "index.json"), filepath.Join(m, "Leak", "index.json"))
			return m
		}, "Leak"},
	} {
		t.Run("refuses "+name+", leaving nothing", func(t *testing.T) {
			in := c.input()
			for _, form := range forms {
				out := filepath.Join(t.TempDir(), "out")
				_, err := fixtures.Build(in, out, form, 1, now, nil)
				if err == nil || !strings.Contains(err.Error(), c.reason) {
					t.Fatalf("form %d: Build = %v, want a refusal naming %s", form, err, c.reason)
				}
				if _, err := os.Lstat(out); !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("form %d: a refused Build left its output (%v)", form, err)
				}
			}
		})
	}
	t.Run("refuses a capture directory git does not ignore, making nothing", func(t *testing.T) {
		repo := ignoringTree(t)
		out := filepath.Join(repo, "out")
		if _, err := fixtures.Build(mockup, out, fixtures.CaptureDir, 1, now, nil); err == nil {
			t.Fatal("Build = nil, want a refusal")
		}
		if _, err := os.Lstat(out); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("a refused Build made its output (%v)", err)
		}
		if _, err := fixtures.Build(mockup, filepath.Join(repo, "ignored", "out"), fixtures.CaptureDir, 1, now, nil); err != nil {
			t.Fatalf("Build where git ignores the output = %v, want it built", err)
		}
	})
	t.Run("a capture directory refused after it was made is removed", func(t *testing.T) {
		// The platform id is the mockup's name, and capture.json refuses one that is not UTF-8.
		in := filepath.Join(tmp, "caf\xe9")
		if err := os.Mkdir(in, 0o700); errors.Is(err, syscall.EILSEQ) {
			t.Skipf("the filesystem refuses a name that is not UTF-8: %v", err)
		} else if err != nil {
			t.Fatal(err)
		}
		copyMockup(t, in)
		out := filepath.Join(t.TempDir(), "out")
		if _, err := fixtures.Build(in, out, fixtures.CaptureDir, 1, now, nil); err == nil {
			t.Fatal("Build = nil, want a refusal")
		}
		if _, err := os.Lstat(out); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("a refused Build left its output (%v)", err)
		}
	})
	t.Run("a build, built or refused, leaves no file open", func(t *testing.T) {
		count := func() int {
			entries, err := os.ReadDir("/proc/self/fd")
			if err != nil {
				t.Skip("no /proc/self/fd")
			}
			return len(entries)
		}
		marked := copyMockup(t, filepath.Join(tmp, "fd-marked"))
		plantMarker(t, marked)
		rawFrom(t, mockup, 1)
		before := count()
		for _, form := range forms {
			if _, err := fixtures.Build(mockup, filepath.Join(t.TempDir(), "out"), form, 1, now, nil); err != nil {
				t.Fatal(err)
			}
			if _, err := fixtures.Build(marked, filepath.Join(t.TempDir(), "out"), form, 1, now, nil); err == nil {
				t.Fatal("Build = nil, want a refusal")
			}
		}
		if after := count(); after != before {
			t.Fatalf("%d files open after building, %d before", after, before)
		}
	})
	for name, c := range map[string]struct {
		input func() string
		check func(t *testing.T, d *crawl)
	}{
		"a directory named like the marker above": {func() string {
			if err := os.MkdirAll(filepath.Join(tmp, "above-dir", marker.Name), 0o700); err != nil {
				t.Fatal(err)
			}
			return copyMockup(t, filepath.Join(tmp, "above-dir", "mockup"))
		}, func(*testing.T, *crawl) {}},
		"a symlinked directory, not followed": {func() string {
			m := copyMockup(t, filepath.Join(tmp, "dirlink"))
			mustSymlink(t, outside, filepath.Join(m, "Leak"))
			return m
		}, func(t *testing.T, d *crawl) {
			leaked := func(r answerer.Record) bool { return strings.HasPrefix(r.Path, "/redfish/v1/Leak") }
			if slices.ContainsFunc(d.Records, leaked) {
				t.Error("a resource served through a symlinked directory")
			}
		}},
		"a symlinked file inside, read": {func() string {
			m := copyMockup(t, filepath.Join(tmp, "filelink"))
			if err := os.MkdirAll(filepath.Join(m, "Alias"), 0o700); err != nil {
				t.Fatal(err)
			}
			mustSymlink(t, filepath.Join("..", "Chassis", "index.json"), filepath.Join(m, "Alias", "index.json"))
			reachable(t, m, "Alias")
			return m
		}, func(t *testing.T, d *crawl) {
			files := mockupFiles(t, mockup)
			if !slices.ContainsFunc(d.Records, func(r answerer.Record) bool {
				return r.Path == "/redfish/v1/Alias" && bytes.Equal(r.Body, files["/redfish/v1/Chassis"])
			}) {
				t.Error("no /redfish/v1/Alias record with the file it links to")
			}
		}},
	} {
		t.Run("builds from "+name, func(t *testing.T) {
			in := c.input()
			d, _ := rawFrom(t, in, 1)
			c.check(t, d)
			dirFrom(t, in, 1)
		})
	}
}

// ignoringTree is a git work tree that ignores ignored/.
func ignoringTree(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("/ignored/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "ignored"), 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestTargetForms(t *testing.T) {
	for target, want := range map[string][2]string{
		"203.0.113.50":                     {"https://203.0.113.50", "203.0.113.50"},
		"bmc-planted.example:8443":         {"https://bmc-planted.example:8443", "bmc-planted.example:8443"},
		"https://bmc-planted.example:8443": {"https://bmc-planted.example:8443", "bmc-planted.example:8443"},
	} {
		t.Run(target, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "out")
			if _, err := fixtures.Build(mockup, out, fixtures.CaptureDir, 1, now, &fixtures.Plant{Target: target}); err != nil {
				t.Fatal(err)
			}
			d, err := capdir.OpenCapture(out, capdir.DefaultTotal)
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			if host, _ := firstValue(d.Requests[0].ReqHeaders, "Host"); d.Capture.Target != want[0] || host != want[1] {
				t.Errorf("the capture's target %q and Host %q, want %q and %q", d.Capture.Target, host, want[0], want[1])
			}
		})
	}
}
