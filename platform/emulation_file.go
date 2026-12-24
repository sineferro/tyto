// SPDX-License-Identifier: BSD-3-Clause

package platform

import (
	"fmt"
	"slices"
	"strconv"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/tyto/internal/yamlread"
)

const maxEmulationFile = 1 << 20

// ParseEmulation reads one emulation file that stands alone, held to the rules of a tree's but for what only a tree can
// say: whether the levels, links, signals and parts it names are there, have their firmware and power, and are flashed by
// the controller. A file that a tree takes is read.
func ParseEmulation(data []byte) (*Emulation, error) {
	const name = "emulation.yaml"
	if len(data) > maxEmulationFile {
		return nil, fmt.Errorf("platform: %s %w", name, ErrTooLarge)
	}
	r := &reader{}
	doc, err := r.parse(name, data)
	if err != nil {
		return nil, err
	}
	var e Emulation
	if err := decodeNode(name, "Emulation", doc, data, &e); err != nil {
		return nil, err
	}
	t, h := standing(&e)
	if err := checkEmulation(name, "bmc", &e, t, h); err != nil {
		return nil, err
	}
	return &e, nil
}

// standing is a topology and hardware that hold whatever e refers to: each part with its firmware and power, flashed by
// the controller.
func standing(e *Emulation) (*Topology, *Hardware) {
	t := &Topology{Controllers: map[string]Controller{}}
	h := &Hardware{Signals: map[string]Signal{}, Components: map[string]Component{}, Statechart: map[string]Chart{}}
	var levels, flashed []string
	part := func(of, firmware string) {
		c := h.Components[of]
		c.Firmware = append(c.Firmware, firmware)
		h.Components[of] = c
		h.Statechart[of] = Chart{Regions: []string{"power"}}
		flashed = append(flashed, of)
	}
	for _, r := range e.Recipes {
		levels = append(levels, r.Levels...)
		for _, l := range r.Links {
			t.Controllers[l.To] = Controller{}
		}
		for _, x := range r.I2C {
			h.Signals[x.Signal] = Signal{}
			for _, s := range x.Signals {
				h.Signals[s] = Signal{}
			}
			if x.Of != "" {
				part(x.Of, x.Firmware)
			}
			for _, g := range x.Registers {
				part(g.Of, g.Firmware)
			}
		}
		for _, s := range r.Storage {
			if s.Holds != nil {
				part(s.Holds.Component, s.Holds.Firmware)
			}
		}
	}
	h.Wiring = map[string]Wiring{"bmc": {Flash: flashed}}
	slices.Sort(levels)
	bmc := t.Controllers["bmc"]
	bmc.Levels = slices.Compact(levels)
	t.Controllers["bmc"] = bmc
	return t, h
}

// ParseSize reads a size as an emulation file writes one.
func ParseSize(text string) (Size, error) {
	var s Size
	err := s.UnmarshalYAML(&yaml.Node{Kind: yaml.ScalarNode, Value: text})
	return s, err
}

// MarshalYAML writes a size in the largest unit that holds it whole.
func (s Size) MarshalYAML() (any, error) {
	for _, u := range []struct {
		suffix string
		n      Size
	}{{"GiB", 1 << 30}, {"MiB", 1 << 20}, {"KiB", 1 << 10}} {
		if s >= u.n && s%u.n == 0 {
			return strconv.FormatInt(int64(s/u.n), 10) + u.suffix, nil
		}
	}
	return int64(s), nil
}

// MarshalYAML writes a recipe's lines in the order of LineKeys, which is the order a controller sets them in.
func (r Recipe) MarshalYAML() (any, error) {
	type plain Recipe
	var n yaml.Node
	if err := n.Encode(plain(r)); err != nil {
		return nil, err
	}
	if lines := yamlread.Below(&n, "lines"); lines != nil {
		byName := map[string][]*yaml.Node{}
		for i := 0; i+1 < len(lines.Content); i += 2 {
			byName[lines.Content[i].Value] = lines.Content[i : i+2 : i+2]
		}
		var ordered []*yaml.Node
		for _, k := range r.LineKeys() {
			ordered = append(ordered, byName[k]...)
		}
		lines.Content = ordered
	}
	return &n, nil
}

// MarshalYAML writes the variables as a mapping in their order.
func (e EnvSet) MarshalYAML() (any, error) {
	n := &yaml.Node{Kind: yaml.MappingNode}
	for _, v := range e {
		var value yaml.Node
		var from any = v.Value.Text
		if v.Value.MAC != "" {
			from = map[string]string{"mac": v.Value.MAC}
		}
		if err := value.Encode(from); err != nil {
			return nil, err
		}
		n.Content = append(n.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: v.Name}, &value)
	}
	return n, nil
}
