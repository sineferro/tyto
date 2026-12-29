// SPDX-License-Identifier: BSD-3-Clause

package probe

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// dtNode is a node of a device tree a test builds.
type dtNode struct {
	name       string
	compatible string
	lines      []string
	kids       []dtNode
}

// build is the device tree of root, as a firmware's kernel is given it.
func build(root dtNode) []byte {
	var s, strs bytes.Buffer
	word := func(v uint32) { _ = binary.Write(&s, binary.BigEndian, v) }
	pad := func() {
		for s.Len()%4 != 0 {
			s.WriteByte(0)
		}
	}
	offs := map[string]int{}
	str := func(name string) uint32 {
		if o, ok := offs[name]; ok {
			return uint32(o) //nolint:gosec // a test's few strings
		}
		offs[name] = strs.Len()
		strs.WriteString(name + "\x00")
		return uint32(offs[name]) //nolint:gosec // a test's few strings
	}
	prop := func(name string, v []byte) {
		word(3)
		word(uint32(len(v))) //nolint:gosec // a test's short values
		word(str(name))
		s.Write(v)
		pad()
	}
	var node func(n dtNode)
	node = func(n dtNode) {
		word(1)
		s.WriteString(n.name + "\x00")
		pad()
		if n.compatible != "" {
			prop("compatible", []byte(n.compatible+"\x00"))
		}
		if n.lines != nil {
			prop("gpio-line-names", []byte(strings.Join(n.lines, "\x00")+"\x00"))
		}
		for _, k := range n.kids {
			node(k)
		}
		word(2)
	}
	node(root)
	word(9)
	var h bytes.Buffer
	total := fdtHeader + s.Len() + strs.Len()
	for _, v := range []int{fdtMagic, total, fdtHeader, fdtHeader + s.Len(), fdtHeader, 17, 16, 0, strs.Len(), s.Len()} {
		_ = binary.Write(&h, binary.BigEndian, uint32(v)) //nolint:gosec // a test's small tree
	}
	return slices.Concat(h.Bytes(), s.Bytes(), strs.Bytes())
}

// board is a device tree with a controller of each kind.
var board = dtNode{kids: []dtNode{{name: "ahb", kids: []dtNode{{name: "apb", kids: []dtNode{
	{name: "gpio@1e780800", compatible: "aspeed,ast2600-gpio", lines: []string{"", "", "SECOND_0"}},
	{name: "gpio@1e780000", compatible: "aspeed,ast2600-gpio", lines: []string{"", "", "", "", "", "", "", "", "BATTERY",
		"", "", "", "", "", "", "", "", "", "", "", "", "", "", "", "", "", "", "", "", "", "", "",
		"", "", "", "", "", "", "", "", "", "", "", "", "", "", "", "", "", "", "", "", "", "", "", "",
		"", "", "", "", "", "", "", "", "", "", "", "", "", "", "", "", "", "", "", "", "", "", "", "",
		"", "", "", "", "", "", "", "", "", "", "", "", "", "", "", "", "", "", "", "", "", "", "", "",
		"", "", "", "", "", "", "", "HEARTBEAT_N"}},
	{name: "sgpiom@1e780500", compatible: "aspeed,ast2600-sgpiom", lines: []string{"", "PWRGD_CPU0", "bad name\x01", "",
		strings.Repeat("L", 80)}},
	{name: "bus@1e78a000", kids: []dtNode{{name: "i2c@80", kids: []dtNode{
		{name: "gpio@22", compatible: "nxp,pca9555", lines: []string{"HOST1_PWR_EN"}}}}}},
	{name: "leds", compatible: "gpio-leds"},
	{name: "chip@1", compatible: "vendor,secret-thing", lines: []string{"X"}},
	{name: "Odd Name", compatible: "nxp,pca9535", lines: []string{"Y"}},
}}}}}}

