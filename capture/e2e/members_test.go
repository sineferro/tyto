// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/testing/stubbmc"
)

// runCommand runs the command against b with extra flags, and returns the capture it made.
func runCommand(t *testing.T, b *bmc, extra ...string) (*capdir.Dir, string) {
	t.Helper()
	withCredentials(t)
	out := filepath.Join(t.TempDir(), "out")
	args := append(cliArgs(t, "https://"+b.Addr(), "plat", "--out", out, "--no-probes"), extra...)
	if got := command(t, args...); got.code != 0 {
		t.Fatalf("command exited %d, want 0 (stderr %q)", got.code, got.stderr)
	}
	d, err := capdir.Open(out)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d, out
}

// maxMembers is the maxMembers limit capture.json at out records, or -1.
func maxMembers(t *testing.T, out string) float64 {
	t.Helper()
	var raw struct{ Limits map[string]float64 }
	data, err := os.ReadFile(filepath.Join(out, "capture.json"))
	if err != nil || json.Unmarshal(data, &raw) != nil {
		t.Fatalf("capture.json: %v", err)
	}
	if v, ok := raw.Limits["maxMembers"]; ok {
		return v
	}
	return -1
}

// requested lists the targets of the GETs the stub saw under prefix, in order.
func requested(b *bmc, prefix string) []string {
	var got []string
	for _, e := range b.Log() {
		if e.Method == "GET" && strings.HasPrefix(e.Target, prefix) {
			got = append(got, e.Target)
		}
	}
	return got
}

