// SPDX-License-Identifier: BSD-3-Clause

package guestfile

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/yamlfile"
	"github.com/sineferro/tyto/internal/natural"
)

// gpus is a file of owlet's kind GPUs, as far as a roost can say it.
type gpus struct {
	APIVersion string            `yaml:"apiVersion"`
	Kind       string            `yaml:"kind"`
	GPUs       []string          `yaml:"gpus,flow"`
	Keys       keys              `yaml:"keys,omitempty"`
	Faults     map[string]string `yaml:"faults,omitempty"`
	Links      []link            `yaml:"links,omitempty"`
}

type keys struct {
	UUID         string `yaml:"uuid,omitempty"`
	SerialNumber string `yaml:"serialNumber,omitempty"`
	PartNumber   string `yaml:"partNumber,omitempty"`
	PCIAddress   string `yaml:"pciAddress,omitempty"`
	FabricGUID   string `yaml:"fabricGUID,omitempty"`
	PowerState   string `yaml:"powerState,omitempty"`
	Health       string `yaml:"health,omitempty"`
}

type link struct {
	WidthKey string `yaml:"widthKey"`
}

const (
	gpuKind = "gpu"   // a GPU's, among the components of a platform
	hole    = "{gpu}" // stands for a GPU's name in a key

	addressKey = hole + ".pci-address" // a fact beside the state

	maxGPUs = 8
	lost    = "lost" // what a GPU that nobody can reach shows
)

// GPUs is owlet's file of the GPUs of m, with what given has besides, which is at least what NVML says of the product. The GPUs
// are in the order of their PCI addresses, as in NVML, and those that the layout does not have come last, by their names.
func GPUs(m *Machine, given []byte) ([]byte, error) {
	names := m.gpus()
	if n := len(names); n == 0 || n > maxGPUs {
		return nil, fmt.Errorf("%w: the platform has %d parts of the kind gpu, and the file is of 1 to %d", ErrRoost, n, maxGPUs)
	}
	f := gpus{APIVersion: "owlet/v0", Kind: "GPUs", GPUs: names, Faults: map[string]string{}}
	at := func(key func(gpu string) statekey.Key) string {
		if k := key(hole).String(); m.tells(names, k) {
			return k
		}
		return ""
	}
	region := func(name string) func(string) statekey.Key {
		return func(gpu string) statekey.Key { return statekey.Region(gpu, name) }
	}
	f.Keys = keys{UUID: at(statekey.UUID), SerialNumber: at(statekey.Serial), PartNumber: at(statekey.PartNumber),
		FabricGUID: at(statekey.NodeGUID), PowerState: at(region(statekey.PowerRegion)),
		Health: at(region(statekey.HealthRegion))}
	if m.tells(names, addressKey) {
		f.Keys.PCIAddress = addressKey
	}
	f.Faults[statekey.Faulted(hole, statekey.FaultAbsent).String()] = lost
	if slices.ContainsFunc(names, func(gpu string) bool { return len(m.Hardware.Components[gpu].Firmware) > 0 }) {
		f.Faults[statekey.Faulted(hole, statekey.FaultDark).String()] = lost // only a flash leaves a part so
	}
	var err error
	if f.Links, err = m.links(names); err != nil {
		return nil, err
	}
	root, err := with(f, given)
	if err != nil {
		return nil, err
	}
	const product = "it is of the product: --with gives it"
	for _, keys := range [][]string{{"mokka", "version"}, {"mokka", "system", "driver_version"}} {
		if err := needs(root, product, keys...); err != nil {
			return nil, err
		}
	}
	named, err := m.told(root, names)
	if err != nil {
		return nil, err
	}
	notes := []string{m.from("gpus")}
	if more := m.unnamed(names, named); len(more) > 0 {
		notes = append(notes, "The roost does not say what these keys measure. Name those to show below keys, by --with:")
		for _, k := range more {
			notes = append(notes, "  "+k)
		}
	}
	return text(root, notes...)
}

func (m *Machine) gpus() []string {
	var names []string
	for name, c := range m.Hardware.Components {
		if c.Kind == gpuKind {
			names = append(names, name)
		}
	}
	slices.SortFunc(names, func(a, b string) int {
		x, y := m.functions(a), m.functions(b)
		if len(x) > 0 && len(y) > 0 {
			return x[0].Address.Compare(y[0].Address)
		}
		return cmp.Or(cmp.Compare(min(len(y), 1), min(len(x), 1)), natural.Compare(a, b))
	})
	return names
}

// tells says whether the port can tell of key, for one of the names at least where the key has a hole for one.
func (m *Machine) tells(names []string, key string) bool {
	return slices.ContainsFunc(names, func(gpu string) bool {
		if key == addressKey {
			return len(m.functions(gpu)) > 0
		}
		k, err := statekey.Parse(strings.ReplaceAll(key, hole, gpu))
		return err == nil && m.Tells(k)
	})
}

// links are the NVLinks of each GPU: the parts with a link that it carries. The file has one list for all GPUs, so each has to
// have the same, by names that differ in the GPU's alone.
func (m *Machine) links(names []string) ([]link, error) {
	var first []link
	for i, gpu := range names {
		var parts []string
		for part := range m.Hardware.Links {
			if m.Hardware.Components[part].Board == gpu {
				parts = append(parts, part)
			}
		}
		slices.SortFunc(parts, natural.Compare)
		var of []link
		for _, part := range parts {
			if !strings.Contains(part, gpu) {
				return nil, fmt.Errorf("%w: the name of %s, a link of %s, does not have the GPU's in it", ErrRoost, part, gpu)
			}
			of = append(of, link{statekey.Region(strings.ReplaceAll(part, gpu, hole), statekey.LinkWidth).String()})
		}
		if i == 0 {
			first = of
		} else if !slices.Equal(of, first) {
			return nil, fmt.Errorf("%w: the links of %s and %s differ, and the file has one list for all", ErrRoost, names[0],
				gpu)
		}
	}
	return first, nil
}

// told are the keys that the file names, each of which the port can tell of.
func (m *Machine) told(root *yaml.Node, names []string) (map[string]bool, error) {
	var all []*yaml.Node
	if keys := yamlfile.Below(root, "keys"); keys != nil {
		for _, key := range yamlfile.Pairs(keys) {
			all = append(all, key)
		}
	}
	for key := range yamlfile.Pairs(yamlfile.Below(root, "faults")) {
		all = append(all, key)
	}
	if links := yamlfile.Below(root, "links"); links != nil {
		for _, l := range links.Content {
			if key := yamlfile.Below(l, "widthKey"); key != nil {
				all = append(all, key)
			}
		}
	}
	named := map[string]bool{}
	for _, n := range all {
		if !m.tells(names, n.Value) {
			return nil, fmt.Errorf("%w: line %d: a key that the state port of this platform does not tell", ErrGiven, n.Line)
		}
		named[n.Value] = true
	}
	return named, nil
}

// unnamed are the keys of the signals of the GPUs that are not among named, sorted.
func (m *Machine) unnamed(names []string, named map[string]bool) []string {
	out := map[string]bool{}
	for signal := range m.Hardware.Signals {
		gpu, rest, _ := strings.Cut(signal, ".")
		if k := statekey.Quantity(hole + "." + rest).String(); slices.Contains(names, gpu) && !named[k] {
			out[k] = true
		}
	}
	return slices.Sorted(maps.Keys(out))
}