func TestDeviceTreeLines(t *testing.T) {
	t.Run("T-EMUC-183", func(t *testing.T) {
		dt := build(board)
		want := []Controller{
			{Node: "/ahb/apb/gpio@1e780800", Kind: KindGPIO, Names: []LineName{{Index: 2, Name: "SECOND_0"}}},
			{Node: "/ahb/apb/gpio@1e780000", Kind: KindMain, Names: []LineName{{8, "gpioB0", "BATTERY"},
				{111, "gpioN7", "HEARTBEAT_N"}}},
			{Node: "/ahb/apb/sgpiom@1e780500", Kind: KindSerial, Names: []LineName{{Index: 1, Name: "PWRGD_CPU0"},
				{Index: 4, Name: strings.Repeat("L", maxName)}}},
			{Node: "/ahb/apb/bus@1e78a000/i2c@80/gpio@22", Kind: KindExpander,
				Names: []LineName{{Index: 0, Name: "HOST1_PWR_EN"}}},
			{Node: "/ahb/apb/chip@1", Kind: KindOther, Names: []LineName{{Index: 0, Name: "X"}}},
			{Node: "/ahb/apb/a node", Kind: KindExpander, Names: []LineName{{Index: 0, Name: "Y"}}},
		}
		strip := func(cs []Controller) []Controller {
			for i := range cs {
				cs[i].addr, cs[i].soc = 0, false
			}
			return cs
		}
		equal := func(a, b []Controller) bool {
			return slices.EqualFunc(a, b, func(x, y Controller) bool { return same(x, y) && x.More == y.More })
		}
		for _, c := range []struct {
			name  string
			image []byte
			want  []Controller
		}{
			{"a tree's controllers, the SoC's lowest the main one", slices.Concat(make([]byte, 100), dt, make([]byte, 7)), want},
			{"a tree held twice is read once", slices.Concat(dt, dt), want},
			{"a tree across the scan's chunks", slices.Concat(make([]byte, scanChunk-2), dt), want},
			{"a header with no tree", []byte{0xd0, 0x0d, 0xfe, 0xed, 0, 0, 0, 1}, nil},
			{"a tree cut short", dt[:len(dt)-20], nil},
			{"a tree with a token it has not", slices.Concat(dt[:fdtHeader], []byte{0, 0, 0, 7}, dt[fdtHeader+4:]), nil},
		} {
			t.Run(c.name, func(t *testing.T) {
				got, more, _ := controllers(bytes.NewReader(c.image), int64(len(c.image)))
				if !equal(strip(got), c.want) || more {
					t.Errorf("controllers %+v, more %t, want %+v", got, more, c.want)
				}
			})
		}
		t.Run("the main controller's pins are named as the emulator names them", func(t *testing.T) {
			for i, want := range map[int]string{0: "gpioA0", 15: "gpioB7", 207: "gpioZ7", 208: "gpioAA0", 231: "gpioAC7",
				26*27*8 - 1: "gpioZZ7", 26 * 27 * 8: ""} {
				if got := pinName(i); got != want {
					t.Errorf("pin %d: %q, want %q", i, got, want)
				}
			}
		})
		t.Run("at most eight trees that name a controller not yet found are read, and a ninth is said", func(t *testing.T) {
			expander := func(i int) []byte {
				return build(dtNode{kids: []dtNode{{name: fmt.Sprintf("gpio@%x", i), compatible: "nxp,pca9555",
					lines: []string{"N"}}}})
			}
			var empty, eight [][]byte
			for i := range maxTrees {
				empty = append(empty, build(dtNode{kids: []dtNode{{name: "leds", compatible: "gpio-leds"}}}))
				eight = append(eight, expander(i))
			}
			for _, c := range []struct {
				name     string
				image    []byte
				n        int
				wantMore bool
			}{
				{"eight, each again", slices.Concat(slices.Concat(eight...), slices.Concat(eight...)), maxTrees, false},
				{"eight that name nothing, then one that does", slices.Concat(slices.Concat(empty...), expander(9)), 1, false},
				{"nine", slices.Concat(slices.Concat(eight...), expander(9)), maxTrees, true},
			} {
				got, more, _ := controllers(bytes.NewReader(c.image), int64(len(c.image)))
				if len(got) != c.n || more != c.wantMore {
					t.Errorf("%s: %d controllers, more %t", c.name, len(got), more)
				}
			}
		})
		t.Run("the SoC's controller of the lowest address is the main one though it names no line", func(t *testing.T) {
			dt := build(dtNode{kids: []dtNode{
				{name: "gpio@1e780000", compatible: "aspeed,ast2600-gpio"},
				{name: "gpio@1e780800", compatible: "aspeed,ast2600-gpio", lines: []string{"SECOND_0"}},
			}})
			got, _, _ := controllers(bytes.NewReader(dt), int64(len(dt)))
			if len(got) != 1 || got[0].Kind != KindGPIO || got[0].Names[0].Pin != "" {
				t.Errorf("controllers %+v", got)
			}
		})
		t.Run("at most 256 names of a controller and 32 controllers, and said", func(t *testing.T) {
			many := make([]string, maxNames+1)
			for i := range many {
				many[i] = "N"
			}
			var kids []dtNode
			for i := range maxControls + 1 {
				kids = append(kids, dtNode{name: fmt.Sprintf("gpio@%x", i), compatible: "nxp,pca9555", lines: many})
			}
			dt := build(dtNode{kids: kids})
			got, more, _ := controllers(bytes.NewReader(dt), int64(len(dt)))
			if len(got) != maxControls || !more || len(got[0].Names) != maxNames || !got[0].More {
				t.Errorf("%d controllers, more %t", len(got), more)
			}
		})
	})
}

func FuzzDeviceTree(f *testing.F) {
	f.Add(build(board))
	f.Add(build(dtNode{kids: []dtNode{{name: "gpio@0", compatible: "aspeed,ast2500-gpio", lines: []string{"A"}}}}))
	f.Add(build(dtNode{kids: []dtNode{{name: "gpio@0", compatible: "aspeed,ast2600-gpio"},
		{name: "gpio@800", compatible: "aspeed,ast2600-gpio", lines: []string{"A"}}}}))
	f.Fuzz(func(t *testing.T, image []byte) {
		got, _, _ := controllers(bytes.NewReader(image), int64(len(image)))
		if len(got) > maxControls {
			t.Fatal("past the cap")
		}
		for _, c := range got {
			if len(c.Names) > maxNames || len(c.Node) > maxPath || !slices.Contains([]string{KindMain, KindGPIO, KindSerial,
				KindExpander, KindOther}, c.Kind) {
				t.Fatal("a controller outside the bounds")
			}
			for _, n := range c.Names {
				if n.Name == "" || len(n.Name) > maxName || lineName(n.Name) != n.Name {
					t.Fatal("a name outside the bounds")
				}
			}
		}
	})
}

func TestCompatibles(t *testing.T) {
	for _, s := range []string{"vendor,secret-thing", "pca9555", ""} {
		if got, _ := controllerOf(fdtNode{name: "gpio@1e780000", compatible: s}, "/gpio"); got.Kind != KindOther || got.soc {
			t.Errorf("a compatible string that matches no entry, %q: %+v", s, got)
		}
	}
}
