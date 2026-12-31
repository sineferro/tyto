// SPDX-License-Identifier: BSD-3-Clause

package guestfile

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/libhootl/pcie/pci"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
)

// rack is a machine of the parts given, each as name:kind:board, whose port tells the keys given and every fault.
func rack(parts []string, tells ...string) *Machine {
	hw := &platform.Hardware{Components: map[string]platform.Component{}, Links: map[string]platform.Link{},
		Signals: map[string]platform.Signal{}}
	for _, p := range parts {
		f := strings.Split(p, ":")
		hw.Components[f[0]] = platform.Component{Kind: f[1], Board: f[2]}
		if f[1] == "port" {
			hw.Links[f[0]] = platform.Link{Width: 4}
		}
	}
	return &Machine{Tree: "platforms/rack", Bundle: "b1", Hardware: hw, PCI: &platform.PCILayout{},
		Tells: func(k statekey.Key) bool {
			return k.Class() == statekey.FaultKey || k.Name() == statekey.LinkWidth || slices.Contains(tells, k.String())
		},
		Text: func(statekey.Key) string { return "" }}
}

// at puts an endpoint of the part into the layout of m.
func (m *Machine) at(address, part string) *platform.PCIFunction {
	id, class := pci.ID{Vendor: 0xbbbb, Device: 2}, pci.Class(0x030200)
	f := platform.PCIFunction{Function: pci.Function{ID: &id, Class: &class}, Part: part}
	if err := f.Address.UnmarshalText([]byte(address)); err != nil {
		panic(err)
	}
	m.PCI.Functions = append(m.PCI.Functions, f)
	return &m.PCI.Functions[len(m.PCI.Functions)-1]
}

const product = "mokka: {version: '1.0', system: {driver_version: '999.1'}}\n"

func TestLinkOfDevice(t *testing.T) {
	best := pci.Link{Width: 16, Speed: "32GT/s"}
	const all = "  maxLink:\n    width: 16\n    speed: 32GT/s\n"
	for name, c := range map[string]struct {
		best, link *pci.Link
		has, says  string
	}{
		"nobody saw it trained":                  {&best, nil, all, ""},
		"it was down":                            {&best, &pci.Link{}, all, ""},
		"it was seen at no known speed":          {&best, &pci.Link{Width: 8}, all + "  link:\n    width: 8\n", ""},
		"the best speed is not known":            {&pci.Link{Width: 16}, nil, "", "/pci/maxLink/speed is needed"},
		"lanes that the format does not have":    {&pci.Link{Width: 12, Speed: "8GT/s"}, nil, "", "no link of 12 lanes at"},
		"a speed that the format does not have":  {&pci.Link{Width: 16, Speed: "128GT/s"}, nil, "", "at \"128GT/s\""},
		"trained lanes the format does not have": {&best, &pci.Link{Width: 32, Speed: "8GT/s"}, "", "no link of 32 lanes"},
	} {
		t.Run(name, func(t *testing.T) {
			m := rack([]string{"gpu0:gpu:"})
			f := m.at("0000:01:00.0", "gpu0")
			f.MaxLink, f.Link = c.best, c.link
			file, err := Device(m, "gpu0", false, nil)
			if c.says != "" {
				if err == nil || !strings.HasPrefix(err.Error(), ErrRoost.Error()) || !strings.Contains(err.Error(), c.says) {
					t.Errorf("%v, want %q", err, c.says)
				}
				return
			}
			if _, pciOf, _ := strings.Cut(string(file), "class: \"030200\"\n"); err != nil || pciOf != c.has {
				t.Errorf("%v, and after the class\n%s\nwant\n%s", err, pciOf, c.has)
			}
		})
	}
	t.Run("a computer without a layout", func(t *testing.T) {
		m := rack([]string{"gpu0:gpu:"})
		m.PCI = nil
		if _, err := Device(m, "gpu0", false, nil); err == nil || !strings.Contains(err.Error(), "no PCI layout") {
			t.Errorf("%v", err)
		}
	})
}

