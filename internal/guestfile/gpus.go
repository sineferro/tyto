// SPDX-License-Identifier: BSD-3-Clause

package guestfile

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/roost/platform"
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
	Module       string `yaml:"module,omitempty"`
	FabricGUID   string `yaml:"fabricGUID,omitempty"`
	Slot         string `yaml:"slot,omitempty"`
	TrayIndex    string `yaml:"trayIndex,omitempty"`
	Temperature  string `yaml:"temperature,omitempty"`
	Power        string `yaml:"power,omitempty"`
	PowerState   string `yaml:"powerState,omitempty"`
	Health       string `yaml:"health,omitempty"`
}

type link struct {
	WidthKey string `yaml:"widthKey"`
}

const (
	gpuKind     = "gpu"     // a GPU's, among the components of a platform
	chassisKind = "chassis" // and the chassis'
	hole        = "{gpu}"   // stands for a GPU's name in a key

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
	measured := m.measured(names)
	for i, key := range []*string{&f.Keys.Temperature, &f.Keys.Power, &f.Keys.Module, &f.Keys.Slot, &f.Keys.TrayIndex} {
		*key = measured[i].key()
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
	var open []string
	for _, x := range measured {
		if len(x.fit) > 0 && yamlfile.Below(root, "keys", x.member) == nil {
			open = append(open, "  "+x.member+": "+strings.Join(x.fit, ", "))
		}
	}
	if len(open) > 0 {
		notes = append(append(notes, "The roost does not say which of these signals to show. Name one below keys, by --with:"),
			open...)
	}
	if more := m.unnamed(names, named); len(more) > 0 {
		notes = append(notes, "The roost does not say what these keys measure. Name those to show below keys, by --with:")
		for _, k := range more {
			notes = append(notes, "  "+k)
		}
	}
	return text(root, notes...)
}

// measure is a member below keys that a signal of a kind shows, and the keys of the signals that fit. One that is not of every
// GPU, as that of a board which carries only some, does not serve for all, and neither does one of another kind at another GPU.
type measure struct {
	member string
	kind   platform.SignalKind
	shared bool // whether it is the same for all GPUs
	fit    []string
	some   bool // whether one of fit does not serve for every GPU
}

// key is the one key that fits, "" for none and for several.
func (x measure) key() string {
	if len(x.fit) != 1 || x.some {
		return ""
	}
	return x.fit[0]
}

// measured are the members that signals show: each a signal of the GPU itself or, where all GPUs share it, one of a part that
// carries them or of the chassis.
func (m *Machine) measured(names []string) []measure {
	out := []measure{{member: "temperature", kind: platform.SignalTemperature}, {member: "power", kind: platform.SignalPower},
		{member: "module", kind: platform.SignalModule}, {member: "slot", kind: platform.SignalSlot, shared: true},
		{member: "trayIndex", kind: platform.SignalTrayIndex, shared: true}}
	carried := m.carried(names)
	for _, signal := range slices.Sorted(maps.Keys(m.Hardware.Signals)) {
		kind := m.Hardware.Signals[signal].Kind
		i := slices.IndexFunc(out, func(x measure) bool { return x.kind == kind })
		if i < 0 {
			continue
		}
		owner, rest, _ := strings.Cut(signal, ".")
		gpu := slices.Contains(names, owner)
		carries := m.Hardware.Components[owner].Kind == chassisKind || carried[owner] > 0
		if gpu {
			signal = hole + "." + rest
		} else if !out[i].shared || !carries {
			continue
		}
		if k := statekey.Quantity(signal).String(); m.tells(names, k) && !slices.Contains(out[i].fit, k) {
			out[i].fit = append(out[i].fit, k)
			out[i].some = out[i].some ||
				!gpu && m.Hardware.Components[owner].Kind != chassisKind && carried[owner] < len(names) ||
				gpu && slices.ContainsFunc(names, func(other string) bool {
					s, has := m.Hardware.Signals[other+"."+rest]
					return has && s.Kind != kind
				})
		}
	}
	return out
}

// carried is how many of the GPUs each part carries, itself or by a part that it carries.
func (m *Machine) carried(names []string) map[string]int {
	out := map[string]int{}
	for _, gpu := range names {
		for part := m.Hardware.Components[gpu].Board; part != ""; part = m.Hardware.Components[part].Board {
			out[part]++
		}
	}
	return out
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

// unnamed are the keys of the signals of the GPUs that have no kind and are not among named, sorted.
func (m *Machine) unnamed(names []string, named map[string]bool) []string {
	out := map[string]bool{}
	for id, signal := range m.Hardware.Signals {
		gpu, rest, _ := strings.Cut(id, ".")
		if k := statekey.Quantity(hole + "." + rest).String(); slices.Contains(names, gpu) && signal.Kind == "" && !named[k] {
			out[k] = true
		}
	}
	return slices.Sorted(maps.Keys(out))
}