func TestUploadURIsAndMembers(t *testing.T) {
	t.Run("T-CAP-257", func(t *testing.T) {
		const (
			us    = "/redfish/v1/UpdateService"
			fw    = us + "/FirmwareInventory"
			us2   = "/redfish/v1/UpdateService2"
			fw2   = us2 + "/FirmwareInventory"
			only  = "/redfish/v1/PushOnly"
			multi = "/redfish/v1/MultipartOnly"
		)
		b := serveTree(t,
			at("/redfish/v1/", rootLinking(us, us2, "/redfish/v1/OnlyUpload")),
			at(us, `{"@odata.id":"`+us+`","HttpPushUri":"`+fw+`","FirmwareInventory":`+odata(fw)+`}`),
			at(us2, `{"@odata.id":"`+us2+`","FirmwareInventory":`+odata(fw2)+`,"HttpPushUri":"`+fw2+`"}`),
			at("/redfish/v1/OnlyUpload", `{"@odata.id":"/redfish/v1/OnlyUpload","HttpPushUri":"`+only+
				`","MultipartHttpPushUri":"`+multi+`"}`),
			at(fw, listing(fw, fw+"/1")), at(fw2, listing(fw2, fw2+"/1")), at(fw+"/1", odata(fw+"/1")),
			at(fw2+"/1", odata(fw2+"/1")), at(only, odata(only)), at(multi, odata(multi)))
		d, _ := runCommand(t, b)
		for _, prefix := range []string{fw, fw2} {
			if got := requested(b, prefix); !slices.Equal(got, []string{prefix, prefix + "/1"}) {
				t.Errorf("GETs under %s: %q; want the collection once and its member", prefix, got)
			}
		}
		for _, e := range b.Log() {
			if e.Method != "GET" && !strings.HasPrefix(e.Target, "/redfish/v1/SessionService") &&
				e.Target != coll && e.Target != session1 {
				t.Errorf("the stub saw %s %s; want GET alone outside the session", e.Method, e.Target)
			}
		}
		if got := requested(b, only); len(got) != 0 {
			t.Errorf("the upload-only URI was requested: %q", got)
		}
		if got := requested(b, multi); len(got) != 0 {
			t.Errorf("the upload-only multipart URI was requested: %q", got)
		}
		hasLinks(t, d,
			linkFrom(us, "/HttpPushUri", fw, "skipped", "upload"),
			linkFrom(us, "/FirmwareInventory/@odata.id", fw, "fetched", ""),
			linkFrom(us2, "/FirmwareInventory/@odata.id", fw2, "fetched", ""),
			linkFrom(us2, "/HttpPushUri", fw2, "skipped", "upload"),
			linkFrom("/redfish/v1/OnlyUpload", "/HttpPushUri", only, "skipped", "upload"),
			linkFrom("/redfish/v1/OnlyUpload", "/MultipartHttpPushUri", multi, "skipped", "upload"))

		const (
			up = "/redfish/v1/Up"
			by = "/redfish/v1/By"
			k  = "/redfish/v1/Target"
		)
		// uploadTree has Up name k as an upload property and By link it otherwise, Up read first or By.
		uploadTree := func(t *testing.T, uploadFirst bool, byBody string) *bmc {
			order := []string{up, by}
			if !uploadFirst {
				order = []string{by, up}
			}
			return serveTree(t, at("/redfish/v1/", rootLinking(order...)), at(up, `{"HttpPushUri":"`+k+`"}`),
				at(by, byBody), at(by+"/1", "{}"), at(k, odata(k)), at(k+"/", odata(k)))
		}
		t.Run("an upload URI named by another kind of link stays unrequested, whichever is read first", func(t *testing.T) {
			for name, other := range map[string]struct{ body, pointer, raw string }{
				"an ActionInfo": {`{"@Redfish.ActionInfo":"` + k + `"}`, "/@Redfish.ActionInfo", k},
				"a nextLink": {`{"Members":[` + odata(by+"/1") + `],"Members@odata.nextLink":"` + k + `"}`,
					"/Members@odata.nextLink", k},
				"an @odata.id with a fragment":  {`{"X":` + odata(k+"#/y") + `}`, "/X/@odata.id", k + "#/y"},
				"an @odata.id with a slash":     {`{"X":` + odata(k+"/") + `}`, "/X/@odata.id", k + "/"},
				"a member with a slash":         {`{"Members":[` + odata(k+"/") + `]}`, "/Members/0/@odata.id", k + "/"},
				"a member with a fragment":      {`{"Members":[` + odata(k+"#/y") + `]}`, "/Members/0/@odata.id", k + "#/y"},
				"an upload property of its own": {`{"MultipartHttpPushUri":"` + k + `"}`, "/MultipartHttpPushUri", k},
			} {
				for _, uploadFirst := range []bool{true, false} {
					t.Run(fmt.Sprintf("%s, the upload read first: %v", name, uploadFirst), func(t *testing.T) {
						b := uploadTree(t, uploadFirst, other.body)
						d, _ := runCommand(t, b)
						if got := requested(b, k); len(got) != 0 {
							t.Errorf("the upload URI was requested: %q", got)
						}
						want := linkFrom(by, other.pointer, other.raw, "skipped", "upload")
						if strings.Contains(other.raw, "#") && !uploadFirst {
							// Read before the upload property, as any fragment link to a key tainted later.
							want = linkFrom(by, other.pointer, other.raw, "fragment", "")
						}
						hasLinks(t, d, want, linkFrom(up, "/HttpPushUri", k, "skipped", "upload"))
					})
				}
			}
		})
		t.Run("an @odata.id or a member naming an upload URI exactly lifts it, whichever is read first", func(t *testing.T) {
			for name, other := range map[string]struct{ body, pointer string }{
				"an @odata.id": {`{"X":` + odata(k) + `}`, "/X/@odata.id"},
				"a member":     {`{"Members":[` + odata(k) + `]}`, "/Members/0/@odata.id"},
			} {
				for _, uploadFirst := range []bool{true, false} {
					t.Run(fmt.Sprintf("%s, the upload read first: %v", name, uploadFirst), func(t *testing.T) {
						b := uploadTree(t, uploadFirst, other.body)
						d, _ := runCommand(t, b)
						if got := requested(b, k); !slices.Equal(got, []string{k}) {
							t.Errorf("GETs of the upload URI %q; want one", got)
						}
						hasLinks(t, d, linkFrom(by, other.pointer, k, "fetched", ""),
							linkFrom(up, "/HttpPushUri", k, "skipped", "upload"))
					})
				}
			}
		})
		t.Run("a key held when the crawl reached it is fetched once an @odata.id lifts it", func(t *testing.T) {
			const a, z, w = "/redfish/v1/A", "/redfish/v1/Z", "/redfish/v1/W"
			b := serveTree(t, at("/redfish/v1/", rootLinking(a, up, z)), at(a, `{"@Redfish.ActionInfo":"`+k+`"}`),
				at(up, `{"HttpPushUri":"`+k+`"}`), at(z, `{"W":`+odata(w)+`,"@Redfish.ActionInfo":"`+k+`","F":`+
					odata(k+"#/f")+`,"S":`+odata(k+"/")+`}`), at(w, `{"X":`+odata(k)+`}`), at(k, odata(k)))
			r, _ := newRun(t, b)
			clean(t, complete(t, r))
			onlyRequests(t, b, sessionRun(a, up, z, w, k)...)
			// Z's links, read while it was held, are as they would have been had it never been.
			hasLinks(t, readOut(t, r.Out), linkFrom(a, "/@Redfish.ActionInfo", k, "fetched", ""),
				linkFrom(z, "/@Redfish.ActionInfo", k, "fetched", ""), linkFrom(z, "/F/@odata.id", k+"#/f", "fragment", ""),
				linkFrom(z, "/S/@odata.id", k+"/", "alias", ""), linkFrom(w, "/X/@odata.id", k, "fetched", ""),
				linkFrom(up, "/HttpPushUri", k, "skipped", "upload"))
		})
		t.Run("a member past the cap lifts no upload URI, whichever is read first", func(t *testing.T) {
			const coll, info = "/redfish/v1/C", "/redfish/v1/Info"
			for name, order := range map[string][]string{"the upload first": {up, coll, info},
				"the member first": {coll, up, info}} {
				t.Run(name, func(t *testing.T) {
					b := serveTree(t, at("/redfish/v1/", rootLinking(order...)), at(up, `{"HttpPushUri":"`+k+`"}`),
						at(coll, listing(coll, coll+"/1", k)), at(coll+"/1", "{}"),
						at(info, `{"@Redfish.ActionInfo":"`+k+`"}`), at(k, odata(k)))
					r, _ := newRun(t, b)
					r.Limits.MaxMembers = 1
					clean(t, complete(t, r))
					if got := requested(b, k); len(got) != 0 {
						t.Errorf("the upload URI was requested: %q", got)
					}
					hasLinks(t, readOut(t, r.Out), linkFrom(info, "/@Redfish.ActionInfo", k, "skipped", "upload"))
				})
			}
		})
		t.Run("another rule naming an upload URI keeps it, before a lift or after", func(t *testing.T) {
			const img, w = "/redfish/v1/I", "/redfish/v1/W"
			for name, order := range map[string][]string{"image, then the lift": {up, img, w},
				"the lift, then image": {up, w, img}} {
				t.Run(name, func(t *testing.T) {
					b := serveTree(t, at("/redfish/v1/", rootLinking(order...)), at(up, `{"HttpPushUri":"`+k+`"}`),
						at(img, `{"Image":"`+k+`"}`), at(w, `{"X":`+odata(k)+`}`), at(k, odata(k)))
					r, _ := newRun(t, b)
					clean(t, complete(t, r))
					onlyRequests(t, b, sessionRun(order...)...)
					rule := capdir.RuleUpload
					if order[1] == w {
						rule = capdir.RuleImage
					}
					hasLinks(t, readOut(t, r.Out), linkFrom(w, "/X/@odata.id", k, "skipped", rule))
				})
			}
		})
		t.Run("a key no @odata.id lifts is skipped by every link to it, whichever is read first", func(t *testing.T) {
			const a, z = "/redfish/v1/A", "/redfish/v1/Z"
			b := serveTree(t, at("/redfish/v1/", rootLinking(a, up, z)), at(a, `{"@Redfish.ActionInfo":"`+k+`"}`),
				at(up, `{"HttpPushUri":"`+k+`"}`), at(z, `{"@Redfish.ActionInfo":"`+k+`"}`), at(k, odata(k)))
			r, _ := newRun(t, b)
			clean(t, complete(t, r))
			onlyRequests(t, b, sessionRun(a, up, z)...)
			hasLinks(t, readOut(t, r.Out), linkFrom(a, "/@Redfish.ActionInfo", k, "skipped", "upload"),
				linkFrom(z, "/@Redfish.ActionInfo", k, "skipped", "upload"))
		})
	})

	t.Run("T-CAP-258", func(t *testing.T) {
		const (
			big   = "/redfish/v1/Big"
			small = "/redfish/v1/Small"
			sel   = "/redfish/v1/Systems/1/LogServices/SEL/Entries"
		)
		members := func(id string, n int) string {
			ids := make([]string, n)
			for i := range ids {
				ids[i] = id + "/" + strconv.Itoa(i+1)
			}
			body := listing(id, ids...)
			return strings.Replace(body, `"Members":`, `"Members@odata.count":`+strconv.Itoa(n)+`,"Members":`, 1)
		}
		rules := []stubbmc.Rule{at("/redfish/v1/", rootLinking(big, small, sel)), at(big, members(big, 25)),
			at(small, members(small, 12)), at(sel, members(sel, 30))}
		for _, id := range []string{big, small, sel} {
			for i := 1; i <= 30; i++ {
				rules = append(rules, at(id+"/"+strconv.Itoa(i), odata(id+"/"+strconv.Itoa(i))))
			}
		}
		first := func(id string, n int) []string {
			want := make([]string, n)
			for i := range want {
				want[i] = fmt.Sprintf("%s/%d", id, i+1)
			}
			return want
		}
		capOf := func(d *capdir.Dir, collection string) (capdir.Cap, bool) {
			i := slices.IndexFunc(d.Capture.Caps, func(c capdir.Cap) bool { return c.Collection == collection })
			if i < 0 {
				return capdir.Cap{}, false
			}
			return d.Capture.Caps[i], true
		}
		t.Run("capped at 18, the first 18 members of a collection of 25, and all of 12", func(t *testing.T) {
			b := serveTree(t, rules...)
			d, out := runCommand(t, b, "--max-members", "18")
			if got := requested(b, big+"/"); !slices.Equal(got, first(big, 18)) {
				t.Errorf("members of Big fetched: %d, %q; want the first 18 in order", len(got), got)
			}
			if got := requested(b, small+"/"); !slices.Equal(got, first(small, 12)) {
				t.Errorf("members of Small fetched: %d; want all 12 in order", len(got))
			}
			hasLinks(t, d, linkFrom(big, "/Members/18/@odata.id", big+"/19", "capped", ""),
				linkFrom(big, "/Members/17/@odata.id", big+"/18", "fetched", ""),
				linkFrom(small, "/Members/11/@odata.id", small+"/12", "fetched", ""))
			if c, ok := capOf(d, big); !ok || c.Entries != 18 || c.Pages != 0 || c.Count == nil || *c.Count != 25 {
				t.Errorf("Big's cap %+v (%v); want 18 members kept of a count of 25, no pages", c, ok)
			}
			if c, ok := capOf(d, small); ok {
				t.Errorf("Small, under the cap, has a cap %+v", c)
			}
			if got := maxMembers(t, out); got != 18 {
				t.Errorf("capture.json records maxMembers %v, want 18", got)
			}
		})
		t.Run("log collections keep their own caps", func(t *testing.T) {
			b := serveTree(t, rules...)
			d, _ := runCommand(t, b)
			if got := requested(b, sel+"/"); !slices.Equal(got, first(sel, 20)) {
				t.Errorf("entries of the log fetched: %d; want the first 20", len(got))
			}
			if c, ok := capOf(d, sel); !ok || c.Entries != 20 || c.Pages != 1 {
				t.Errorf("the log's cap %+v (%v); want its entry cap, 20, not the member cap", c, ok)
			}
			b = serveTree(t, rules...)
			_, _ = runCommand(t, b, "--max-members", "5")
			if got := requested(b, sel+"/"); !slices.Equal(got, first(sel, 20)) {
				t.Errorf("with --max-members 5 the log's entries fetched: %d; want 20 still", len(got))
			}
		})
		t.Run("--max-members sets the cap, and is recorded", func(t *testing.T) {
			for _, n := range []int{0, 3, 25} {
				b := serveTree(t, rules...)
				d, out := runCommand(t, b, "--max-members", strconv.Itoa(n))
				if got := requested(b, big+"/"); !slices.Equal(got, first(big, n)) {
					t.Errorf("--max-members %d: %d members of Big fetched, want %d", n, len(got), n)
				}
				_, capped := capOf(d, big)
				if capped != (n < 25) {
					t.Errorf("--max-members %d: Big capped is %v, want %v", n, capped, n < 25)
				}
				if got := maxMembers(t, out); got != float64(n) {
					t.Errorf("--max-members %d: capture.json records maxMembers %v", n, got)
				}
			}
		})
		t.Run("the cap is 2000 unless set, and a config file sets it", func(t *testing.T) {
			b := serveTree(t, rules...)
			d, out := runCommand(t, b)
			if got := requested(b, big+"/"); !slices.Equal(got, first(big, 25)) {
				t.Errorf("with no cap set, %d members of Big fetched, want all 25", len(got))
			}
			if c, ok := capOf(d, big); ok {
				t.Errorf("with no cap set, Big has a cap %+v", c)
			}
			if got := maxMembers(t, out); got != 2000 {
				t.Errorf("with no cap set, capture.json records maxMembers %v, want 2000", got)
			}
			b = serveTree(t, rules...)
			_, out = runCommand(t, b, "--config", writeConfig(t, "max-members: 7\n"))
			if got := requested(b, big+"/"); !slices.Equal(got, first(big, 7)) {
				t.Errorf("max-members 7 in the config: %d members of Big fetched, want 7", len(got))
			}
			if got := maxMembers(t, out); got != 7 {
				t.Errorf("max-members 7 in the config: capture.json records maxMembers %v", got)
			}
		})
		cappedAcrossPages(t)
	})
}