func TestLinkAboveTheBest(t *testing.T) {
	for given, refused := range map[string]bool{
		"{width: 8, speed: 16GT/s}":  false,
		"{width: 4, speed: 16GT/s}":  true,
		"{width: 16, speed: 8GT/s}":  true,
		"{width: 16, speed: 32GT/s}": false,
	} {
		m := rack([]string{"gpu0:gpu:"})
		m.at("0000:01:00.0", "gpu0").Link = &pci.Link{Width: 8, Speed: "16GT/s"}
		_, err := Device(m, "gpu0", false, []byte("pci: {maxLink: "+given+"}"))
		if refused != (err != nil) || refused && !strings.HasSuffix(err.Error(), "0000:01:00.0 is above the best that it can") {
			t.Errorf("with the best link %s: %v", given, err)
		}
	}
}

func TestGivenIsBounded(t *testing.T) {
	m := rack([]string{"gpu0:gpu:"})
	bytes := product + "#" + strings.Repeat("x", MaxGiven-len(product)-1)
	deep := func(n int) string { return product + "a: " + strings.Repeat("[", n) + strings.Repeat("]", n) }
	for name, c := range map[string]struct{ fits, over, says string }{
		"bytes": {bytes, bytes + "x", "is over the byte limit"},
		"depth": {deep(29), deep(40), "is nested too deep"},
		"nodes": {product + many(7), product + many(17), "takes the nodes over their limit"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := GPUs(m, []byte(c.fits)); err != nil {
				t.Errorf("one that fits: %v", err)
			}
			if _, err := GPUs(m, []byte(c.over)); err == nil || !strings.Contains(err.Error(), c.says) {
				t.Errorf("one over: %v, want %q", err, c.says)
			}
		})
	}
}

// many is a member of rows lists of 4000 values each.
func many(rows int) string {
	return "a:\n" + strings.Repeat("  - ["+strings.Repeat("0,", 4000)+"]\n", rows)
}

func TestKeysOfGPUs(t *testing.T) {
	m := rack([]string{"gpu0:gpu:", "gpu1:gpu:"}, "q:gpu1.guid", "gpu0.power", "gpu0.link-set", "q:gpu2.serial")
	file, err := GPUs(m, []byte(product))
	if err != nil {
		t.Fatal(err)
	}
	const want = "gpus: [gpu0, gpu1]\nkeys:\n  fabricGUID: q:{gpu}.guid\n  powerState: '{gpu}.power'\n" +
		"faults:\n  f:{gpu}.absent: lost\nmokka: "
	if !strings.Contains(string(file), want) {
		t.Errorf("the file is\n%s\nand has not\n%s", file, want)
	}
}

