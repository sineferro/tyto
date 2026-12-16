// SPDX-License-Identifier: BSD-3-Clause

package platform_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sineferro/tyto/platform"
)

// divergence is a divergences file whose one entry's where is the text given.
func divergence(where string) map[string]string {
	return map[string]string{"divergences.yaml": "apiVersion: tyto/v1\nkind: Divergences\nentries:\n" +
		"  dv-0: {path: " + where + ", what: y, from: provisional}\n"}
}

func TestTreeIsStrict(t *testing.T) {
	if _, err := platform.Load(tree(divergence("x")), b1); err != nil {
		t.Errorf("Load = %v, want a plain entry taken", err)
	}
	for says, where := range map[string]string{"an anchor": "&p x", "an alias": "[&p x, *p]", "a tag": "!p x",
		"a key twice": "x, what: z"} {
		_, err := platform.Load(tree(divergence(where)), b1)
		if !errors.Is(err, platform.ErrMalformed) || !strings.Contains(err.Error(), "divergences.yaml") ||
			!strings.Contains(err.Error(), says) {
			t.Errorf("Load = %v, want divergences.yaml refused for %s", err, says)
		}
	}
}

// The document holds the mapping, its entries and the entry's mapping, so where's value lies at depth 4 and the
// innermost of n sequences around a scalar puts that scalar at depth 4+n.
func TestTreeDepth(t *testing.T) {
	nested := func(n int) string { return strings.Repeat("[", n) + "x" + strings.Repeat("]", n) }
	_, err := platform.Load(tree(divergence(nested(60))), b1)
	if !errors.Is(err, platform.ErrMalformed) || errors.Is(err, platform.ErrTooLarge) {
		t.Errorf("at depth 64: Load = %v, want it read and refused only for its type", err)
	}
	_, err = platform.Load(tree(divergence(nested(61))), b1)
	if !errors.Is(err, platform.ErrTooLarge) || !strings.Contains(err.Error(), "deep") {
		t.Errorf("at depth 65: Load = %v, want it refused as too deep", err)
	}
}

// A tree file is held to a machine file's bounds: 32 MiB, and 2 Mi nodes counted before it is parsed, each file alone
// and the tree's in all.
func TestFileBound(t *testing.T) {
	// The padding is comment lines of 1 KiB, as one line of megabytes takes the parser seconds.
	padded := func(n int) map[string]string {
		d := divergence("x")["divergences.yaml"]
		line := "#" + strings.Repeat("x", 1<<10-2) + "\n"
		pad := strings.Repeat(line, (n-len(d))/len(line))
		return map[string]string{"divergences.yaml": d + pad + "#" + strings.Repeat("x", n-len(d)-len(pad)-2) + "\n"}
	}
	if _, err := platform.Load(tree(padded(32<<20)), b1); err != nil {
		t.Errorf("Load = %v for a file of 32 MiB", err)
	}
	_, err := platform.Load(tree(padded(32<<20+1)), b1)
	if !errors.Is(err, platform.ErrTooLarge) || !strings.Contains(err.Error(), "divergences.yaml") {
		t.Errorf("Load = %v, want a file of 32 MiB and a byte refused as too large", err)
	}
	// Each entry's where is a list of 16 Ki numbers, which the count before the parse takes as two nodes each, for the
	// number and the comma.
	nodes := func(entries int) map[string]string {
		var b strings.Builder
		b.WriteString("apiVersion: tyto/v1\nkind: Divergences\nentries:\n")
		for i := range entries {
			fmt.Fprintf(&b, "  dv-%d: {path: [%s0], what: y, from: provisional}\n", i, strings.Repeat("0,", 16<<10-1))
		}
		return map[string]string{"divergences.yaml": b.String()}
	}
	_, err = platform.Load(tree(nodes(48)), b1)
	if !errors.Is(err, platform.ErrMalformed) || errors.Is(err, platform.ErrTooLarge) {
		t.Errorf("Load = %v, want a file of 48 lists of 16 Ki numbers read, and refused only for its type", err)
	}
	_, err = platform.Load(tree(nodes(72)), b1)
	if !errors.Is(err, platform.ErrTooLarge) || !strings.Contains(err.Error(), "nodes") {
		t.Errorf("Load = %v, want a file of 72 lists of 16 Ki numbers refused as too many nodes", err)
	}
	// The tree's nodes are counted in all, past each file's.
	defer platform.SetLimits(32<<20, 256<<20, 1024, 32<<10, 512<<10)()
	_, err = platform.Load(tree(nodes(48)), b1)
	if !errors.Is(err, platform.ErrTooLarge) || !strings.Contains(err.Error(), "nodes") {
		t.Errorf("Load = %v, want a file within its own bound refused where the tree's nodes are spent", err)
	}
	// The tree's nodes left are counted before the file is parsed: a file past them is refused before the parser could
	// find its broken end.
	broken := nodes(48)
	broken["divergences.yaml"] += "  dv-x: [\n"
	_, err = platform.Load(tree(broken), b1)
	if !errors.Is(err, platform.ErrTooLarge) || !strings.Contains(err.Error(), "nodes") {
		t.Errorf("Load = %v, want a file past the tree's nodes left refused before it is parsed", err)
	}
}
