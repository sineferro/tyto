// SPDX-License-Identifier: BSD-3-Clause

package platform_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/sineferro/tyto/platform"
)

// faultedTree is the base hardware with the links and the fault data given, each a whole key and its value.
func faultedTree(keys string) string {
	return with("hardware.yaml", "wiring:\n", keys+"wiring:\n")
}

func TestLinksAndFaults(t *testing.T) {
	t.Run("the links and the fault data are read as written", func(t *testing.T) {
		hw := faultedTree("links: {gpu1: {width: 16, misseated: 4}, psu1: {width: 1}}\nfaults: {poweredReseat: misseat, " +
			"conditionClearedOn: [ac-cycle, reseat], keptClearedOn: [controller-reset]}\n")
		p, err := platform.Load(tree(map[string]string{"hardware.yaml": hw}), b1)
		if err != nil {
			t.Fatal(err)
		}
		four := 4
		if want := map[string]platform.Link{"gpu1": {Width: 16, Misseated: &four}, "psu1": {Width: 1}}; !reflect.DeepEqual(
			p.Hardware.Links, want) {
			t.Errorf("Links = %+v, want %+v", p.Hardware.Links, want)
		}
		want := platform.Faults{PoweredReseat: platform.ReseatMisseats, ConditionClearedOn: []string{"ac-cycle", "reseat"},
			KeptClearedOn: []string{"controller-reset"}}
		if !reflect.DeepEqual(p.Hardware.Faults, want) {
			t.Errorf("Faults = %+v, want %+v", p.Hardware.Faults, want)
		}
	})
	t.Run("a tree that states neither loads with no links and every fault on its default", func(t *testing.T) {
		if p := load(t, tree(nil), b1); len(p.Hardware.Links) != 0 || !reflect.DeepEqual(p.Hardware.Faults,
			platform.Faults{}) {
			t.Errorf("Links = %+v, Faults = %+v, want none", p.Hardware.Links, p.Hardware.Faults)
		}
	})
	for _, c := range faultRefusals {
		t.Run(c.name+" is refused", func(t *testing.T) {
			_, err := platform.Load(tree(map[string]string{"hardware.yaml": faultedTree(c.keys)}), b1)
			if !errors.Is(err, c.want) {
				t.Errorf("Load = %v, want %v", err, c.want)
			}
		})
	}
}

var faultRefusals = []struct {
	name, keys string
	want       error
}{
	{"a link of no component", "links: {gpu9: {width: 16}}\n", platform.ErrReference},
	{"a link of a computer", "links: {host: {width: 16}}\n", platform.ErrReference},
	{"a link of no width", "links: {gpu1: {width: 0}}\n", platform.ErrMalformed},
	{"a link wider than any", "links: {gpu1: {width: 65}}\n", platform.ErrMalformed},
	{"a link with a key it does not take", "links: {gpu1: {width: 16, speed: 32}}\n", platform.ErrMalformed},
	{"a width seated badly below none", "links: {gpu1: {width: 16, misseated: -1}}\n", platform.ErrMalformed},
	{"a width seated badly as wide as the link", "links: {gpu1: {width: 16, misseated: 16}}\n", platform.ErrMalformed},
	{"an outcome of a reseat with power that is none", "faults: {poweredReseat: wobble}\n", platform.ErrMalformed},
	{"an event no part goes through", "faults: {conditionClearedOn: [brownout]}\n", platform.ErrMalformed},
	{"an event named twice", "faults: {keptClearedOn: [ac-cycle, ac-cycle]}\n", platform.ErrMalformed},
	{"a fault key the platform does not take", "faults: {heals: [ac-cycle]}\n", platform.ErrMalformed},
}

// FuzzFaults holds the links and the fault data to fixed words: whatever they say, the tree loads, or it is refused in
// words that quote nothing of the file.
func FuzzFaults(f *testing.F) {
	f.Add("links: {gpu1: {width: 16}, psu1: {width: 1}}\nfaults: {poweredReseat: misseat, conditionClearedOn: [ac-cycle]}\n")
	for _, c := range faultRefusals {
		f.Add(c.keys)
	}
	f.Fuzz(func(t *testing.T, keys string) {
		_, err := platform.Load(tree(map[string]string{"hardware.yaml": faultedTree(keys)}), b1)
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