// What a GPU's signals and those of the parts that carry it are, their kinds say, where one alone fits.
func TestKindsOfSignals(t *testing.T) {
	const temperature, power, module, slot, tray = platform.SignalTemperature, platform.SignalPower, platform.SignalModule,
		platform.SignalSlot, platform.SignalTrayIndex
	const which = "# The roost does not say which of these signals to show. Name one below keys, by --with:\n"
	const unsaid = "# The roost does not say what these keys measure. Name those to show below keys, by --with:\n"
	parts := []string{"gpu0:gpu:base", "gpu1:gpu:base", "base:board:tray", "tray:tray:", "chassis:chassis:", "nic0:nic:tray"}
	apart := []string{"gpu0:gpu:left", "gpu1:gpu:right", "left:board:tray", "right:board:tray", "tray:tray:"}
	type kinds map[string]platform.SignalKind
	for name, c := range map[string]struct {
		parts             []string
		signals           kinds
		given, keys, note string
	}{
		"one of each": {parts, kinds{"gpu0.t": temperature, "gpu1.t": temperature, "gpu0.w": power, "gpu1.m": module,
			"chassis.s": slot, "tray.i": tray}, "",
			"  module: q:{gpu}.m\n  slot: q:chassis.s\n  trayIndex: q:tray.i\n  temperature: q:{gpu}.t\n" +
				"  power: q:{gpu}.w\n", ""},
		"a slot of the GPUs themselves":        {parts, kinds{"gpu0.s": slot, "gpu1.s": slot}, "", "  slot: q:{gpu}.s\n", ""},
		"a slot of the board that they are on": {parts, kinds{"base.s": slot}, "", "  slot: q:base.s\n", ""},
		"signals of no kind, whatever their names": {parts, kinds{"gpu0.temperature": "", "chassis.slot": ""}, "", "",
			unsaid + "#   q:{gpu}.temperature\n"},
		"a kind that the file has no key for": {parts, kinds{"gpu0.v": platform.SignalVoltage}, "", "", ""},
		"signals of parts that do not count": {parts, kinds{"chassis.t": temperature, "base.w": power, "tray.m": module,
			"nic0.s": slot, "nic0.i": tray}, "", "", ""},
		"two temperatures and two slots": {parts, kinds{"gpu0.t": temperature, "gpu0.u": temperature, "base.s": slot,
			"chassis.s": slot}, "", "",
			which + "#   temperature: q:{gpu}.t, q:{gpu}.u\n#   slot: q:base.s, q:chassis.s\n"},
		"two temperatures, and one of them given": {parts, kinds{"gpu0.t": temperature, "gpu0.u": temperature, "gpu0.w": power},
			"keys: {temperature: 'q:{gpu}.u'}", "  power: q:{gpu}.w\n  temperature: 'q:{gpu}.u'\n", ""},
		"GPUs that name it otherwise": {parts, kinds{"gpu0.t0": temperature, "gpu1.t1": temperature}, "", "",
			which + "#   temperature: q:{gpu}.t0, q:{gpu}.t1\n"},
		"a signal of another kind at another GPU": {parts, kinds{"gpu0.t": temperature, "gpu1.t": power}, "", "",
			which + "#   temperature: q:{gpu}.t\n#   power: q:{gpu}.t\n"},
		"a signal of no kind at another GPU": {parts, kinds{"gpu0.t": temperature, "gpu1.t": ""}, "", "",
			which + "#   temperature: q:{gpu}.t\n" + unsaid + "#   q:{gpu}.t\n"},
		"a signal of no kind at the first GPU": {parts, kinds{"gpu0.t": "", "gpu1.t": temperature}, "", "",
			which + "#   temperature: q:{gpu}.t\n" + unsaid + "#   q:{gpu}.t\n"},
		"a slot of one GPU's board alone": {apart, kinds{"left.s": slot}, "", "", which + "#   slot: q:left.s\n"},
		"a slot of each GPU's board": {apart, kinds{"left.s": slot, "right.s": slot}, "", "",
			which + "#   slot: q:left.s, q:right.s\n"},
	} {
		t.Run(name, func(t *testing.T) {
			m := rack(c.parts)
			for id, kind := range c.signals {
				m.Hardware.Signals[id] = platform.Signal{From: "1", Kind: kind}
			}
			m.Tells = func(k statekey.Key) bool {
				_, signal := c.signals[k.Name()]
				return k.Class() == statekey.FaultKey || k.Class() == statekey.QuantityKey && signal
			}
			file, err := GPUs(m, []byte(product+c.given))
			if err != nil {
				t.Fatal(err)
			}
			_, keys, _ := strings.Cut(string(file), "gpus: [gpu0, gpu1]\n")
			keys, _, _ = strings.Cut(strings.TrimPrefix(keys, "keys:\n"), "faults:\n")
			notes, _, _ := strings.Cut(string(file), "apiVersion")
			_, notes, _ = strings.Cut(notes, "\n")
			if keys != c.keys || notes != c.note {
				t.Errorf("the keys are\n%s\nand the notes\n%s\nwant\n%s\nand\n%s", keys, notes, c.keys, c.note)
			}
		})
	}
	t.Run("a key that the port does not tell is not taken", func(t *testing.T) {
		m := rack([]string{"gpu0:gpu:"}, "q:gpu0.t")
		m.Hardware.Signals["gpu0.t"] = platform.Signal{From: "1", Kind: temperature}
		m.Hardware.Signals["gpu0.w"] = platform.Signal{From: "1", Kind: power}
		file, err := GPUs(m, []byte(product))
		if err != nil || !strings.Contains(string(file), "keys:\n  temperature: q:{gpu}.t\nfaults:") {
			t.Errorf("%v, and the file is\n%s", err, file)
		}
	})
}

