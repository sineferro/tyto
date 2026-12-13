// SPDX-License-Identifier: BSD-3-Clause

package platform_test

import (
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/platform"
)

var refusalName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

// FuzzSteps holds the firmware steps file to its shape: whatever it says, the tree loads with a list of bundle ids for the
// selected bundle, none twice and none its own, or is refused in words that quote nothing of the file.
func FuzzSteps(f *testing.F) {
	for _, seed := range []string{"next: {b1: [b2], b2: []}\n", "next: {b1: [], b2: [b1]}\n", "next: {b2: []}\n", "next: {}\n",
		"next: {b1: [b1], b2: []}\n", "next: {b1: [b2, b2], b2: []}\n", "next: {b1: [qq9 x], b2: []}\n", "next: {b1: qq9}\n",
		"next: {b1: , b2: []}\n", "next: {b1: ~, b2: []}\n", "next: {b1: [b2, null], b2: []}\n", "next: [b1]\n",
		"refusal: qq9\nnext: {b1: [], b2: []}\n", "next: {b1: [], b1: []}\n",
		"refusal: ~\nnext: {b1: [], b2: []}\n", "refusal: \"\"\nnext: {b1: [], b2: []}\n",
		"refusal: [a]\nnext: {b1: [], b2: []}\n",
		"refusal: a\nrefusal: b\nnext: {b1: [], b2: []}\n",
		"next: &a {b1: []}\nx: *a\n", "next: {b1: [b2], b2: []}\n---\nnext: {}\n"} {
		f.Add("apiVersion: tyto/v1\nkind: FirmwareSteps\n" + seed)
	}
	f.Add("apiVersion: tyto/v1\nkind: Bundle\nnext: {b1: []}\n")
	f.Fuzz(func(t *testing.T, doc string) {
		if doc == "" {
			t.Skip("an empty body removes the file from the test tree")
		}
		p, err := platform.Load(tree(map[string]string{stepsFile: doc}), b1)
		if err != nil {
			if strings.Contains(err.Error(), stepsFile) {
				said, _ := strings.CutPrefix(err.Error(), "platform: "+stepsFile+" ")
				if !errors.Is(err, platform.ErrMalformed) && !errors.Is(err, platform.ErrReference) &&
					!errors.Is(err, platform.ErrVersion) && !errors.Is(err, platform.ErrTooLarge) || !words.MatchString(said) {
					t.Fatalf("refused as %v, want fixed words", err)
				}
			}
			return
		}
		if p.Steps == nil {
			t.Fatal("a tree with the file loaded with no steps")
		}
		list, ok := p.Steps.Next["b1"]
		if !ok || list == nil {
			t.Fatalf("loaded steps with no list for the selected bundle: %+v", p.Steps)
		}
		if r := p.Steps.Refusal; r != "" && !refusalName.MatchString(r) {
			t.Fatalf("loaded a refusal of %d bytes that is no name", len(r))
		}
		for from, to := range p.Steps.Next {
			for i, name := range to {
				if name == from || slices.Contains(to[:i], name) {
					t.Fatalf("loaded %s listing %s twice or itself", from, name)
				}
			}
		}
	})
}
