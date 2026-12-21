// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/tyto/author/authortest"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/platform/profile"
	"github.com/sineferro/tyto/sanitize"
	"github.com/sineferro/tyto/testing/machines"
)

func TestPageOf(t *testing.T) {
	const log = "/redfish/v1/Log/Entries"
	t.Run("T-ROOST-065", func(t *testing.T) {
		for _, c := range []struct {
			sizes  []int
			step   int
			want   int
			from   profile.From
			judged bool
		}{
			{[]int{2}, 2, 2, profile.Capture, false},
			{[]int{1, 3, 3}, 3, 3, profile.Capture, true},
			{[]int{3, 1}, 3, 3, profile.Capture, true},
			{[]int{0}, 3, 3, profile.Manual, true},
			{[]int{2, 1}, 3, 3, profile.Manual, true},
			{nil, 0, 0, "", true},
		} {
			var ps []pageShape
			for _, n := range c.sizes {
				ps = append(ps, pageShape{members: n, step: c.step})
			}
			got, from, notes := pageOf(ps)
			if got != c.want || from != c.from || (len(notes) == 1) != c.judged || len(notes) > 1 {
				t.Errorf("%v by %d: %d from %s, %v, want %d from %s, judged %v", c.sizes, c.step, got, from, notes, c.want,
					c.from, c.judged)
			}
		}
	})
	t.Run("T-ROOST-132", func(t *testing.T) {
		t.Run("a page's size is the step its next link takes past its own start", func(t *testing.T) {
			for _, c := range []struct {
				name, query, next string
				step              int
				why               string
			}{
				{"a first page", "", log + "?$skip=50", 50, ""},
				{"its path with a slash", "", log + "/?$skip=50", 50, ""},
				{"the parameter's name escaped", "", log + "?%24skip=50", 50, ""},
				{"a later page", "$skip=50", log + "?$skip=100", 50, ""},
				{"a count asked for that agrees", "", log + "?$top=50&$skip=50", 50, ""},
				{"a count asked for that does not", "", log + "?$top=20&$skip=50", 0, oddTop},
				{"a token", "", log + "?$skiptoken=50", 0, oddLink},
				{"a token beside a skip", "", log + "?$skip=50&$skiptoken=x", 0, oddLink},
				{"no query", "", log, 0, oddLink},
				{"a skip that is no count", "", log + "?$skip=-50", 0, oddLink},
				{"another collection", "", "/redfish/v1/Other/Entries?$skip=50", 0, oddLink},
				{"an absolute link", "", "https://192.0.2.1:8443" + log + "?$skip=50", 50, ""},
				{"an absolute link to another collection", "", "https://h/redfish/v1/Other/Entries?$skip=50", 0, oddLink},
				{"an absolute link by a token", "", "https://h" + log + "?$skiptoken=50", 0, oddLink},
				{"an absolute link with no path", "", "https://h?$skip=50", 0, oddLink},
				{"an absolute link whose query alone holds the path", "", "https://h?x=" + log + "?$skip=50", 0, oddLink},
				{"a link of another scheme", "", "ftp://h" + log + "?$skip=50", 0, oddLink},
				{"a step of none", "", log + "?$skip=0", 0, oddStep},
				{"a step back", "$skip=50", log + "?$skip=20", 0, oddStep},
				{"a step past the bound", "", log + "?$skip=65537", 0, oddStep},
				{"a link past the bound", "", log + "?$skip=" + strings.Repeat("0", maxLink) + "50", 0, oddLink},
			} {
				got, ok := pageShapeOf(pageAt(c.query, 2, c.next))
				want := pageShape{owner: "bmc", typ: "LogEntryCollection", members: 2, step: c.step, odd: c.why}
				if !ok || got != want {
					t.Errorf("%s: %+v, %v; want %+v", c.name, got, ok, want)
				}
			}
			for _, query := range []string{"$top=2", "$top=2&$skip=2", "$skip=x", "only"} {
				if got, ok := pageShapeOf(pageAt(query, 2, log+"?$skip=4")); ok {
					t.Errorf("the answer to ?%s is read as the page %+v, want only a page a next link leads to", query, got)
				}
			}
			named := pageAt("", 2, log+"?$skip=50")
			named.Path = "/redfish/v1/Log/Alias"
			if got, ok := pageShapeOf(named); !ok || got.step != 50 {
				t.Errorf("a link in the path the collection names itself by: %+v, %v; want its step", got, ok)
			}
			if _, ok := pageShapeOf(importer.Resource{Body: []byte(`{"Members":[]}`)}); ok {
				t.Error("a collection in one answer is read as a page")
			}
		})
		t.Run("the pages of a type are those of the controller asked for, over every capture", func(t *testing.T) {
			mine, far := pageShape{owner: "bmc", typ: "A", step: 2}, pageShape{owner: "far", typ: "A", step: 3}
			other := pageShape{owner: "bmc", typ: "B", step: 4}
			got := pagesOf([]shapes{{pages: []pageShape{mine, far}}, {pages: []pageShape{other, mine}}}, "bmc", "A")
			if !slices.Equal(got, []pageShape{mine, mine}) {
				t.Errorf("pages %+v, want the BMC's of the type, one of each capture", got)
			}
		})
		t.Run("a later page a capture holds is read beside the first", func(t *testing.T) {
			dir := authortest.Empty(t)
			authortest.Probed(t, dir, machines.Crafted(t, machines.Replace("machines/plain.yaml",
				"collection: {type: ChassisCollection, name: Chassis, members: [/redfish/v1/Chassis/1]}",
				`body: {"@odata.type": "#ChassisCollection.ChassisCollection", Name: Chassis, `+
					`Members: [{"@odata.id": /redfish/v1/Chassis/1}], "Members@odata.nextLink": "/redfish/v1/Chassis?$skip=2"}`)),
				"plain", "cap")
			answered(t, filepath.Join(dir, "captures/sanitized/cap"), "/redfish/v1/Chassis?$skip=2",
				`{"@odata.type":"#ChassisCollection.ChassisCollection","Members":[{"@odata.id":"/redfish/v1/Chassis/1"},`+
					`{"@odata.id":"/redfish/v1/Chassis/1"}],"Members@odata.nextLink":"/redfish/v1/Chassis?$skip=4"}`)
			was := verifyReport
			t.Cleanup(func() { verifyReport = was })
			verifyReport = func(sanitize.Env, map[string]string) error { return nil }
			all, err := Propose(Request{Roost: dir, Capture: "cap"})
			if err != nil {
				t.Fatalf("Propose = %v", err)
			}
			i := slices.IndexFunc(all[0].Fragments, func(f Fragment) bool { return f.Class == PageSize })
			if i < 0 || fmt.Sprint(all[0].Fragments[i].Value) != fmt.Sprint(valued(2)) {
				t.Errorf("proposals %+v, want the size the later page shows full", all[0].Fragments)
			}
		})
		t.Run("pages that give no one size are judged by count, and none proposed", func(t *testing.T) {
			full := pageShape{members: 2, step: 2}
			for _, c := range []struct {
				name string
				odd  pageShape
				want string
			}{
				{"another step", pageShape{members: 3, step: 3}, "by 2 in 2, 3 in 1"},
				{"no step", pageShape{members: 2, odd: oddLink}, "1 of 3 pages " + oddLink},
				{"more members than the step", pageShape{members: 3, step: 2}, "1 of 3 pages show more members"},
			} {
				n, from, notes := pageOf([]pageShape{full, full, c.odd})
				if n != 0 || from != "" || len(notes) != 1 || !strings.Contains(notes[0], c.want) {
					t.Errorf("%s: %d from %q, %v; want none, judged %q", c.name, n, from, notes, c.want)
				}
			}
		})
	})
}

