// SPDX-License-Identifier: BSD-3-Clause

package ipmi

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"
)

// wantCommunity is the data of a community string.
func wantCommunity(text string) []byte { return append([]byte(text), make([]byte, 18-len(text))...) }

func rawValues(texts []string) (out []json.RawMessage) {
	for _, t := range texts {
		out = append(out, json.RawMessage(t))
	}
	return out
}

// lanReads are values of a parameter, as JSON, with the data they are; nil for values that it cannot have.
var lanReads = []struct {
	name   string
	number uint8
	values []string
	data   []byte
}{
	{"an address", LANAddress, []string{`"192.0.2.17"`}, []byte{192, 0, 2, 17}},
	{"no address", LANAddress, []string{`null`}, make([]byte, 4)},
	{"an empty address", LANGateway, []string{`""`}, make([]byte, 4)},
	{"an address of IPv6", LANAddress, []string{`"2001:db8::1"`}, nil},
	{"one of IPv4 in IPv6", LANAddress, []string{`"::ffff:192.0.2.1"`}, nil},
	{"a name for an address", LANAddress, []string{`"gateway"`}, nil},
	{"a number for an address", LANAddress, []string{`17`}, nil},
	{"a mask", LANMask, []string{`"255.255.254.0"`}, []byte{255, 255, 254, 0}},
	{"a mask that no Set takes", LANMask, []string{`"255.0.255.0"`}, []byte{255, 0, 255, 0}},
	{"a fixed source", LANSource, []string{`"Static"`}, []byte{1}},
	{"a source of DHCP", LANSource, []string{`"DHCP"`}, []byte{2}},
	{"a source of BOOTP", LANSource, []string{`"BOOTP"`}, []byte{4}},
	{"a source of the link", LANSource, []string{`"IPv4LinkLocal"`}, []byte{4}},
	{"no source", LANSource, []string{`null`}, []byte{0}},
	{"a source there is not", LANSource, []string{`"static"`}, nil},
	{"a MAC", LANMAC, []string{`"02:00:5e:10:00:Fe"`}, []byte{2, 0, 0x5e, 0x10, 0, 0xfe}},
	{"a MAC with dashes", LANGatewayMAC, []string{`"02-00-5E-10-00-FE"`}, []byte{2, 0, 0x5e, 0x10, 0, 0xfe}},
	{"a longer MAC", LANMAC, []string{`"02:00:5e:10:00:00:00:01"`}, nil},
	{"a header", LANHeader, []string{`"404010"`}, []byte{0x40, 0x40, 0x10}},
	{"a short header", LANHeader, []string{`"4040"`}, nil},
	{"a header with a reserved flag", LANHeader, []string{`"405010"`}, nil},
	{"a header with a reserved bit of its service", LANHeader, []string{`"404011"`}, nil},
	{"a header of no digits", LANHeader, []string{`"40401g"`}, nil},
	{"ARP control", LANARPControl, []string{`3`}, []byte{3}},
	{"ARP control past its bits", LANARPControl, []string{`4`}, nil},
	{"an ARP interval", LANARPInterval, []string{`255`}, []byte{255}},
	{"an ARP interval past a byte", LANARPInterval, []string{`256`}, nil},
	{"an ARP interval below none", LANARPInterval, []string{`-1`}, nil},
	{"a broken ARP interval", LANARPInterval, []string{`1.5`}, nil},
	{"a community", LANCommunity, []string{`"made up"`}, wantCommunity("made up")},
	{"the longest community", LANCommunity, []string{`"abcdefghijklmnopqr"`}, wantCommunity("abcdefghijklmnopqr")},
	{"a longer community", LANCommunity, []string{`"abcdefghijklmnopqrs"`}, nil},
	{"a community past ASCII", LANCommunity, []string{`"caf\u00e9"`}, nil},
	{"a community with a control", LANCommunity, []string{`"a\tb"`}, nil},
	{"a VLAN", LANVLAN, []string{`1042`, `true`}, []byte{0x12, 0x84}},
	{"a VLAN turned off", LANVLAN, []string{`1042`, `false`}, []byte{0x12, 4}},
	{"no VLAN", LANVLAN, []string{`null`, `null`}, []byte{0, 0}},
	{"the last VLAN", LANVLAN, []string{`4094`, `true`}, []byte{0xfe, 0x8f}},
	{"a VLAN past the last", LANVLAN, []string{`4095`, `true`}, nil},
	{"a VLAN turned on by a text", LANVLAN, []string{`1`, `"true"`}, nil},
	{"a VLAN by a text", LANVLAN, []string{`"1"`, `true`}, nil},
	{"a VLAN of an id alone", LANVLAN, []string{`1`}, nil},
	{"an address of two values", LANAddress, []string{`null`, `null`}, nil},
	{"a priority", LANVLANPriority, []string{`7`}, []byte{7}},
	{"a priority past its bits", LANVLANPriority, []string{`8`}, nil},
	{"a parameter without a form", LANSuites, []string{`null`}, nil},
}

func TestReadLAN(t *testing.T) {
	t.Parallel()
	for _, c := range lanReads {
		got, ok := ReadLAN(c.number, rawValues(c.values)...)
		if !bytes.Equal(got, c.data) || ok != (c.data != nil) {
			t.Errorf("%s: % x, %v, want % x", c.name, got, ok, c.data)
		}
	}
}

