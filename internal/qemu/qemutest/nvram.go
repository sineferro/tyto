// SPDX-License-Identifier: BSD-3-Clause

package qemutest

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"slices"
	"unicode/utf16"
)

// A variable store as a test writes and reads it, from the layout alone and with no code of the package that tyto reads and
// writes one with, so that a mistake there is not made twice.

// Where the parts of the image are: the volume's header, the store's, the first variable, the end of the store's area, the
// header of the firmware's work area with the queue after it, and the spare blocks.
const (
	nvImage  = 0x84000
	nvStore  = 0x48
	NVFirst  = 0x64
	NVEnd    = 0x40000
	NVWork   = 0x41000
	nvHeader = 60 // of a variable

	NVLive     = 0x3f // the state of a variable that stands
	NVReplaced = 0x3e // of one that stands until the one being written in its place does
	NVDeleted  = 0x3c // of one that is gone
	NVHeld     = 0x7f // of one whose header alone was written
)

// GlobalGUID is the namespace of the boot variables.
var GlobalGUID = guid16("61dfe48bca93d211aa0d00e098032b8c")

func guid16(s string) (g [16]byte) {
	b, _ := hex.DecodeString(s)
	copy(g[:], b)
	return g
}

// NVVar is one variable of a store. Raw is all its bytes, which ReadNVRAM alone gives.
type NVVar struct {
	State byte // NVLive where it is 0
	Attrs uint32
	GUID  [16]byte
	Name  string
	Data  []byte
	Extra []byte // the 28 bytes of its header that a signed variable uses; zeros where it has none
	Raw   []byte
}

// Global is a variable of the boot namespace that stands and that an OS may read.
func Global(name string, data []byte) NVVar {
	return NVVar{Attrs: 7, GUID: GlobalGUID, Name: name, Data: data}
}

func (v NVVar) bytes() []byte {
	le := binary.LittleEndian
	name := append(utf16.Encode([]rune(v.Name)), 0)
	b := le.AppendUint16(nil, 0x55aa)
	state := v.State
	if state == 0 {
		state = NVLive
	}
	b = append(b, state, 0)
	b = le.AppendUint32(b, v.Attrs)
	b = append(b, append(slices.Clone(v.Extra), make([]byte, 28-len(v.Extra))...)...)
	b = le.AppendUint32(b, uint32(2*len(name))) //nolint:gosec // a test's
	b = le.AppendUint32(b, uint32(len(v.Data))) //nolint:gosec // a test's
	b = append(b, v.GUID[:]...)
	for _, c := range name {
		b = le.AppendUint16(b, c)
	}
	return append(b, v.Data...)
}

// NVRAM is the image of a store that holds vars in order, as a firmware leaves one: healthy, the rest of it erased, and
// with no write of its own pending.
func NVRAM(vars ...NVVar) []byte {
	le := binary.LittleEndian
	img := bytes.Repeat([]byte{0xff}, nvImage)
	clear(img[:NVFirst])
	copy(img[0x10:], unhex("8d2bf1ff96768b4ca9852747075b4f50"))
	le.PutUint64(img[0x20:], nvImage)
	copy(img[0x28:], "_FVH")
	le.PutUint32(img[0x2c:], 0x0004feff)
	le.PutUint16(img[0x30:], nvStore)
	img[0x37] = 2
	le.PutUint32(img[0x38:], nvImage/0x1000)
	le.PutUint32(img[0x3c:], 0x1000)
	NVSum(img)
	copy(img[nvStore:], unhex("782cf3aa7b949a43a1802e144ec37792"))
	le.PutUint32(img[nvStore+16:], NVEnd-nvStore)
	img[nvStore+20], img[nvStore+21] = 0x5a, 0xfe
	at := NVFirst
	for _, v := range vars {
		b := v.bytes()
		copy(img[at:], b)
		at = (at + len(b) + 3) &^ 3
	}
	copy(img[NVWork:], unhex("2b29589e687c7d49a0ce6500fd9f1b952caf2c64feffffffe00f000000000000"))
	return img
}

