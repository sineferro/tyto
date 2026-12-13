// SPDX-License-Identifier: BSD-3-Clause

package fixtures_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/identity"
	"github.com/sineferro/tyto/testing/fixtures"
)

// passesBuild is the capture-directory form with the probes and the second pass, read back.
func passesBuild(t *testing.T, plant *fixtures.Plant) (string, fixtures.Manifest, *capdir.Dir) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "capture")
	m, err := fixtures.Build(mockup, out, fixtures.CaptureDirPasses, 1, now, plant)
	if err != nil {
		t.Fatal(err)
	}
	d, err := capdir.OpenCapture(out, capdir.DefaultTotal)
	if err != nil {
		t.Fatalf("the build does not read back: %v", err)
	}
	t.Cleanup(func() { d.Close() })
	return out, m, d
}

// passed holds when each pass-2 line repeats a crawl line, in order, and volatile.json has one complete entry for it;
// it returns the pass-2 lines by URL.
func passed(t *testing.T, d *capdir.Dir) map[string]capdir.Request {
	t.Helper()
	second := phaseLines(d, "pass2")
	if len(second) == 0 || len(d.Volatile.Resources) != len(second) || d.Capture.Pass2 != "all" || !d.Volatile.Complete {
		t.Fatalf("%d pass-2 lines; volatile.json complete %v with %d entries, pass2 %q; want all, complete, one each",
			len(second), d.Volatile.Complete, len(d.Volatile.Resources), d.Capture.Pass2)
	}
	byURL := map[string]capdir.Request{}
	for i, l := range second {
		e := d.Volatile.Resources[i]
		first := d.Requests[e.First-1]
		if l.URL != first.URL || l.From != "" || l.Status != 200 || l.Body == nil {
			t.Errorf("pass-2 line %d: %s from %q, status %d; want %s from nothing, 200 with a body", l.Seq, l.URL, l.From,
				l.Status, first.URL)
		}
		// The ETag is kept as the first line has it; the Date alone is drawn again.
		tag1, _ := firstValue(first.RespHeaders, "ETag")
		tag2, _ := firstValue(l.RespHeaders, "ETag")
		date1, _ := firstValue(first.RespHeaders, "Date")
		date2, _ := firstValue(l.RespHeaders, "Date")
		if tag1 == "" || tag2 != tag1 || date2 == date1 {
			t.Errorf("%s: ETag %q then %q, Date %q then %q; want the ETag kept and the Date drawn again", l.URL, tag1, tag2,
				date1, date2)
		}
		if e.URL != l.URL || e.Second != l.Seq || !e.Compared || e.Status != 200 || e.ETagChanged == nil || *e.ETagChanged {
			t.Errorf("volatile.json entry %d = %s, want %s compared from line %d to %d, etagChanged false", i,
				mustJSON(t, e), l.URL, first.Seq, l.Seq)
		}
		byURL[l.URL] = l
	}
	return byURL
}