// lanWrites are data that a Set gives of a parameter, with the values they are; nil for data that it does not take.
var lanWrites = []struct {
	name   string
	number uint8
	data   []byte
	values []string
}{
	{"an address", LANAddress, []byte{192, 0, 2, 17}, []string{`"192.0.2.17"`}},
	{"an address of zeros", LANGateway, make([]byte, 4), []string{`"0.0.0.0"`}},
	{"a short address", LANAddress, []byte{192, 0, 2}, nil},
	{"a mask", LANMask, []byte{255, 255, 254, 0}, []string{`"255.255.254.0"`}},
	{"a mask of every bit", LANMask, []byte{255, 255, 255, 255}, []string{`"255.255.255.255"`}},
	{"a mask with a gap", LANMask, []byte{255, 0, 255, 0}, nil},
	{"a mask of none", LANMask, make([]byte, 4), nil},
	{"a short mask", LANMask, []byte{255, 255, 255}, nil},
	{"a fixed source", LANSource, []byte{1}, []string{`"Static"`}},
	{"a source of DHCP", LANSource, []byte{2}, []string{`"DHCP"`}},
	{"an unspecified source, which is a fixed one", LANSource, []byte{0}, []string{`"Static"`}},
	{"a source of the host's software", LANSource, []byte{3}, nil},
	{"another source", LANSource, []byte{4}, nil},
	{"a source with a reserved bit", LANSource, []byte{0x11}, nil},
	{"a MAC", LANMAC, []byte{2, 0, 0x5e, 0x10, 0, 0xfe}, []string{`"02:00:5E:10:00:FE"`}},
	{"a header", LANHeader, []byte{0x40, 0x40, 0x10}, []string{`"404010"`}},
	{"a header with a reserved flag", LANHeader, []byte{0x40, 0x41, 0x10}, nil},
	{"ARP control", LANARPControl, []byte{2}, []string{`2`}},
	{"ARP control with a reserved bit", LANARPControl, []byte{4}, nil},
	{"an ARP interval", LANARPInterval, []byte{255}, []string{`255`}},
	{"a community", LANCommunity, wantCommunity(`a "b" <c> \`), []string{`"a \"b\" <c> \\"`}},
	{"an empty community", LANCommunity, make([]byte, 18), []string{`""`}},
	{"a community with a gap", LANCommunity, append([]byte("a\x00b"), make([]byte, 15)...), nil},
	{"a community past ASCII", LANCommunity, wantCommunity("\xe9"), nil},
	{"a VLAN", LANVLAN, []byte{0x12, 0x84}, []string{`1042`, `true`}},
	{"a VLAN turned off", LANVLAN, []byte{0x12, 4}, []string{`1042`, `false`}},
	{"no VLAN", LANVLAN, []byte{0, 0}, []string{`0`, `false`}},
	{"a VLAN of no id turned on", LANVLAN, []byte{0, 0x80}, nil},
	{"a VLAN past the last", LANVLAN, []byte{0xff, 0x8f}, nil},
	{"a VLAN with a reserved bit", LANVLAN, []byte{1, 0x90}, nil},
	{"a priority with a reserved bit", LANVLANPriority, []byte{8}, nil},
	{"a parameter without a form", LANSuites, []byte{0}, nil},
}

func TestWriteLAN(t *testing.T) {
	t.Parallel()
	for _, c := range lanWrites {
		got, ok := WriteLAN(c.number, c.data)
		if want := rawValues(c.values); ok != (want != nil) ||
			!slices.EqualFunc(got, want, func(a, b json.RawMessage) bool { return bytes.Equal(a, b) }) {
			t.Errorf("%s: %s, %v, want %s", c.name, got, ok, want)
		}
	}
}

func TestDefaultLAN(t *testing.T) {
	t.Parallel()
	want := map[uint8][]byte{LANAddress: make([]byte, 4), LANSource: {0}, LANMAC: make([]byte, 6), LANMask: make([]byte, 4),
		LANHeader: {0x40, 0x40, 0x10}, LANARPControl: {2}, LANARPInterval: {3}, LANGateway: make([]byte, 4),
		LANGatewayMAC: make([]byte, 6), LANBackupGateway: make([]byte, 4), LANBackupGatewayMAC: make([]byte, 6),
		LANCommunity: wantCommunity("public"), LANVLAN: {0, 0}, LANVLANPriority: {0}}
	for n := range uint8(255) {
		if got := DefaultLAN(n); !bytes.Equal(got, want[n]) {
			t.Errorf("parameter %d is % x, want % x", n, got, want[n])
		}
	}
}

// What a Set writes a Get gives back byte for byte, which a client waits for, but for the source that is fixed without saying so.
// No value has data of another size.
func FuzzLAN(f *testing.F) {
	for _, c := range lanWrites {
		f.Add(c.number, c.data, "null", "null")
	}
	for _, c := range lanReads {
		f.Add(c.number, c.data, c.values[0], c.values[len(c.values)-1])
	}
	f.Fuzz(func(t *testing.T, n uint8, data []byte, first, second string) {
		if values, ok := WriteLAN(n, data); ok {
			for _, v := range values {
				if !json.Valid(v) {
					t.Fatalf("parameter %d writes %q", n, v)
				}
			}
			if n == LANSource && data[0] == 0 {
				data = []byte{1}
			}
			if got, ok := ReadLAN(n, values...); !ok || !bytes.Equal(got, data) {
				t.Fatalf("parameter %d of % x reads % x, %v", n, data, got, ok)
			}
		}
		for _, values := range [][]string{{first}, {first, second}} {
			if got, ok := ReadLAN(n, rawValues(values)...); ok != (got != nil) || ok && len(got) != len(DefaultLAN(n)) {
				t.Fatalf("parameter %d of %q reads % x, %v", n, values, got, ok)
			}
		}
	})
}
