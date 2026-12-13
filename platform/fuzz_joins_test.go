// SPDX-License-Identifier: BSD-3-Clause

package platform_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/sineferro/tyto/platform"
)

// FuzzJoins holds the join words to their closed sets: whatever the topology's joins say, the tree loads with each join a
// redirect whose readiness is one of the two words, or is refused in words that quote nothing of the file.
func FuzzJoins(f *testing.F) {
	for _, seed := range []string{"[]", "[{from: bmc, to: rly, mode: redirect, readiness: host-boot-complete}]",
		"[{from: bmc, to: rly, mode: redirect, readiness: always}]", "[{from: bmc, to: rly, mode: link, readiness: always}]",
		"[{from: bmc, to: rly, mode: redirect}]", "[{from: bmc, to: rly, mode: redirect, readiness: never}]",
		"[{from: bmc, to: rly, mode: redirect, readiness: always, link: x}]", "[{from: rly, to: rly, mode: redirect}]",
		"[{from: bmc, to: gone, mode: redirect, readiness: always}]",
		"[{from: bmc, to: rly, mode: redirect, readiness: always}, {from: bmc, to: rly, mode: redirect, readiness: always}]",
		"[{from: rly, to: bmc, mode: redirect, readiness: always}]",
		"[{from: bmc, to: rly, mode: redirect, readiness: always}, {from: rly, to: bmc, mode: redirect, readiness: always}]"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, joins string) {
		topology := strings.Replace(base["topology.yaml"], "joins:\n  - {from: bmc, to: rly, mode: redirect, "+
			"readiness: host-boot-complete}\n", "joins: "+joins+"\n", 1)
		p, err := platform.Load(tree(map[string]string{"topology.yaml": topology}), b1)
		if err != nil {
			said, named := strings.CutPrefix(err.Error(), "platform: topology.yaml ")
			if !errors.Is(err, platform.ErrMalformed) && !errors.Is(err, platform.ErrReference) &&
				!errors.Is(err, platform.ErrTooLarge) || !named || !words.MatchString(said) {
				t.Fatalf("refused as %v, want the file named and fixed words", err)
			}
			return
		}
		joined := map[string]bool{}
		for _, j := range p.Topology.Joins {
			if j.Mode != platform.Redirect || j.Readiness != platform.HostBootComplete && j.Readiness != platform.Always {
				t.Fatalf("loaded a join of mode %q and readiness %q", j.Mode, j.Readiness)
			}
			if joined[j.To] {
				t.Fatalf("loaded %s joined twice", j.To)
			}
			joined[j.To] = true
			if len(p.Topology.Controllers[j.From].Exposed) == 0 || len(p.Topology.Controllers[j.To].Exposed) > 0 {
				t.Fatalf("loaded a join from %s to %s that is not from an exposed controller to an unexposed one", j.From, j.To)
			}
		}
	})
}