// NVWithin is img with room for area bytes of variables and not for all that the firmware gives them, for a test that makes so
// many images that their size is what it costs. What is left of the work area begins a block behind the variables, as in img.
func NVWithin(img []byte, area int) []byte {
	area = min((area+3)&^3, NVEnd-NVFirst)
	out := slices.Concat(img[:NVFirst+area], img[NVEnd:NVWork+0x80])
	le := binary.LittleEndian
	le.PutUint64(out[0x20:], uint64(len(out)))
	le.PutUint32(out[nvStore+16:], uint32(NVFirst+area-nvStore)) //nolint:gosec // below NVEnd
	NVSum(out)
	return out
}

// NVAreaEnd is the end of the variables' area of img.
func NVAreaEnd(img []byte) int { return nvStore + int(binary.LittleEndian.Uint32(img[nvStore+16:])) }

// NVSum sets the checksum of the volume's header.
func NVSum(img []byte) {
	le := binary.LittleEndian
	le.PutUint16(img[0x32:], 0)
	var sum uint16
	for i := 0; i < nvStore; i += 2 {
		sum += le.Uint16(img[i:])
	}
	le.PutUint16(img[0x32:], -sum)
}

// NVPending puts a write of the firmware's own in the work area of img: one whose data wait in the spare blocks to be put in
// their place, or, where done is set, one that has been.
func NVPending(img []byte, done bool) []byte {
	img = slices.Clone(img)
	le := binary.LittleEndian
	q := img[NVWork+32:]
	head, record := byte(0xfc), byte(0xfd)
	if done {
		head, record = 0xf8, 0xf9
	}
	clear(q[:80])
	q[0], q[40] = head, record
	copy(q[1:4], "\xff\xff\xff")
	copy(q[4:], GlobalGUID[:])
	le.PutUint64(q[24:], 1)
	le.PutUint64(q[40+16:], nvStore)
	le.PutUint64(q[40+24:], NVEnd-nvStore)
	le.PutUint64(q[40+32:], 0xfffffffffffbe000)
	return img
}

func unhex(s string) []byte {
	b, _ := hex.DecodeString(s)
	return b
}

// ReadNVRAM is every variable of img in order, whatever its state.
func ReadNVRAM(img []byte) []NVVar {
	le := binary.LittleEndian
	var out []NVVar
	for at, end := NVFirst, NVAreaEnd(img); at+nvHeader <= end && le.Uint16(img[at:]) == 0x55aa; {
		h := img[at:]
		n, d := int(le.Uint32(h[36:])), int(le.Uint32(h[40:]))
		u := make([]uint16, n/2)
		for i := range u {
			u[i] = le.Uint16(h[nvHeader+2*i:])
		}
		v := NVVar{State: h[2], Attrs: le.Uint32(h[4:]), GUID: [16]byte(h[44:60]), Name: string(utf16.Decode(u[:len(u)-1])),
			Data: h[nvHeader+n : nvHeader+n+d], Extra: h[8:36], Raw: h[:nvHeader+n+d]}
		out = append(out, v)
		at = (at + nvHeader + n + d + 3) &^ 3
	}
	return out
}

// NVStanding is what stands of the variable name of the boot namespace in img, nil for none.
func NVStanding(img []byte, name string) []byte {
	for _, v := range ReadNVRAM(img) {
		if v.State == NVLive && v.Name == name && v.GUID == GlobalGUID {
			return v.Data
		}
	}
	return nil
}

// Numbers are the 16-bit numbers that data holds, as a boot order does, and NVOrder the data that holds them.
func Numbers(data []byte) []uint16 {
	var out []uint16
	for ; len(data) >= 2; data = data[2:] {
		out = append(out, binary.LittleEndian.Uint16(data))
	}
	return out
}

func NVOrder(numbers ...uint16) []byte {
	var b []byte
	for _, n := range numbers {
		b = binary.LittleEndian.AppendUint16(b, n)
	}
	return b
}

