// SPDX-License-Identifier: BSD-3-Clause

package probe

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// The bounds of what is read of an image's device trees.
const (
	fdtMagic    = 0xd00dfeed
	fdtHeader   = 40
	maxFDT      = 1 << 20 // a device tree's bytes
	maxTrees    = 8
	maxDepth    = 32
	maxControls = 32
	maxNames    = 256 // named lines of one controller
	maxPath     = 160
	scanChunk   = 1 << 20
)

// The kinds of a controller of lines, as a report names them.
const (
	KindMain     = "gpio controller, the main one"
	KindGPIO     = "gpio controller"
	KindSerial   = "serial gpio controller, which the emulator does not have"
	KindExpander = "i2c gpio expander, which tyto does not play"
	KindOther    = "another controller"
)

// LineName is a line a device tree names: its offset in its controller, its pin where the controller is the main one, and
// its name.
type LineName struct {
	Index int
	Pin   string
	Name  string
}

// Controller is a node of a device tree that names its lines.
type Controller struct {
	Node   string // the node's path, as /ahb/apb/gpio@1e780000
	Kind   string
	Names  []LineName
	More   bool
	addr   uint64 // the node's unit address, which picks the main controller among those of the SoC
	soc    bool
	banked bool // its registers are laid out in banks of 32 lines, as watched reads them
	lpc    uint32
}

// imageLines is the controllers of lines the image's device trees name, and whether there were more, and where the SoC they are
// of has its LPC block; none where the image cannot be read, which the run then says.
func imageLines(path string) ([]Controller, bool, uint32) {
	f, err := os.Open(path) //nolint:gosec // the image the caller gave
	if err != nil {
		return nil, false, 0
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, false, 0
	}
	return controllers(f, st.Size())
}

// controllers are those the device trees in the image name lines of, the trees found by their header anywhere in it. A tree
// that is held twice, as in an image with two copies of its kernel, gives its controllers once, and only a tree that gives
// one not yet found counts to maxTrees; more says one past them was found. The LPC block is that of the SoC whose GPIO
// controller a tree has, whether or not it names a line, and 0 where none is known.
func controllers(r io.ReaderAt, size int64) (out []Controller, more bool, lpc uint32) {
	trees, past := 0, false
	lowest, soc := uint64(0), false
	var buf [scanChunk + 3]byte
	for at := int64(0); at < size && !past; at += scanChunk {
		n, _ := r.ReadAt(buf[:min(int64(len(buf)), size-at)], at)
		for i := 0; i+4 <= n && !past; i++ {
			if binary.BigEndian.Uint32(buf[i:]) != fdtMagic {
				continue
			}
			found, ok := tree(r, at+int64(i))
			for _, c := range found {
				lpc = cmp.Or(lpc, c.lpc)
			}
			if !ok || !slices.ContainsFunc(found, func(c Controller) bool { return fresh(out, c) }) {
				continue
			}
			if trees == maxTrees {
				more, past = true, true
				break
			}
			trees++
			for _, c := range found {
				if c.soc && (!soc || c.addr < lowest) {
					lowest, soc = c.addr, true
				}
				switch {
				case !fresh(out, c):
				case len(out) == maxControls:
					more = true
				default:
					out = append(out, c)
				}
			}
		}
	}
	if soc {
		markMain(out, lowest)
	}
	return out, more, lpc
}

// fresh is whether c names lines and is not among out.
func fresh(out []Controller, c Controller) bool {
	return len(c.Names) > 0 && !slices.ContainsFunc(out, func(x Controller) bool { return same(x, c) })
}

func same(a, b Controller) bool {
	return a.Node == b.Node && a.Kind == b.Kind && slices.Equal(a.Names, b.Names)
}

// markMain marks as the main one the controller at the SoC's lowest unit address, whose lines are the pins the probe reads.
// Where the SoC's controller there names no line, none is the main one.
func markMain(cs []Controller, lowest uint64) {
	best := slices.IndexFunc(cs, func(c Controller) bool { return c.soc && c.addr == lowest })
	if best < 0 {
		return
	}
	cs[best].Kind = KindMain
	for i := range cs[best].Names {
		cs[best].Names[i].Pin = pinName(cs[best].Names[i].Index)
	}
}

// pinName is the emulator's name of the main controller's line at the offset: eight to a group, the groups A to Z, then AA
// on; none past ZZ.
func pinName(i int) string {
	const letters = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	g := i / 8
	group := letters[g%26 : g%26+1]
	switch {
	case g >= 26*27:
		return ""
	case g >= 26:
		group = letters[g/26-1:g/26] + group
	}
	return "gpio" + group + strconv.Itoa(i%8)
}

