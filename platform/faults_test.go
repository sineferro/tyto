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

func inputTree(signal string) string {
	return with("hardware.yaml", "signals:\n", "signals:\n  psu1.load: "+signal+"\n")
}

// inputRefusals are the ways a signal said to be an input is not one.
var inputRefusals = map[string]string{
	"an expression":              `{from: "sum(gpu1.temp, 1)", input: true}`,
	"another signal":             `{from: gpu1.temp, input: true}`,
	"a counter":                  `{from: "counter(1)", input: true}`,
	"a number in exponent form":  `{from: 2.5e-9, input: true}`,
	"a number of ten digits":     `{from: 2500000000, input: true}`,
	"a number of seven decimals": `{from: 2.1234567, input: true}`,
	"no value":                   `{input: true}`,
}

func TestInputs(t *testing.T) {
	t.Run("a signal of a plain number is an input where it says so", func(t *testing.T) {
		for text, want := range map[string]platform.Signal{"{from: 2500, input: true}": {From: "2500", Input: true},
			`{from: "-2.50", input: true}`: {From: "-2.50", Input: true}, "{from: 2500, input: false}": {From: "2500"},
			`{from: "counter(1)"}`: {From: "counter(1)"}} {
			p := load(t, tree(map[string]string{"hardware.yaml": inputTree(text)}), b1)
			if got := p.Hardware.Signals["psu1.load"]; got != want {
				t.Errorf("%s is read as %+v, want %+v", text, got, want)
			}
		}
	})
	for name, signal := range inputRefusals {
		t.Run("an input from "+name+" is refused", func(t *testing.T) {
			_, err := platform.Load(tree(map[string]string{"hardware.yaml": inputTree(signal)}), b1)
			if !errors.Is(err, platform.ErrMalformed) ||
				!strings.HasSuffix(err.Error(), "an input whose from is no plain number") {
				t.Errorf("Load = %v, want it malformed for its from", err)
			}
		})
	}
}

// FuzzFaults holds the links and the fault data to fixed words: whatever they say, the tree loads, or it is refused in
// words that quote nothing of the file.
func FuzzFaults(f *testing.F) {
	f.Add("links: {gpu1: {width: 16}, psu1: {width: 1}}\nfaults: {poweredReseat: misseat, conditionClearedOn: [ac-cycle]}\n")
	for _, c := range faultRefusals {
		f.Add(c.keys)
	}
	f.Fuzz(func(t *testing.T, keys string) { loadedOrRefused(t, faultedTree(keys)) })
}

// FuzzInputs holds a signal's definition to the same.
func FuzzInputs(f *testing.F) {
	f.Add("{from: 2500, input: true}")
	f.Add("{from: 2500, input: yes}")
	for _, signal := range inputRefusals {
		f.Add(signal)
	}
	f.Fuzz(func(t *testing.T, signal string) { loadedOrRefused(t, inputTree(signal)) })
}

func loadedOrRefused(t *testing.T, hardware string) {
	t.Helper()
	_, err := platform.Load(tree(map[string]string{"hardware.yaml": hardware}), b1)
	if err == nil {
		return
	}
	said, named := strings.CutPrefix(err.Error(), "platform: hardware.yaml ")
	if !errors.Is(err, platform.ErrMalformed) && !errors.Is(err, platform.ErrReference) &&
		!errors.Is(err, platform.ErrTooLarge) || !named || !words.MatchString(said) {
		t.Fatalf("refused as %v, want the file named and fixed words", err)
	}
}
