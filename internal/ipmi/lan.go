// SPDX-License-Identifier: BSD-3-Clause

package ipmi

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

// The parameters of a LAN configuration that tyto serves, by their numbers.
const (
	LANProgress         uint8 = 0
	LANAuthSupport      uint8 = 1
	LANAuthEnables      uint8 = 2
	LANAddress          uint8 = 3
	LANSource           uint8 = 4
	LANMAC              uint8 = 5
	LANMask             uint8 = 6
	LANHeader           uint8 = 7
	LANARPControl       uint8 = 10
	LANARPInterval      uint8 = 11
	LANGateway          uint8 = 12
	LANGatewayMAC       uint8 = 13
	LANBackupGateway    uint8 = 14
	LANBackupGatewayMAC uint8 = 15
	LANCommunity        uint8 = 16
	LANVLAN             uint8 = 20
	LANVLANPriority     uint8 = 21
	LANSuiteCount       uint8 = 22
	LANSuites           uint8 = 23
	LANSuiteLevels      uint8 = 24
	LANBadPasswords     uint8 = 26
)

// What LANProgress may be set to. A commit ends no setting.
const (
	LANComplete  byte = 0
	LANSetting   byte = 1
	LANCommitted byte = 2
)

// LANSourceDHCP is the LANSource of an address that DHCP gives.
const LANSourceDHCP byte = 2

// LANParameter is the data of a parameter, and whether a Set may change it.
type LANParameter struct {
	Data     []byte
	Settable bool
}

// LANParameters are parameters by their numbers.
type LANParameters map[uint8]LANParameter

// lanForm is how the data of a parameter is written as JSON: as one value, or a VLAN's id and whether it is on.
type lanForm struct {
	otherwise []byte // the data where nothing states any
	read      func(values []json.RawMessage) ([]byte, bool)
	write     func(data []byte) []string
}

const (
	communitySize = 18
	lastVLAN      = 4094
	vlanOn        = 0x80
)

var lanForms = map[uint8]lanForm{
	LANAddress:          addressForm,
	LANSource:           textForm([]byte{0}, sourceOf, sourceWord),
	LANMAC:              macForm,
	LANMask:             maskForm,
	LANHeader:           textForm([]byte{0x40, 0x40, 0x10}, headerOf, headerText),
	LANARPControl:       numberForm(2, 3),
	LANARPInterval:      numberForm(3, 255),
	LANGateway:          addressForm,
	LANGatewayMAC:       macForm,
	LANBackupGateway:    addressForm,
	LANBackupGatewayMAC: macForm,
	LANCommunity:        textForm(append([]byte("public"), make([]byte, communitySize-6)...), communityOf, communityText),
	LANVLAN:             {[]byte{0, 0}, readVLAN, writeVLAN},
	LANVLANPriority:     numberForm(0, 7),
}

var (
	addressForm = textForm(make([]byte, 4), ipv4Of, func(data []byte) (string, bool) {
		return netip.AddrFrom4([4]byte(data)).String(), true
	})
	maskForm = textForm(make([]byte, 4), ipv4Of, func(data []byte) (string, bool) {
		ones, _ := net.IPMask(data).Size() // none too for one with a gap
		return net.IP(data).String(), ones > 0
	})
	macForm = textForm(make([]byte, 6), hardwareOf, func(data []byte) (string, bool) {
		return strings.ToUpper(net.HardwareAddr(data).String()), true
	})
)

// DefaultLAN is the data of a parameter where nothing states any, nil for one that has no JSON form.
func DefaultLAN(number uint8) []byte { return slices.Clone(lanForms[number].otherwise) }

// ReadLAN is the data of a parameter whose JSON values are given: a VLAN's id and whether it is on, and one value of any other.
// A null or an empty text is data of zeros.
func ReadLAN(number uint8, values ...json.RawMessage) ([]byte, bool) {
	f, ok := lanForms[number]
	if want := map[bool]int{false: 1, true: 2}[number == LANVLAN]; !ok || len(values) != want {
		return nil, false
	}
	return f.read(values)
}