// cappedAcrossPages holds the member cap to each collection whatever its pages, its members, its seeds.
func cappedAcrossPages(t *testing.T) {
	const (
		pc  = "/redfish/v1/Paged"
		sel = "/redfish/v1/Systems/1/LogServices/SEL/Entries"
	)
	m := func(id string, i int) string { return id + "/" + strconv.Itoa(i) }
	refs := func(id string, from, to int) string {
		var out []string
		for i := from; i <= to; i++ {
			out = append(out, odata(m(id, i)))
		}
		return strings.Join(out, ",")
	}
	names := func(id string, from, to int) []string {
		var out []string
		for i := from; i <= to; i++ {
			out = append(out, m(id, i))
		}
		return out
	}
	serveMembers := func(id string, n int) []stubbmc.Rule {
		var rules []stubbmc.Rule
		for i := 1; i <= n; i++ {
			rules = append(rules, at(m(id, i), "{}"))
		}
		return rules
	}
	// run crawls the tree the rules make with the member cap at most, to its end.
	run := func(t *testing.T, most int, family []string, rules ...stubbmc.Rule) (*bmc, *capdir.Dir) {
		t.Helper()
		b := serveTree(t, rules...)
		r, _ := newRun(t, b)
		r.Limits.MaxMembers, r.Family = most, family
		clean(t, complete(t, r))
		return b, readOut(t, r.Out)
	}

	t.Run("the cap holds across a collection's pages: one cap, under its first page, its count", func(t *testing.T) {
		tree := slices.Concat([]stubbmc.Rule{at("/redfish/v1/", rootLinking(pc)),
			atQuery(pc, "$skip=3", `{"Members@odata.count":9,"Members":[`+refs(pc, 4, 6)+`]}`),
			at(pc, `{"@odata.id":"`+pc+`","Members@odata.count":6,"Members":[`+refs(pc, 1, 3)+
				`],"Members@odata.nextLink":"`+pc+`?$skip=3"}`)}, serveMembers(pc, 6))
		b, d := run(t, 4, nil, tree...)
		if got := requested(b, pc+"/"); !slices.Equal(got, names(pc, 1, 4)) {
			t.Errorf("capped at 4, the members fetched over two pages are %q; want the first 4", got)
		}
		capsAre(t, d, capdir.Cap{Collection: pc, Pages: 0, Entries: 4, Count: new(6)})
		hasLinks(t, d, linkFrom(pc+"?$skip=3", "/Members/0/@odata.id", m(pc, 4), "fetched", ""),
			linkFrom(pc+"?$skip=3", "/Members/1/@odata.id", m(pc, 5), "capped", ""))
		b, d = run(t, 6, nil, tree...)
		if got := requested(b, pc+"/"); !slices.Equal(got, names(pc, 1, 6)) {
			t.Errorf("capped at 6, the members fetched over two pages are %q; want all 6", got)
		}
		capsAre(t, d)
	})
	t.Run("caps are listed in the order their collections were reached, logs among them", func(t *testing.T) {
		tree := slices.Concat([]stubbmc.Rule{at("/redfish/v1/", rootLinking(pc, sel)),
			atQuery(pc, "$skip=2", `{"Members":[`+refs(pc, 3, 5)+`]}`),
			at(pc, `{"@odata.id":"`+pc+`","Members":[`+refs(pc, 1, 2)+`],"Members@odata.nextLink":"`+pc+`?$skip=2"}`),
			at(sel, listing(sel, m(sel, 1)))},
			serveMembers(pc, 5), serveMembers(sel, 1))
		_, d := run(t, 3, nil, tree...)
		capsAre(t, d, capdir.Cap{Collection: pc, Entries: 3}, capdir.Cap{Collection: sel, Pages: 1, Entries: 1})
	})
	t.Run("the cap records the members sent, not those queued", func(t *testing.T) {
		b := serveTree(t, slices.Concat([]stubbmc.Rule{at("/redfish/v1/", rootLinking(pc)),
			at(pc, listing(pc, names(pc, 1, 6)...))}, serveMembers(pc, 6))...)
		r, _ := newRun(t, b)
		r.Limits.MaxMembers, r.Limits.MaxRequests = 4, 12
		res := complete(t, r)
		if res.sum.Stop != "max-requests" {
			t.Fatalf("run = %v; want it stopped by its request cap", res)
		}
		if got := requested(b, pc+"/"); !slices.Equal(got, names(pc, 1, 2)) {
			t.Fatalf("members fetched %q; want the first 2 before the request cap", got)
		}
		capsAre(t, readOut(t, r.Out), capdir.Cap{Collection: pc, Entries: 2})
	})
	t.Run("the count is the first page's Members@odata.count, when it is one of zero or more", func(t *testing.T) {
		for name, c := range map[string]struct {
			count string
			want  *int
		}{
			"a count other than the length":  {`"Members@odata.count":9,`, new(9)},
			"a count of zero":                {`"Members@odata.count":0,`, new(0)},
			"no count":                       {"", nil},
			"a negative count":               {`"Members@odata.count":-1,`, nil},
			"a count that is not an integer": {`"Members@odata.count":"6",`, nil},
		} {
			t.Run(name, func(t *testing.T) {
				_, d := run(t, 4, nil, slices.Concat([]stubbmc.Rule{at("/redfish/v1/", rootLinking(pc)),
					at(pc, `{"@odata.id":"`+pc+`",`+c.count+`"Members":[`+refs(pc, 1, 6)+`]}`)}, serveMembers(pc, 6))...)
				capsAre(t, d, capdir.Cap{Collection: pc, Entries: 4, Count: c.want})
			})
		}
	})
	t.Run("links that are not members are followed past the cap", func(t *testing.T) {
		const x, y = "/redfish/v1/X", "/redfish/v1/Y"
		b, d := run(t, 1, nil, slices.Concat([]stubbmc.Rule{at("/redfish/v1/", rootLinking(pc)),
			at(pc, `{"@odata.id":"`+pc+`","Members":[`+odata(m(pc, 1))+`,{"@odata.id":"`+m(pc, 2)+`","Extra":`+odata(y)+
				`},`+odata(m(pc, 3))+`],"Links":{"Z":`+odata(x)+`}}`), at(x, "{}"), at(y, "{}")}, serveMembers(pc, 3))...)
		onlyRequests(t, b, sessionRun(pc, m(pc, 1), y, x)...)
		hasLinks(t, d, linkFrom(pc, "/Members/1/@odata.id", m(pc, 2), "capped", ""),
			linkFrom(pc, "/Members/1/Extra/@odata.id", y, "fetched", ""), linkFrom(pc, "/Links/Z/@odata.id", x, "fetched", ""))
	})
	t.Run("a member queued from elsewhere takes no place under the cap", func(t *testing.T) {
		tree := func(root string) []stubbmc.Rule {
			return slices.Concat([]stubbmc.Rule{at("/redfish/v1/", root), at(pc, listing(pc, names(pc, 1, 3)...))},
				serveMembers(pc, 3))
		}
		b, d := run(t, 2, nil, tree(rootLinking(m(pc, 1), pc))...)
		if got := requested(b, pc+"/"); !slices.Equal(got, names(pc, 1, 3)) {
			t.Errorf("with the first member linked from the root, %q fetched; want all 3", got)
		}
		capsAre(t, d)
		b, d = run(t, 2, nil, tree(rootLinking(pc))...)
		if got := requested(b, pc+"/"); !slices.Equal(got, names(pc, 1, 2)) {
			t.Errorf("with no other link, %q fetched; want the first 2", got)
		}
		capsAre(t, d, capdir.Cap{Collection: pc, Entries: 2})
	})
	t.Run("the seed collections are never capped, over all their pages; a family's seed is", func(t *testing.T) {
		const reg, schemas, extra = "/redfish/v1/Registries", "/redfish/v1/JsonSchemas", "/redfish/v1/Extra"
		b, d := run(t, 2, []string{extra}, slices.Concat([]stubbmc.Rule{at("/redfish/v1/", rootLinking()),
			atQuery(reg, "$skip=3", `{"Members":[`+refs(reg, 4, 5)+`]}`),
			at(reg, `{"@odata.id":"`+reg+`","Members":[`+refs(reg, 1, 3)+`],"Members@odata.nextLink":"`+reg+`?$skip=3"}`),
			at(schemas, listing(schemas, names(schemas, 1, 3)...)),
			at(extra, listing(extra, names(extra, 1, 3)...))},
			serveMembers(reg, 5), serveMembers(schemas, 3), serveMembers(extra, 3))...)
		if got := requested(b, reg+"/"); !slices.Equal(got, names(reg, 1, 5)) {
			t.Errorf("registries fetched %q; want all 5 over both pages", got)
		}
		if got := requested(b, schemas+"/"); !slices.Equal(got, names(schemas, 1, 3)) {
			t.Errorf("schemas fetched %q; want all 3", got)
		}
		if got := requested(b, extra+"/"); !slices.Equal(got, names(extra, 1, 2)) {
			t.Errorf("the family seed's members fetched %q; want the first 2", got)
		}
		capsAre(t, d, capdir.Cap{Collection: extra, Entries: 2})
	})
	t.Run("the other seeds are capped as any collection: the root and odata", func(t *testing.T) {
		const r, od = "/redfish/v1/R", "/redfish/v1/odata"
		b, d := run(t, 2, nil, slices.Concat([]stubbmc.Rule{
			at("/redfish/v1/", `{"@odata.id":"/redfish/v1/","Members":[`+refs(r, 1, 3)+`]}`),
			at(od, `{"@odata.id":"`+od+`","Members":[`+refs(od, 1, 3)+`]}`)}, serveMembers(r, 3), serveMembers(od, 3))...)
		if got := requested(b, r+"/"); !slices.Equal(got, names(r, 1, 2)) {
			t.Errorf("the root's members fetched %q; want the first 2", got)
		}
		if got := requested(b, od+"/"); !slices.Equal(got, names(od, 1, 2)) {
			t.Errorf("odata's members fetched %q; want the first 2", got)
		}
		capsAre(t, d, capdir.Cap{Collection: "/redfish/v1", Entries: 2}, capdir.Cap{Collection: od, Entries: 2})
	})
	t.Run("a page queued by another link joins its collection's cap unless sent before its nextLink is read",
		func(t *testing.T) {
			const a, p2 = "/redfish/v1/A", "/redfish/v1/PagedTwo"
			tree := func(root string) []stubbmc.Rule {
				return slices.Concat([]stubbmc.Rule{at("/redfish/v1/", root), at(a, `{"P":`+odata(p2)+`}`),
					at(pc, `{"@odata.id":"`+pc+`","Members":[`+refs(pc, 1, 2)+`],"Members@odata.nextLink":"`+p2+`"}`),
					at(p2, `{"@odata.id":"`+p2+`","Members":[`+refs(pc, 3, 4)+`]}`)}, serveMembers(pc, 4))
			}
			// A queues the second page before the first page's nextLink names it; it is sent after.
			b, d := run(t, 3, nil, tree(rootLinking(a, pc))...)
			if got := requested(b, pc+"/"); !slices.Equal(got, names(pc, 1, 3)) {
				t.Errorf("queued, unsent: members fetched %q; want the first 3 over both pages", got)
			}
			capsAre(t, d, capdir.Cap{Collection: pc, Entries: 3})
			// The second page is sent before the first: it is a collection of its own.
			b, d = run(t, 3, nil, tree(rootLinking(p2, pc))...)
			if got := requested(b, pc+"/"); !slices.Equal(got, []string{m(pc, 3), m(pc, 4), m(pc, 1), m(pc, 2)}) {
				t.Errorf("sent first: members fetched %q; want all 4, each page under its own cap", got)
			}
			capsAre(t, d)
		})
}
