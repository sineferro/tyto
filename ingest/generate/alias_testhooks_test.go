// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package generate_test

import (
	"math/rand/v2"
	"testing"

	"github.com/sineferro/tyto/ingest/generate"
)

func TestAliasTotals(t *testing.T) {
	t.Run("the totals bound the scalars kept of every body, by count and by bytes, the first paths kept", func(t *testing.T) {
		bodies := map[string]string{
			c1 + "/Sensors/A": sensor("A", "Temperature", "Cel", "50", 0),
			c1 + "/Sensors/B": sensor("B", "Temperature", "Cel", "51", 0),
		}
		n, size := generate.Kept(generate.Resource{Path: c1 + "/Sensors/A", Body: []byte(bodies[c1+"/Sensors/A"])})
		if n <= 0 || size <= 0 {
			t.Fatalf("a sensor body keeps %d scalars of %d bytes", n, size)
		}
		for _, c := range []struct {
			scalars, bytes, want int
		}{{2 * n, 2 * size, 2}, {2*n - 1, 2 * size, 1}, {2 * n, 2*size - 1, 1}} {
			restore := generate.SetTotals(c.scalars, c.bytes)
			for seed := range uint64(8) {
				got := tableOf(generate.Aliases(resources(bodies, rand.New(rand.NewPCG(seed, 2))), nums))
				if _, first := got[c1+"/Sensors/A#/Reading"]; len(got) != c.want || !first {
					t.Errorf("bounds %d, %d, order %d: %v, want %d quantities, the first path's among them", c.scalars,
						c.bytes, seed, got, c.want)
				}
			}
			restore()
		}
	})
}
