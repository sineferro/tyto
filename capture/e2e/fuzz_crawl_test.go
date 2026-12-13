// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/testing/stubbmc"
)

// fuzzTree is the small tree data describes: up to six resources under /redfish/v1/, each linking the
// others, or a seed, in one of fourteen ways, and each perhaps a page with no members. The root links the
// resources its bytes name.
func fuzzTree(data []byte) (root string, bodies map[string]string) {
	next := func() int {
		if len(data) == 0 {
			return 0
		}
		b := data[0]
		data = data[1:]
		return int(b)
	}
	n := 1 + next()%6
	node := func(j int) string { return fmt.Sprintf("/redfish/v1/N%d", j%n) }
	ways := []func(j int) string{
		func(j int) string { return `"@odata.id":` + quoted(node(j)) },
		func(j int) string { return `"@odata.id":` + quoted(node(j)+"/") },
		func(j int) string { return `"@odata.id":` + quoted(node(j)+"#/x") },
		func(j int) string { return `"HttpPushUri":` + quoted(node(j)) },
		func(j int) string { return `"Image":` + quoted(node(j)) },
		func(j int) string { return `"ConsoleURI":` + quoted(node(j)) },
		func(j int) string { return `"@odata.id":` + quoted("/notredfish"+node(j)) },
		func(j int) string { return `"@odata.id":` + quoted(node(j)+"/Actions/Do") },
		func(j int) string { return `"@odata.id":` + quoted(coll+fmt.Sprintf("/%d", j%n)) },
		func(j int) string { return `"@odata.id":` + quoted("https://other.example"+node(j)) },
		func(int) string { return `"@odata.id":"/redfish/v1/odata"` },
		func(int) string { return `"Image":"/redfish/v1/odata"` },
		func(j int) string { return `"@Redfish.ActionInfo":` + quoted(node(j)) },
		func(int) string { return `"HttpPushUri":"/redfish/v1/odata"` },
	}
	links := func() string {
		var members []string
		for k := range next() % 5 {
			members = append(members, fmt.Sprintf(`"L%d":{%s}`, k, ways[next()%len(ways)](next())))
		}
		return strings.Join(members, ",")
	}
	root = `{"@odata.id":"/redfish/v1/"`
	if l := links(); l != "" {
		root += "," + l
	}
	root += "}"
	bodies = map[string]string{}
	for j := range n {
		body := `{"@odata.id":` + quoted(node(j))
		if next()%2 == 1 {
			body += `,"Members":[],"Members@odata.nextLink":` + quoted(node(j+1)+"?$skip=1")
		}
		if l := links(); l != "" {
			body += "," + l
		}
		bodies[node(j)] = body + "}"
	}
	return root, bodies
}

