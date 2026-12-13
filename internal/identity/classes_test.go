// SPDX-License-Identifier: BSD-3-Clause

package identity_test

import (
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/identity"
)

// every is each class with what the table says of it, in the vocabulary's order.
var every = []struct {
	class                identity.Class
	floor                identity.Floor
	listsShort, carried  bool
	named, twinned       bool
	composite, multiline bool
	shapes               []string
	shadows              bool
}{
	{identity.Serial, identity.FloorShort, true, true, false, true, false, false, []string{identity.ShapeHex}, false},
	{identity.UUID, identity.FloorPlaceholder, false, true, false, false, false, false, []string{identity.ShapeUUID}, true},
	{identity.MAC, identity.FloorPlaceholder, false, true, false, false, false, false, []string{identity.ShapeMAC}, true},
	{identity.IP, identity.FloorPlaceholder, true, true, false, false, false, false,
		[]string{identity.ShapeIPv4, identity.ShapeIPv6}, true},
	{identity.Name, identity.FloorShort, true, true, true, false, false, false, nil, false},
	{identity.Account, identity.FloorShort, true, true, true, false, false, false, nil, false},
	{identity.Cert, identity.FloorShort, false, false, false, false, false, true, nil, false},
	{identity.Freetext, identity.FloorShort, false, false, false, false, true, false, nil, false},
	{identity.Timestamp, identity.FloorShort, false, false, false, false, false, false, nil, false},
	{identity.Session, identity.FloorShort, true, true, false, true, false, false, nil, false},
	{identity.Secret, identity.FloorNone, false, false, false, false, true, false, nil, false},
}

// Class names are format: they are written in rule files, reports, identity maps and machine files.
func TestClassNames(t *testing.T) {
	const want = "serial uuid mac ip name account cert freetext timestamp session secret"
	var got []string
	for _, c := range identity.Classes() {
		got = append(got, string(c))
	}
	if strings.Join(got, " ") != want {
		t.Errorf("the classes are %q, want %q", got, want)
	}
}

func TestClassTable(t *testing.T) {
	t.Run("a text from outside names a class or is refused; a class not in the table is refused everywhere", func(t *testing.T) {
		for _, c := range identity.Classes() {
			if got, err := identity.Parse(string(c)); err != nil || got != c {
				t.Errorf("Parse(%q) = %q, %v", c, got, err)
			}
		}
		for _, text := range []string{"", "bogus", "keep", "Serial", "serial ", "mac\x00"} {
			c := identity.Class(text)
			if _, err := identity.Parse(text); err == nil || c.Known() {
				t.Errorf("%q was taken for a class", text)
			}
			if _, err := identity.Notations(c, "x"); err == nil {
				t.Errorf("Notations(%q, x) gave no error", c)
			}
			for what, ask := range map[string]func(){
				"Floor": func() { c.Floor() }, "ListsShort": func() { c.ListsShort() }, "Carried": func() { c.Carried() },
				"Named": func() { c.Named() }, "Twinned": func() { c.Twinned() }, "Composite": func() { c.Composite() },
				"Multiline": func() { c.Multiline() }, "Shadows": func() { c.Shadows("hex") },
				"Admits": func() { c.Admits("x") }, "Canon": func() { c.Canon("x") }, "Spelling": func() { c.Spelling("x") },
				"Held": func() { c.Held("x") }, "Drawn": func() { c.Drawn("x") },
			} {
				func() {
					defer func() {
						if recover() == nil {
							t.Errorf("%s of the class %q gave an answer", what, text)
						}
					}()
					ask()
				}()
			}
		}
	})
	t.Run("each class says what it is", func(t *testing.T) {
		for _, e := range every {
			c := e.class
			if !c.Known() {
				t.Errorf("%s is not known", c)
			}
			if c.Floor() != e.floor || c.ListsShort() != e.listsShort || c.Carried() != e.carried || c.Named() != e.named ||
				c.Twinned() != e.twinned || c.Composite() != e.composite || c.Multiline() != e.multiline {
				t.Errorf("%s: floor %d short %v carried %v named %v twinned %v composite %v multiline %v", c, c.Floor(),
					c.ListsShort(), c.Carried(), c.Named(), c.Twinned(), c.Composite(), c.Multiline())
			}
			for _, m := range []string{identity.ShapeMAC, identity.ShapeIPv4, identity.ShapeIPv6, identity.ShapeUUID,
				identity.ShapeHex} {
				found := slices.Contains(e.shapes, m)
				if got, ok := identity.OfShape(m); found && (!ok || got != c) || !found && ok && got == c {
					t.Errorf("OfShape(%s) = %q, %v; %s finds it: %v", m, got, ok, c, found)
				}
				if c.Shadows(m) != (e.shadows && found) {
					t.Errorf("%s.Shadows(%s) = %v", c, m, c.Shadows(m))
				}
			}
		}
		if _, ok := identity.OfShape("base64"); ok {
			t.Error("a base64 run is of a class")
		}
	})
}