func FuzzSkipOf(f *testing.F) {
	for _, link := range []string{"/x?$skip=50", "/x/?%24skip=50", "/x?$top=50&$skip=50", "/x?$skiptoken=5", "/x", "?$skip=1",
		"/x?$skip=99999999999999999999", "/x?$skip=1&$skip=2", "https://h/x?$skip=50", "http://h?$skip=5", "://x?$skip=1"} {
		f.Add(link, 0)
	}
	f.Add("/x?$skip=100", 50)
	f.Fuzz(func(t *testing.T, link string, start int) {
		n, odd := skipOf(link, start, "/x")
		if n < 0 || n > maxPage || (n == 0) != (odd != "") {
			t.Fatalf("skipOf(%q, %d) = %d, %q; want a size in bounds, or what is odd", link, start, n, odd)
		}
		_, raw, _ := strings.Cut(link, "?")
		if q, err := url.ParseQuery(raw); n > 0 && err == nil && !slices.Contains(q["$skip"], strconv.Itoa(start+n)) &&
			!strings.HasPrefix(q.Get("$skip"), "0") {
			t.Fatalf("skipOf(%q, %d) = %d, which is not the step its link takes", link, start, n)
		}
	})
}

// pageAt is the page a capture shows of the log collection at the query given, with n members and the next link given.
func pageAt(query string, n int, next string) importer.Resource {
	members := strings.TrimSuffix(strings.Repeat(`{"@odata.id":"/x"},`, n), ",")
	return importer.Resource{Path: "/redfish/v1/Log/Entries", Query: query, Body: []byte(
		`{"@odata.id":"/redfish/v1/Log/Entries","@odata.type":"#LogEntryCollection.LogEntryCollection","Members":[` +
			members + `],"Members@odata.nextLink":"` + next + `"}`)}
}