func FuzzCrawl(f *testing.F) {
	for _, data := range [][]byte{
		{3, 3, 0, 0, 0, 1, 2, 0, 1, 1, 1, 3, 2},
		{4, 4, 0, 1, 3, 1, 0, 2, 2, 0, 3, 2, 3, 1, 4, 2, 0, 3},
		{2, 4, 9, 0, 8, 1, 6, 0, 7, 1, 2, 5, 1, 0, 1},
		{5, 3, 2, 3, 1, 4, 4, 1, 3, 2, 2, 0, 3, 4, 3, 4, 0, 4},
		{1, 1, 0, 0},
		{2, 2, 0, 10, 1, 11, 1, 1, 1, 0, 0},
		// The root names N1 as an upload URI; N0, read after, lifts it with an @odata.id.
		{1, 2, 3, 1, 0, 0, 0, 1, 0, 1, 0, 0},
	} {
		f.Add(data, uint8(255), uint16(65535))
		f.Add(data, uint8(len(data)/3), uint16(65535))
		f.Add(data, uint8(255), uint16(len(data)*20))
	}
	f.Fuzz(func(t *testing.T, data []byte, bound uint8, byteBound uint16) {
		root, bodies := fuzzTree(data)
		rules := []stubbmc.Rule{at("/redfish/v1/", root)}
		for path, body := range bodies {
			rules = append(rules, at(path, body))
		}
		b := serveTree(t, rules...)
		r, _ := newRun(t, b)
		r.Limits.MaxLinks, r.Limits.MaxLinkBytes = int(bound), int64(byteBound)
		res := complete(t, r)
		d := readOut(t, r.Out)
		// No link fuzzTree makes holds more bytes than this, pointer, raw form and key together.
		const longest = 200
		held := 0
		for _, l := range d.Links {
			held += len(l.Pointer) + len(l.Raw) + len(l.Key)
		}
		switch {
		case res.err != nil || res.sum.Stop != "complete" && res.sum.Stop != "max-links":
			t.Fatalf("run = %v; want complete or max-links", res)
		case len(d.Links) > int(bound) || held > int(byteBound):
			t.Fatalf("run = %v with %d links of %d bytes; want no more than %d and %d", res, len(d.Links), held, bound,
				byteBound)
		case res.sum.Stop == "max-links" && (res.sum.Exit != 10 || len(d.Links) < int(bound) && held+longest <= int(byteBound)):
			t.Fatalf("run = %v with %d links of %d bytes; want exit 10, and a bound that one more link passes", res,
				len(d.Links), held)
		case res.sum.Stop == "complete" && res.sum.Exit != 0:
			t.Fatalf("run = %v; want exit 0", res)
		case res.sum.Stop == "complete" && !slices.ContainsFunc(d.Requests, func(l capdir.Request) bool {
			return l.Phase == "crawl" && l.URL == "/redfish/v1/odata"
		}):
			t.Fatal("a complete run did not request the seed /redfish/v1/odata")
		}
		sentAt := map[string]int{}
		for _, l := range d.Requests {
			if l.Phase != "crawl" {
				continue
			}
			key := redfish.ParseRef(l.URL).Key
			if _, again := sentAt[key]; again || key == "/redfish/v1" {
				t.Fatalf("%s requested again in the crawl", l.URL)
			}
			sentAt[key] = l.Seq
			if !slices.Contains(seedPaths, l.URL) && !slices.ContainsFunc(d.Links, func(k capdir.Link) bool {
				return k.Key == key && (k.Action == "fetched" || k.Action == "fragment")
			}) {
				t.Fatalf("%s was requested, neither a seed nor the target of a fetched link", l.URL)
			}
		}
		readAt := map[string]int{"/redfish/v1/": 1}
		for _, l := range d.Requests {
			if l.Phase == "crawl" {
				readAt[l.URL] = l.Seq
			}
		}
		for _, l := range d.Links {
			seq, requested := sentAt[l.Key]
			switch {
			case !requested:
			case l.Action == "external", l.Action == "skipped" &&
				slices.Contains([]capdir.Rule{"outside", "action", "session"}, l.Rule):
				t.Fatalf("link %+v: its key was requested", l)
			case l.Action == "skipped" && l.Rule == "image" && seq > readAt[l.From] &&
				!slices.Contains(seedPaths, l.Key):
				t.Fatalf("link %+v: its key was requested after the body naming it was read", l)
			case l.Action == "skipped" && l.Rule == "upload" && seq > readAt[l.From] &&
				!slices.Contains(seedPaths, l.Key) && !slices.ContainsFunc(d.Links, func(k capdir.Link) bool {
				return strings.HasSuffix(k.Pointer, "/@odata.id") && k.Raw == l.Key && readAt[k.From] < seq &&
					redfish.ParseRef(k.From).Key != l.Key
			}):
				t.Fatalf("link %+v: its key was requested after the body naming it was read, and no @odata.id read "+
					"before, from another body, names it exactly", l)
			case strings.HasSuffix(l.Pointer, "nextLink") && l.Action == "fetched" && seq > readAt[l.From]:
				t.Fatalf("link %+v: a nextLink on a page with no members was requested", l)
			}
		}
	})
}