// EntryName is the variable of the boot entry numbered n.
func EntryName(n uint16) string { return fmt.Sprintf("Boot%04X", n) }

// The nodes of a device path.
var (
	nodeEnd  = unhex("7fff0400")
	nodeRoot = unhex("02010c00d041030a00000000")
	nodeNVMe = unhex("0317100001000000")
	nodeIPv4 = append(unhex("030c1b00"), make([]byte, 23)...)
	nodeIPv6 = append(unhex("030d3c00"), make([]byte, 56)...)
	nodeURI  = unhex("03180400")
	nodeUSB  = unhex("030506000100")
)

func pathOf(nodes ...[]byte) []byte { return append(bytes.Join(nodes, nil), nodeEnd...) }

func nodePCI(device, function byte) []byte { return []byte{1, 1, 6, 0, function, device} }

func nodeMAC(mac [6]byte) []byte {
	b := append(unhex("030b2500"), mac[:]...)
	return append(append(b, make([]byte, 26)...), 1)
}

// The device paths that the firmware gives what it finds. eui is what its disk node holds of the namespace.
func DiskPath(device, function byte, eui uint64) []byte {
	return pathOf(nodeRoot, nodePCI(device, function), binary.LittleEndian.AppendUint64(slices.Clone(nodeNVMe), eui))
}
func PXEPath(device byte, mac [6]byte) []byte { return PXEPathAt(device, 0, mac) }

// PXEPathAt is the path of a network boot by the card at a function of the device, and HTTPPathTo of an HTTP boot that names uri.
func PXEPathAt(device, function byte, mac [6]byte) []byte {
	return pathOf(nodeRoot, nodePCI(device, function), nodeMAC(mac), nodeIPv4)
}
func HTTPPathTo(device, function byte, mac [6]byte, uri string) []byte {
	return pathOf(nodeRoot, nodePCI(device, function), nodeMAC(mac), nodeIPv4,
		append(binary.LittleEndian.AppendUint16([]byte{3, 0x18}, uint16(4+len(uri))), uri...)) //nolint:gosec // short
}
func PXE6Path(device byte, mac [6]byte) []byte {
	return pathOf(nodeRoot, nodePCI(device, 0), nodeMAC(mac), nodeIPv6)
}
func HTTPPath(device byte, mac [6]byte) []byte {
	return pathOf(nodeRoot, nodePCI(device, 0), nodeMAC(mac), nodeIPv4, nodeURI)
}
func USBPath(device byte) []byte { return pathOf(nodeRoot, nodePCI(device, 0), nodeUSB) }

// FilePath is the path of the program in the firmware's own volume whose id starts with first: the shell, or another.
func FilePath(shell bool) []byte {
	file := "04061400" + "21aa2c4614760345836e8ab6f4662331"
	if shell {
		file = "04061400" + "83a5047c3e9e1c4fad65e05268d0b4d1"
	}
	return pathOf(unhex("04071400c9bdb87cebf8344faaea3ee4af6516a1"), unhex(file))
}

// OSPath is the path that an OS gives its loader: a partition by its id, and a file on it.
func OSPath() []byte {
	disk := append(unhex("04012a0001000000"), make([]byte, 34)...)
	file := unhex("04040c00")
	for _, c := range "\\os\x00" {
		file = append(file, byte(c), 0) //nolint:gosec // ASCII
	}
	return pathOf(disk, file)
}

// LoadOption is the data of a boot entry.
func LoadOption(title string, path []byte, data ...byte) []byte {
	b := binary.LittleEndian.AppendUint32(nil, 1)
	b = binary.LittleEndian.AppendUint16(b, uint16(len(path))) //nolint:gosec // a test's
	for _, c := range append(utf16.Encode([]rune(title)), 0) {
		b = binary.LittleEndian.AppendUint16(b, c)
	}
	return append(append(b, path...), data...)
}
