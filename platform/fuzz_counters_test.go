// SPDX-License-Identifier: BSD-3-Clause

package platform_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/sineferro/tyto/platform"
)

// FuzzCounters holds the counter table's refusals to fixed words: whatever its rows say, the tree loads, or it is refused
// in words that quote nothing of the file. That a loaded table is one a machine runs is the machine's to hold.
func FuzzCounters(f *testing.F) {
	for _, seed := range []string{
		"  volatile: {signals: [\"gpu*.errors\"], lives: machine, resetOn: [perst, ac-loss]}\n",
		"  kept: {signals: [gpu1.lifetime], lives: machine}\n  uptime: {signals: [psu1.uptime], lives: rly}\n",
		"  x: {signals: [\"gpu1.[\"], lives: machine}\n", "  x: {signals: [], lives: machine}\n",
		"  x: {signals: [\"fan*.errors\"], lives: machine}\n",
		"  x: {signals: [gpu1.errors], lives: machine}\n  y: {signals: [\"gpu1.*\"], lives: machine}\n",
		"  x: {signals: [gpu1.errors], lives: gpu1}\n", "  x: {signals: [gpu1.errors]}\n",
		"  x: {signals: [gpu1.errors], lives: machine, resetOn: [\"a b\"]}\n",
		"  x: {signals: [gpu1.errors], lives: machine, resetOn: [perst, perst]}\n",
		"  x: {signals: [gpu1.errors], lives: machine, resets: [perst]}\n",
		"  x: {signals: [gpu1.errors, \"gpu1.e*\"], lives: machine}\n",
		"  x: {signals: [\"gpu1.*\"], lives: machine}\n", "  x: {signals: [gpu1.errors], lives: machine, resetOn: [brownout]}\n",
		"  x: {signals: [psu1.uptime], lives: machine, resetOn: [reseat]}\n",
		"  x: {signals: [psu1.uptime], lives: machine, resetOn: [controller-reset]}\n"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, rows string) {
		_, err := platform.Load(tree(map[string]string{"hardware.yaml": countedTree(rows)}), b1)
		if err == nil {
			return
		}
		said, named := strings.CutPrefix(err.Error(), "platform: hardware.yaml ")
		if !errors.Is(err, platform.ErrMalformed) && !errors.Is(err, platform.ErrReference) &&
			!errors.Is(err, platform.ErrTooLarge) || !named || !words.MatchString(said) {
			t.Fatalf("refused as %v, want the file named and fixed words", err)
		}
	})
}