func TestGPUsRefused(t *testing.T) {
	var nine []string
	for i := range 9 {
		nine = append(nine, fmt.Sprintf("gpu%d:gpu:", i))
	}
	for name, c := range map[string]struct {
		parts       []string
		given, says string
	}{
		"no GPU":    {[]string{"nic0:nic:"}, product, "the platform has 0 parts of the kind gpu"},
		"nine GPUs": {nine, product, "the platform has 9 parts of the kind gpu"},
		"a link whose name does not have the GPU's": {[]string{"gpu0:gpu:", "link0:port:gpu0"}, product,
			"the name of link0, a link of gpu0, does not have the GPU's in it"},
		"GPUs with other links": {[]string{"gpu0:gpu:", "gpu1:gpu:", "gpu0-l0:port:gpu0", "gpu1-l1:port:gpu1"}, product,
			"the links of gpu0 and gpu1 differ"},
		"a link of one GPU alone": {[]string{"gpu0:gpu:", "gpu1:gpu:", "gpu1-l0:port:gpu1"}, product,
			"the links of gpu0 and gpu1 differ"},
		"a link given with a key that the port cannot tell": {[]string{"gpu0:gpu:"}, product + "links: [{widthKey: gpu0.speed}]",
			"line 2: a key that the state port of this platform does not tell"},
		"a member whose name is a list": {[]string{"gpu0:gpu:"}, "[0]:\n" + product, "line 1: the name of a member is no text"},
		"links given beside those of the roost": {[]string{"gpu0:gpu:", "gpu0-l0:port:gpu0"}, product + "links: []",
			"line 2: /links comes from the roost"},
	} {
		t.Run(name, func(t *testing.T) {
			if file, err := GPUs(rack(c.parts), []byte(c.given)); err == nil || !strings.Contains(err.Error(), c.says) {
				t.Errorf("%v, want %q; the file is\n%s", err, c.says, file)
			}
		})
	}
}

func TestOrderOfGPUs(t *testing.T) {
	m := rack([]string{"gpu10:gpu:", "gpu9:gpu:", "gpu2:gpu:", "gpu1:gpu:", "x007:gpu:", "x10:gpu:", "a0:gpu:"})
	m.at("0001:01:00.0", "gpu1")
	m.at("0000:c1:00.0", "gpu2")
	if got, want := m.gpus(), []string{"gpu2", "gpu1", "a0", "gpu9", "gpu10", "x007", "x10"}; !slices.Equal(got, want) {
		t.Errorf("the order is %v, want %v", got, want)
	}
}

// A text that is taken comes back as it is written, whatever is in it, in a file that is YAML.
func FuzzGiven(f *testing.F) {
	f.Add(product)
	f.Add("mokka: {version: 1.0, system: {driver_version: 0x1f}, a: 1e-30, b: [~, on, '0x1']}\nkeys: {module: \"q:{gpu}.uuid\"}")
	f.Add("mokka:\n  version: |\n    1\n  system: {driver_version: \"\\u0001\"}\n")
	f.Add("mokka: {version: 0, system: {driver_version: 0}, a: }")
	f.Add("keys: ~\nfaults: []\nlinks: {a: b}\n" + product)
	f.Add("[0]:\n" + product)
	f.Add("links: [a, {widthKey: [b]}]\nfaults: {[a]: b}\n" + product)
	m := rack([]string{"gpu0:gpu:"}, "q:gpu0.uuid")
	f.Fuzz(func(t *testing.T, given string) {
		file, err := GPUs(m, []byte(given))
		if err != nil {
			return
		}
		var in, out struct {
			Mokka yaml.Node `yaml:"mokka"`
		}
		if err := yaml.Unmarshal(file, &out); err != nil {
			t.Fatalf("the file is not YAML: %v\n%s", err, file)
		}
		if err := yaml.Unmarshal([]byte(given), &in); err != nil {
			t.Fatal(err)
		}
		if a, b := scalars(&in.Mokka), scalars(&out.Mokka); !slices.Equal(a, b) {
			t.Errorf("mokka was %q and is %q", a, b)
		}
	})
}

// scalars are the tags and the texts of the values below n.
func scalars(n *yaml.Node) (out []string) {
	if n.ShortTag() == "!!null" {
		return []string{"null"}
	}
	if n.Kind == yaml.ScalarNode {
		return []string{n.ShortTag() + " " + n.Value}
	}
	for _, c := range n.Content {
		out = append(out, scalars(c)...)
	}
	return out
}
