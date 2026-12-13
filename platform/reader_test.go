// SPDX-License-Identifier: BSD-3-Clause

package platform_test

import (
	"errors"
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

// A tree file is decoded at several hundred times its size, so the default bound is 384 KiB.
func TestFileBound(t *testing.T) {
	padded := func(n int) map[string]string {
		d := divergence("x")["divergences.yaml"]
		return map[string]string{"divergences.yaml": d + "#" + strings.Repeat("x", n-len(d)-2) + "\n"}
	}
	if _, err := platform.Load(tree(padded(384<<10)), b1); err != nil {
		t.Errorf("Load = %v for a file of 384 KiB", err)
	}
	_, err := platform.Load(tree(padded(384<<10+1)), b1)
	if !errors.Is(err, platform.ErrTooLarge) || !strings.Contains(err.Error(), "divergences.yaml") {
		t.Errorf("Load = %v, want a file of 384 KiB and a byte refused as too large", err)
	}
}
