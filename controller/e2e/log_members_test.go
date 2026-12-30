// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"strings"
	"testing"

	"github.com/sineferro/libhootl/redfish"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/controller"
)

// entryBody is entry n of the log as captured.
func entryBody(n string) string {
	return `{"@odata.id":"` + heldLogged + `/` + n + `","@odata.type":"#LogEntry.v1_9_0.LogEntry","Id":"` + n +
		`","Message":"as captured"}`
}

// membersRig is a controller whose log captured the entries of its collection as members gives them, and says of its members
// what stated does.
func membersRig(t *testing.T, stated string, q profile.Queries, members ...string) *wrig {
	t.Helper()
	return membersRigIn(t, stated, controller.Reads{Queries: q, Bounds: qbound, Bounded: func() {}}, members...)
}

// membersRigIn is membersRig whose controller answers queries as rd says.
func membersRigIn(t *testing.T, stated string, reads controller.Reads, members ...string) *wrig {
	t.Helper()
	tree := writeTree()
	tree[heldLog] = allowing("GET", `{"@odata.id":"`+heldLog+`","Entries":`+ref(heldLogged)+`}`)
	tree[heldLogged] = allowing("GET", `{"@odata.id":"`+heldLogged+`","@odata.type":"#LogEntryCollection.LogEntryCollection",`+
		`"Members":[`+strings.Join(members, ",")+`],"Members@odata.count":2}`)
	for _, n := range []string{"1", "2"} {
		tree[heldLogged+"/"+n] = allowing("GET", entryBody(n))
	}
	tree[heldLogged+"/lost"] = controller.Resource{Status: 404, Body: []byte(`{"error":{}}`)}
	tree[heldLogged+"/empty"] = allowing("GET", "")
	rd := reader{bodies: map[string]string{}}
	for p, res := range tree {
		rd.bodies[p] = string(res.Body)
	}
	w := withReset(writesWith(families[0].forms, nil))
	w.Logs = []controller.EventLog{{Name: "log", Service: heldLog, Entries: heldLogged, Model: platform.LogModel{Capacity: 3,
		Full: "wrap", Members: stated, Entries: map[string]platform.LogEntry{"note": {EntryType: "Oem", Severity: "OK",
			Message: "noted"}}}}}
	reads.From = rd
	return writeRigWith(t, families[0], wrapped, tree, controller.WithWrites(w), controller.WithQueries(reads))
}

// A log's collection holds links or whole entries as its model says, and as the capture does where it says nothing: of what was
// captured before anything is appended, and of what is appended. An expand gives each entry whole, once.
func TestLogMembers(t *testing.T) {
	links := []string{ref(heldLogged + "/1"), ref(heldLogged + "/2")}
	whole := []string{entryBody("1"), entryBody("2")}
	for _, c := range []struct {
		name, stated string
		captured     []string
		whole        bool
	}{
		{"links captured", "", links, false},
		{"whole entries captured", "", whole, true},
		{"none captured", "", nil, false},
		{"links captured, whole stated", "whole", links, true},
		{"whole entries captured, links stated", "links", whole, false},
		{"none captured, whole stated", "whole", nil, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := membersRig(t, c.stated, qServed(2), c.captured...)
			held := []string{"1", "2"}[:len(c.captured)]
			check := func(when string) {
				t.Helper()
				var asLinks, asWhole []string
				for _, n := range held {
					asLinks = append(asLinks, ref(heldLogged+"/"+n))
					asWhole = append(asWhole, r.asViewer(heldLogged+"/"+n, "").body)
				}
				asked := asLinks
				if c.whole {
					asked = asWhole
				}
				for query, want := range map[string][]string{"": asked, qLevels1: asWhole, "$expand=*": asWhole,
					"$skip=1&$top=1": asked[min(1, len(asked)):min(2, len(asked))]} {
					got := r.asViewer(heldLogged, query)
					if got.status != 200 || !strings.Contains(got.body, `"Members":[`+strings.Join(want, ",")+`]`) {
						t.Errorf("%s, GET ?%s = %d %s, want the members %s", when, query, got.status, got.body, want)
					}
				}
			}
			check("as captured")
			for n := len(held); n < 4; n++ {
				if err := r.sim.AppendLog("log", "note"); err != nil {
					t.Fatal(err)
				}
				if held = append(held, string(rune('1'+n))); len(held) > 3 {
					held = held[1:]
				}
				check("after " + held[len(held)-1])
			}
		})
	}
}