// tree reads the device tree whose header is at off, and gives the controllers it names lines of.
func tree(r io.ReaderAt, off int64) ([]Controller, bool) {
	var h [fdtHeader]byte
	if _, err := r.ReadAt(h[:], off); err != nil {
		return nil, false
	}
	word := func(i int) uint32 { return binary.BigEndian.Uint32(h[4*i:]) }
	total, structs, strs, version := word(1), word(2), word(3), word(5)
	if total < fdtHeader || total > maxFDT || version < 16 || structs >= total || strs >= total {
		return nil, false
	}
	b := make([]byte, total)
	if _, err := r.ReadAt(b, off); err != nil {
		return nil, false
	}
	return walk(b[structs:], b[strs:])
}

type fdtNode struct {
	name       string
	compatible string
	names      []string
}

// walk reads a tree's structure block, which strings' offsets name the properties of.
func walk(s, strs []byte) (out []Controller, ok bool) {
	var stack []fdtNode
	for p := 0; p+4 <= len(s); {
		tok := binary.BigEndian.Uint32(s[p:])
		p += 4
		switch tok {
		case 1: // a node begins
			end := bytes.IndexByte(s[p:], 0)
			if end < 0 || len(stack) == maxDepth {
				return nil, false
			}
			stack = append(stack, fdtNode{name: string(s[p : p+end])})
			p = align(p + end + 1)
		case 2: // a node ends
			if len(stack) == 0 {
				return nil, false
			}
			n := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			path := ""
			for i, p := range stack {
				if i > 0 { // the root's name is empty
					path += "/" + nodeName(p.name)
				}
			}
			if c, named := controllerOf(n, path+"/"+nodeName(n.name)); named || c.soc {
				out = append(out, c)
			}
		case 3: // a property
			if p+8 > len(s) || len(stack) == 0 {
				return nil, false
			}
			size, at := int(binary.BigEndian.Uint32(s[p:])), int(binary.BigEndian.Uint32(s[p+4:]))
			p += 8
			if size < 0 || size > len(s)-p || at < 0 || at >= len(strs) {
				return nil, false
			}
			name, _, _ := bytes.Cut(strs[at:], []byte{0})
			v := s[p : p+size]
			p = align(p + size)
			n := &stack[len(stack)-1]
			switch string(name) {
			case "compatible":
				first, _, _ := bytes.Cut(v, []byte{0})
				n.compatible = string(first)
			case "gpio-line-names":
				n.names = strings.Split(strings.TrimSuffix(string(v), "\x00"), "\x00")
			}
		case 4: // nothing
		case 9: // the end
			return out, len(stack) == 0
		default:
			return nil, false
		}
	}
	return nil, false
}

func align(p int) int { return (p + 3) &^ 3 }

// controllerOf is the node at path as a controller, and whether it names a line; one of the SoC's that names none is kept
// for its address. Its kind is by its compatible string alone, so that no other word of the tree reaches a report; the
// names of its path are held to the characters a node's name has.
func controllerOf(n fdtNode, path string) (Controller, bool) {
	c := Controller{Node: path[:min(len(path), maxPath)], Kind: KindOther}
	for i, name := range n.names {
		name = lineName(name)
		switch {
		case name == "":
		case len(c.Names) == maxNames:
			c.More = true
		default:
			c.Names = append(c.Names, LineName{Index: i, Name: name})
		}
	}
	if k := slices.IndexFunc(compatibles, func(k compatible) bool {
		ok, _ := filepath.Match(k.pattern, n.compatible)
		return ok
	}); k >= 0 {
		c.Kind, c.soc, c.banked, c.lpc = compatibles[k].kind, compatibles[k].soc, compatibles[k].banked, compatibles[k].lpc
	}
	if c.soc {
		_, unit, _ := strings.Cut(n.name, "@")
		for _, d := range unit {
			v := strings.IndexRune("0123456789abcdef", d)
			if v < 0 || c.addr > 1<<59 {
				c.soc = false
				break
			}
			c.addr = c.addr<<4 | uint64(v)
		}
	}
	return c, len(c.Names) > 0
}

// lineName is a name held to the characters the kernel's line names are made of, and to maxName; one of other bytes is none.
func lineName(s string) string {
	s = s[:min(len(s), maxName)]
	for _, r := range s {
		if (r < 'A' || r > 'Z') && (r < 'a' || r > 'z') && (r < '0' || r > '9') && !strings.ContainsRune("_-.+", r) {
			return ""
		}
	}
	return s
}

func nodeName(s string) string {
	s = s[:min(len(s), maxName)]
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && !strings.ContainsRune("@,_-.+", r) {
			return "a node"
		}
	}
	return s
}