// The three keys differ on purpose: a map keys a name without its root dot and a serial as written; a replica's draw tells
// addresses apart as written, and holds them parsed.
func TestClassKeys(t *testing.T) {
	for _, c := range []struct {
		class                 identity.Class
		in                    string
		canon, spelling, held string
	}{
		{identity.MAC, "02:00:00:A1:B2:C3", "020000a1b2c3", "020000a1b2c3", "020000a1b2c3"},
		{identity.UUID, "5F1A6C3E-9B2D-4E7F-8A01-C2D3E4F5A6B7", "5f1a6c3e9b2d4e7f8a01c2d3e4f5a6b7",
			"5f1a6c3e9b2d4e7f8a01c2d3e4f5a6b7", "5f1a6c3e9b2d4e7f8a01c2d3e4f5a6b7"},
		{identity.Name, "Host.Example.", "host.example", "host.example.", "host.example."},
		{identity.Serial, "AbC.", "AbC.", "abc.", "abc."},
		{identity.IP, "2001:DB8:0:0:0:0:0:1", "2001:DB8:0:0:0:0:0:1", "2001:DB8:0:0:0:0:0:1", "2001:db8::1"},
		{identity.IP, "not an address", "not an address", "not an address", "not an address"},
		{identity.Account, "Root", "Root", "root", "root"},
	} {
		if got := c.class.Canon(c.in); got != c.canon {
			t.Errorf("%s.Canon(%q) = %q, want %q", c.class, c.in, got, c.canon)
		}
		if got := c.class.Spelling(c.in); got != c.spelling {
			t.Errorf("%s.Spelling(%q) = %q, want %q", c.class, c.in, got, c.spelling)
		}
		if got := c.class.Held(c.in); got != [2]string{string(c.class), c.held} {
			t.Errorf("%s.Held(%q) = %q, want %q", c.class, c.in, got, c.held)
		}
	}
}

func TestClassAdmits(t *testing.T) {
	for _, c := range []struct {
		class identity.Class
		in    string
		want  bool
	}{
		{identity.MAC, "02:00:00:A1:B2:C3", true}, {identity.MAC, "02:00:00:A1:B2", false},
		{identity.MAC, "5f1a6c3e-9b2d-4e7f-8a01-c2d3e4f5a6b7", false},
		{identity.UUID, "5f1a6c3e-9b2d-4e7f-8a01-c2d3e4f5a6b7", true}, {identity.UUID, "02:00:00:A1:B2:C3", false},
		{identity.IP, "203.0.113.17", true}, {identity.IP, "2001:db8::1/64", true}, {identity.IP, "127.0.0.1", false},
		{identity.IP, "255.255.255.0", false}, {identity.IP, "host.example", false}, {identity.IP, "fe80::1%eth0", false},
		{identity.Serial, "anything at all", true}, {identity.Name, "", true}, {identity.Secret, "x", true},
	} {
		if got := c.class.Admits(c.in); got != c.want {
			t.Errorf("%s.Admits(%q) = %v, want %v", c.class, c.in, got, c.want)
		}
	}
}