// A page of a log of whole entries holds whole entries, the only entry of one is it, and one whose body was not captured stays a
// link.
func TestPagedLogMembers(t *testing.T) {
	r := membersRig(t, "whole", qPaged(qServed(2), "LogEntryCollection", 1), ref(heldLogged+"/1"), ref(heldLogged+"/2"))
	for query, want := range map[string]string{"": entryBody("1") + `],"Members@odata.count":2,"Members@odata.nextLink":"` +
		heldLogged + `?$skip=1"`, "$skip=1": entryBody("2") + `],"Members@odata.count":2}`} {
		if got := r.asViewer(heldLogged, query); got.status != 200 || !strings.Contains(got.body, `"Members":[`+want) {
			t.Errorf("the page ?%s = %d %s, want it to hold %s", query, got.status, got.body, want)
		}
	}
	one := membersRig(t, "whole", qServed(2), ref(heldLogged+"/2"))
	answered(t, one.asViewer(heldLogged, "only"), entryBody("2"))
	listed := strings.Replace(entryBody("1"), "as captured", "as listed", 1)
	lost := []string{listed, ref(heldLogged + "/lost"), ref(heldLogged + "/empty")}
	got := membersRig(t, "whole", qServed(2), lost...).asViewer(heldLogged, "")
	if want := `"Members":[` + strings.Join(lost, ",") + `]`; !strings.Contains(got.body, want) {
		t.Errorf("a log that captured no body of two entries = %s, want it to hold %s", got.body, want)
	}
	alone := []string{strings.ReplaceAll(entryBody("1"), "/1", "/lost"), `{"Id":"2"}`}
	got = membersRig(t, "links", qServed(2), append(alone, entryBody("1"))...).asViewer(heldLogged, "")
	if want := `"Members":[` + strings.Join(append(alone, ref(heldLogged+"/1")), ",") + `]`; !strings.Contains(got.body, want) {
		t.Errorf("a log of links that captured two entries in its collection alone = %s, want it to hold %s", got.body, want)
	}
}

// A log of whole entries is held to what an expand is: past it the log is refused as an expand is, unless its family pages it.
func TestLogMembersBounded(t *testing.T) {
	links := []string{ref(heldLogged + "/1"), ref(heldLogged + "/2")}
	size := len(membersRig(t, "whole", qServed(2), links...).asViewer(heldLogged, "").body)
	for _, c := range []struct {
		name        string
		bytes, page int
		refused     int
	}{
		{"whole entries, of the most bytes", size, 0, 0},
		{"whole entries, of a byte more", size - 1, 0, 1},
		{"whole entries in pages, of a byte more", size - 1, 1, 0},
		{"whole entries in pages, each past it", 100, 1, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			q, refused := qServed(2), 0
			if c.page > 0 {
				q = qPaged(q, "LogEntryCollection", c.page)
			}
			r := membersRigIn(t, "whole", controller.Reads{Queries: q,
				Bounds: redfish.ExpandLimits{Bodies: 64, Bytes: c.bytes}, Bounded: func() { refused++ }}, links...)
			whole := getQuery(r.sim, heldLogged, "", basicFor(viewer))
			got := flat(whole)
			if c.refused > 0 {
				refusedWith(t, got, q.Expand[""].V.Refusal)
			} else if got.status != 200 || !strings.Contains(got.body, entryBody("1")) {
				t.Errorf("= %d %s, want its first entry", got.status, got.body)
			}
			if refused != c.refused {
				t.Errorf("%d answers are counted as past the bound, want %d", refused, c.refused)
			}
			// A parameter that no rule is of changes nothing, and what answers it gives its turn back.
			if a := getQuery(r.sim, heldLogged, "x=1", basicFor(viewer)); a.Status != whole.Status || a.Done == nil {
				t.Errorf("with a parameter of no rule = %d, turn given back %v; want %d", a.Status, a.Done != nil, whole.Status)
			}
			if one := r.asViewer(heldLogged+"/1", ""); one.status != 200 {
				t.Errorf("an entry by itself = %d %s", one.status, one.body)
			}
		})
	}
}