func TestCaptureDirectoryPasses(t *testing.T) {
	t.Run("T-STUB-220", func(t *testing.T) {
		t.Run("unplanted", func(t *testing.T) {
			_, _, d := passesBuild(t, nil)
			if d.Capture.Probes != (capdir.Probes{Catalogue: 1, Enabled: true}) {
				t.Errorf("capture.json probes %+v, want catalogue 1, enabled", d.Capture.Probes)
			}
			second := passed(t, d)
			for i, e := range d.Volatile.Resources {
				if len(e.Changes) != 0 || *e.LengthChanged || *e.Capped {
					t.Errorf("entry %d = %s, want no change", i, mustJSON(t, e))
				}
				first, err := d.Body(d.Requests[e.First-1])
				if err != nil {
					t.Fatal(err)
				}
				again, err := d.Body(second[e.URL])
				if err != nil || string(again) != string(first) || second[e.URL].Body.File == d.Requests[e.First-1].Body.File {
					t.Errorf("%s: the second body is not the first's bytes in a file of its own (%v)", e.URL, err)
				}
			}
		})

		t.Run("planted", func(t *testing.T) {
			const (
				system  = "/redfish/v1/Systems/S-PLANTED-0001"
				pointer = "/Oem/Planted/S-PLANTED-0001/@odata.id"
			)
			out, m, d := passesBuild(t, fixtures.Default())
			second := passed(t, d)
			at := -1
			for i, e := range d.Volatile.Resources {
				if e.URL == system {
					at = i
					continue
				}
				if len(e.Changes) != 0 || *e.LengthChanged {
					t.Errorf("entry %d = %s, want no change", i, mustJSON(t, e))
				}
			}
			if at < 0 {
				t.Fatalf("volatile.json lists no %s", system)
			}
			e := d.Volatile.Resources[at]
			if want := []capdir.Change{{Pointer: pointer, Kind: "value"}}; !reflect.DeepEqual(e.Changes, want) ||
				!*e.LengthChanged || *e.Capped {
				t.Errorf("the planted system's entry = %s, want one value change at %s, lengthChanged", mustJSON(t, e), pointer)
			}
			first, err := d.Body(d.Requests[e.First-1])
			if err != nil {
				t.Fatal(err)
			}
			again, err := d.Body(second[system])
			if err != nil {
				t.Fatal(err)
			}
			var a, b map[string]any
			if err := json.Unmarshal(first, &a); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(again, &b); err != nil {
				t.Fatal(err)
			}
			member := func(doc map[string]any) map[string]any {
				oem, _ := doc["Oem"].(map[string]any)
				planted, _ := oem["Planted"].(map[string]any)
				m, _ := planted["S-PLANTED-0001"].(map[string]any)
				return m
			}
			link, _ := member(a)["@odata.id"].(string)
			if member(b)["@odata.id"] != link+"/" || len(again) != len(first)+1 {
				t.Errorf("the second body's link is %v, %d bytes against %d; want %q, one byte more", member(b)["@odata.id"],
					len(again), len(first), link+"/")
			}
			member(b)["@odata.id"] = link
			if !reflect.DeepEqual(a, b) {
				t.Error("the second body differs from the first by more than the link's /")
			}
			var serial fixtures.Entry
			for _, entry := range m {
				if entry.Value == "S-PLANTED-0001" {
					serial = entry
				}
			}
			want := fixtures.Position{File: "volatile.json", Pointer: "/resources/" + strconv.Itoa(at) + "/changes/0/pointer",
				Notation: "S-PLANTED-0001"}
			if !slices.Contains(serial.Positions, want) {
				t.Errorf("the manifest has no %+v for S-PLANTED-0001", want)
			}
			checkManifest(t, fixtures.CaptureDirPasses, out, m)
		})

		t.Run("the root read without credentials in both passes", func(t *testing.T) {
			_, _, d := passesBuild(t, nil)
			second := passed(t, d)
			for _, l := range []capdir.Request{d.Requests[0], second["/redfish/v1/"]} {
				if l.URL != "/redfish/v1/" || !slices.Equal(l.ReqHeaders, [][2]string{{"Host", "bmc.example"}}) {
					t.Errorf("line %d: %s with %v, want the root with no credentials", l.Seq, l.URL, l.ReqHeaders)
				}
			}
			other := d.Volatile.Resources[1]
			for _, l := range []capdir.Request{d.Requests[other.First-1], second[other.URL]} {
				if !slices.Equal(l.ReqHeaders, [][2]string{{"Host", "bmc.example"}, {"X-Auth-Token", "<redacted:32>"}}) {
					t.Errorf("line %d: %s with %v, want the session token", l.Seq, l.URL, l.ReqHeaders)
				}
			}
		})

		t.Run("the change cap", func(t *testing.T) {
			plant := fixtures.Default()
			plant.Pass2Changes = 1
			_, _, d := passesBuild(t, plant)
			if l := d.Capture.Limits; l.Pass2Changes != 1 || l.MaxLinks != 500000 || l.MaxLinkBytes != 256<<20 {
				t.Errorf("capture.json limits pass2Changes %d, maxLinks %d, maxLinkBytes %d; want 1 and capture's defaults",
					l.Pass2Changes, l.MaxLinks, l.MaxLinkBytes)
			}
			passed(t, d)
			i := slices.IndexFunc(d.Volatile.Resources, func(e capdir.Refetch) bool {
				return e.URL == "/redfish/v1/Systems/S-PLANTED-0001"
			})
			if i < 0 {
				t.Fatal("volatile.json lists no planted system")
			}
			if e := d.Volatile.Resources[i]; len(e.Changes) != 1 || e.Capped == nil || *e.Capped {
				t.Errorf("the planted system's entry = %s, want its one change, not capped", mustJSON(t, e))
			}
		})

		t.Run("deterministic", func(t *testing.T) {
			a, _, _ := passesBuild(t, fixtures.Default())
			b, _, _ := passesBuild(t, fixtures.Default())
			if !reflect.DeepEqual(filesUnder(t, a), filesUnder(t, b)) {
				t.Error("two builds of the same input differ")
			}
		})
	})
}

func TestLogin(t *testing.T) {
	const id = "PLANTEDLOGIN0001"
	_, m, d := passesBuild(t, &fixtures.Plant{Values: []fixtures.Value{{Class: identity.Session, Value: id}}, Login: id})
	t.Run("a planted session's ID is where the BMC and the tool put it, and nowhere else", func(t *testing.T) {
		if loc, _ := firstValue(d.Requests[1].RespHeaders, "Location"); loc != "/redfish/v1/SessionService/Sessions/"+id {
			t.Errorf("the login's Location is %q, want the planted session's", loc)
		}
		// The login's Location and its body, the URL of each line that reads or ends the session, and the body of the
		// session's own read, which the tool makes once its second pass is done.
		want := []fixtures.Position{
			{File: "requests.jsonl", Line: 2, Pointer: "/respHeaders/3/1", Notation: id},
			{File: "bodies/2.json", Pointer: "/@odata.id", Notation: id},
			{File: "bodies/2.json", Pointer: "/Id", Notation: id},
		}
		for i, r := range d.Requests {
			if strings.HasSuffix(r.URL, "/"+id) {
				want = append(want, fixtures.Position{File: "requests.jsonl", Line: i + 1, Pointer: "/url", Notation: id})
			}
			if r.Method == http.MethodGet && strings.HasSuffix(r.URL, "/"+id) {
				want = append(want, fixtures.Position{File: r.Body.File, Pointer: "/@odata.id", Notation: id},
					fixtures.Position{File: r.Body.File, Pointer: "/Id", Notation: id})
			}
		}
		if len(m) != 1 || !samePositions(m[0].Positions, want) {
			t.Errorf("the manifest puts the session at %+v, want %+v", m, want)
		}
	})
}

// samePositions says whether a and b hold the same positions, in any order.
func samePositions(a, b []fixtures.Position) bool {
	sorted := func(ps []fixtures.Position) []string {
		var out []string
		for _, p := range ps {
			out = append(out, fmt.Sprintf("%+v", p))
		}
		slices.Sort(out)
		return out
	}
	return slices.Equal(sorted(a), sorted(b))
}
