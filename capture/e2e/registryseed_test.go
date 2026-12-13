// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"path/filepath"
	"strconv"
	"testing"

	"github.com/sineferro/tyto/internal/format/capdir"
)

func TestSeedOutsideRedfish(t *testing.T) {
	t.Run("T-CAP-256", func(t *testing.T) {
		const (
			registry = "/registries/BiosAttributeRegistry.1.0.0.json"
			other    = "/registries/MessageRegistry.1.0.0.json"
			bios     = "/redfish/v1/Bios"
			body     = `{"@odata.id":"/redfish/v1/Bios","AttributeRegistry":"BiosAttributeRegistry.1.0.0","Location":[` +
				`{"Uri":"` + registry + `"},{"Uri":"` + other + `"}]}`
			regBody = `{"@odata.id":"` + registry + `","RegistryEntries":{"Attributes":[]}}`
		)
		tree := func(t *testing.T) *bmc {
			return serveTree(t, at("/redfish/v1/", rootLinking(bios)), at(bios, body), at(registry, regBody),
				at(other, `{"@odata.id":"`+other+`"}`))
		}
		outside := []capdir.Link{linkFrom(bios, "/Location/0/Uri", registry, "skipped", "outside"),
			linkFrom(bios, "/Location/1/Uri", other, "skipped", "outside")}

		t.Run("a seed outside /redfish is fetched once and its body stored", func(t *testing.T) {
			b := tree(t)
			r, _ := newRun(t, b)
			r.Family = []string{registry}
			clean(t, complete(t, r))
			onlyRequests(t, b, sessionRun(registry, bios)...)
			d := readOut(t, r.Out)
			l := lineFor(t, d, "GET", registry)
			if l.Status != 200 || l.Phase != "crawl" || l.From != "" || l.Body == nil {
				t.Fatalf("the registry's line %+v; want status 200, phase crawl, no from, a body file", l)
			}
			got, err := d.Body(l)
			if err != nil || string(got) != regBody {
				t.Errorf("the registry's stored body %q, %v; want %q", got, err, regBody)
			}
			hasLinks(t, d, outside...)
		})

		t.Run("with no seed the registry is a recorded link and is not requested", func(t *testing.T) {
			b := tree(t)
			r, _ := newRun(t, b)
			clean(t, complete(t, r))
			hasLinks(t, readOut(t, r.Out), outside...)
			onlyRequests(t, b, sessionRun(bios)...)
		})

		t.Run("a family with a bad seed outside /redfish is refused with nothing sent", func(t *testing.T) {
			withCredentials(t)
			b := serve(t, nil)
			out := filepath.Join(t.TempDir(), "out")
			for name, path := range map[string]string{"a query": registry + "?a=b", "a dot-dot segment": "/registries/../x.json",
				"a relative path": "registries/x.json", "an Actions segment": "/registries/Actions/x"} {
				t.Run(name, func(t *testing.T) {
					dir := aRoost(t)
					writeFamily(t, dir, "bad", "seeds: ["+strconv.QuoteToASCII(path)+"]\n")
					got := command(t, cliArgs(t, "https://"+b.Addr(), "plat", "--out", out, "--roost", dir, "--family", "bad")...)
					refusedFor(t, got, 4, "is not a valid family: a seed the crawl would not fetch")
				})
			}
			nothingReached(t, b, out)
		})
	})
}