// WriteLAN is the JSON values that ReadLAN reads as the data, if a Set may give the parameter that. A source that is not told is
// the fixed one, as which it reads, and a mask of no bits or with a gap is none.
func WriteLAN(number uint8, data []byte) ([]json.RawMessage, bool) {
	f, ok := lanForms[number]
	if !ok || len(data) != len(f.otherwise) {
		return nil, false
	}
	var out []json.RawMessage
	for _, text := range f.write(data) {
		out = append(out, json.RawMessage(text))
	}
	return out, out != nil
}

// textForm is of a JSON string.
func textForm(otherwise []byte, read func(string) []byte, write func([]byte) (string, bool)) lanForm {
	return lanForm{otherwise, func(values []json.RawMessage) ([]byte, bool) {
		var text string
		if json.Unmarshal(values[0], &text) != nil {
			return nil, false
		}
		if text == "" {
			return make([]byte, len(otherwise)), true
		}
		data := read(text)
		return data, data != nil
	}, func(data []byte) []string {
		text, ok := write(data)
		if !ok {
			return nil
		}
		return []string{strconv.Quote(text)}
	}}
}

// numberForm is of a whole number from 0 to most.
func numberForm(otherwise, most uint8) lanForm {
	return lanForm{[]byte{otherwise}, func(values []json.RawMessage) ([]byte, bool) {
		var n uint8
		if json.Unmarshal(values[0], &n) != nil || n > most {
			return nil, false
		}
		return []byte{n}, true
	}, func(data []byte) []string {
		if data[0] > most {
			return nil
		}
		return []string{strconv.Itoa(int(data[0]))}
	}}
}

func ipv4Of(text string) []byte {
	a, err := netip.ParseAddr(text)
	if err != nil || !a.Is4() {
		return nil
	}
	return a.AsSlice()
}

func hardwareOf(text string) []byte {
	a, err := net.ParseMAC(text)
	if err != nil || len(a) != 6 {
		return nil
	}
	return a
}

// sources are DMTF's words for where an address comes from, the first of each number the one that a Set writes. No word is for
// the host's software (3), and which one another protocol (4) is a Set does not say.
var sources = []struct {
	number byte
	word   string
}{{1, "Static"}, {LANSourceDHCP, "DHCP"}, {4, "BOOTP"}, {4, "IPv4LinkLocal"}}

func sourceOf(text string) []byte {
	for _, s := range sources {
		if s.word == text {
			return []byte{s.number}
		}
	}
	return nil
}

func sourceWord(data []byte) (string, bool) {
	if data[0] > LANSourceDHCP {
		return "", false
	}
	return sources[max(data[0], 1)-1].word, true
}

// reservedHeader are the reserved bits of the IPv4 header's parameters.
func reservedHeader(data []byte) bool { return data[1]&0x1f != 0 || data[2]&1 != 0 }

func headerOf(text string) []byte {
	data, err := hex.DecodeString(text)
	if err != nil || len(data) != 3 || reservedHeader(data) {
		return nil
	}
	return data
}

func headerText(data []byte) (string, bool) { return hex.EncodeToString(data), !reservedHeader(data) }

// printable says whether text is of ASCII that shows.
func printable(text string) bool {
	return !strings.ContainsFunc(text, func(r rune) bool { return r < ' ' || r > '~' })
}

func communityOf(text string) []byte {
	if len(text) > communitySize || !printable(text) {
		return nil
	}
	return append([]byte(text), make([]byte, communitySize-len(text))...)
}

func communityText(data []byte) (string, bool) {
	text := string(bytes.TrimRight(data, "\x00"))
	return text, printable(text)
}

func readVLAN(values []json.RawMessage) ([]byte, bool) {
	var id uint16
	var on bool
	if json.Unmarshal(values[0], &id) != nil || json.Unmarshal(values[1], &on) != nil || id > lastVLAN {
		return nil, false
	}
	data := []byte{byte(id & 0xff), byte(id >> 8)}
	if on {
		data[1] |= vlanOn
	}
	return data, true
}

func writeVLAN(data []byte) []string {
	id, on := int(data[0])|int(data[1]&0x0f)<<8, data[1]&vlanOn != 0
	if data[1]&0x70 != 0 || id > lastVLAN || on && id == 0 {
		return nil
	}
	return []string{strconv.Itoa(id), strconv.FormatBool(on)}
}