// What a draw writes, its class's Drawn recognises, and an original it does not.
func TestClassDrawn(t *testing.T) {
	mac := identity.Original{Class: identity.MAC, Value: "12:44:6A:3B:04:11"}
	uuid := identity.Original{Class: identity.UUID, Value: "5f1a6c3e-9b2d-4e7f-8a01-c2d3e4f5a6b7"}
	hexRun := identity.Original{Class: identity.Serial, Value: "0123456789abcdef0123456789abcdef", Shaped: true}
	name := identity.Original{Class: identity.Name, Value: "host.example"}
	user := identity.Original{Class: identity.Name, Value: "who@host.example"}
	domain := identity.Original{Class: identity.Name, Value: "host.example", Domain: true}
	addr4 := identity.Original{Class: identity.IP, Value: "10.1.2.3"}
	addr6 := identity.Original{Class: identity.IP, Value: "fe80::1ec1:deff:fe6f:1e24"}
	all := []identity.Original{mac, uuid, hexRun, name, user, domain, addr4, addr6}
	got := plain(t, all...)
	for i, o := range all {
		if !o.Class.Drawn(got[i]) {
			t.Errorf("%s %q drew %q, which %s.Drawn does not recognise", o.Class, o.Value, got[i], o.Class)
		}
		if o.Class.Drawn(o.Value) {
			t.Errorf("%s.Drawn recognises the original %q", o.Class, o.Value)
		}
	}
	for _, c := range []struct {
		class identity.Class
		in    string
		want  bool
	}{
		{identity.MAC, "12:44:6a:5a:04:11", true}, {identity.MAC, "12:44:6a:5b:04:11", false}, {identity.MAC, "5a", false},
		{identity.UUID, "5A5A5A5A-0000-4000-8000-000000000000", true},
		{identity.UUID, "5a5a5a5b-0000-4000-8000-000000000000", false},
		{identity.Serial, "5A5a5A5aff", true}, {identity.Serial, "5a5a5a", false}, {identity.Serial, "5a5a5a5bff", false},
		{identity.Name, "host-0123abcd", true}, {identity.Name, "host-0123abcd.dom-0123abcd.invalid.", true},
		{identity.Name, "user-0123abcd@dom-0123abcd.invalid", true}, {identity.Name, "host-0123ABCD", false},
		{identity.Name, "user-0123abcd@host.example", false}, {identity.Name, "x-host-0123abcd", false},
		{identity.IP, "192.0.2.9", true}, {identity.IP, "198.51.100.9", true}, {identity.IP, "198.51.101.9", false},
		{identity.IP, "2001:db8:7fff::1", true}, {identity.IP, "2001:db8:8000::1", false},
		{identity.IP, "not an address", false},
		{identity.Account, "user-0123abcd", false}, {identity.Secret, "5a5a5a5a", false},
	} {
		if got := c.class.Drawn(c.in); got != c.want {
			t.Errorf("%s.Drawn(%q) = %v, want %v", c.class, c.in, got, c.want)
		}
	}
}

// The networks pseudonym addresses are drawn from.
func TestDrawnAddr(t *testing.T) {
	for in, want := range map[string]bool{
		"192.0.2.1": true, "192.0.2.255": true, "198.51.100.0": true, "192.0.3.1": false, "198.51.101.1": false,
		"203.0.113.1": false, "10.0.0.1": false, "2001:db8::": true, "2001:db8:7fff:ffff::1": true, "2001:db8:8000::": false,
		"2001:db9::": false, "2001:db7:7fff::": false, "::1": false, "fe80::1": false,
	} {
		if got := identity.DrawnAddr(netip.MustParseAddr(in)); got != want {
			t.Errorf("DrawnAddr(%s) = %v, want %v", in, got, want)
		}
	}
}
