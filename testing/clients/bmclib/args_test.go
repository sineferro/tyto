// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"reflect"
	"strings"
	"testing"
)

// base is the arguments every call carries.
var base = []string{"-login", "/tmp/login.json", "-addr", "127.0.0.1:8443", "-auth", "basic"}

// at is a read of the power at address, which is how the other arguments are as they should be.
func at(address string) []string {
	return []string{"-login", "l", "-addr", address, "-auth", "basic", "power", "get"}
}

func with(args ...string) []string { return append(append([]string{}, base...), args...) }

var accepted = []struct {
	name string
	args []string
	want request
}{
	{"a read of the power", with("power", "get"), request{verb: []string{"power", "get"}}},
	{"a power state", with("power", "set", "on"), request{verb: []string{"power", "set", "on"}}},
	{"a boot device", with("boot", "set", "pxe"), request{verb: []string{"boot", "set", "pxe"}}},
	{"a persistent boot device", with("boot", "set", "hdd", "persistent"),
		request{verb: []string{"boot", "set", "hdd", "persistent"}}},
	{"a persistent boot device in EFI", with("boot", "set", "hdd", "persistent", "efi"),
		request{verb: []string{"boot", "set", "hdd", "persistent", "efi"}}},
	{"an ejection", with("media", "set", "CD"), request{verb: []string{"media", "set", "CD"}}},
	{"an insertion", with("-d", `{"url":"http://images.example/a.iso"}`, "media", "set", "CD"),
		request{verb: []string{"media", "set", "CD"}, url: "http://images.example/a.iso"}},
	{"a read of the power of a system by name", with("-d", `{"system":"Computer System"}`, "power", "get"),
		request{verb: []string{"power", "get"}, system: "Computer System"}},
	{"an insertion for a system by name", with("-d", `{"url":"http://a/b","system":"S"}`, "media", "set", "CD"),
		request{verb: []string{"media", "set", "CD"}, url: "http://a/b", system: "S"}},
}

var refused = []struct {
	name string
	args []string
}{
	{"no arguments", nil},
	{"no call", base},
	{"an unknown call", with("power", "toggle")},
	{"an unknown object", with("fan", "get")},
	{"a read of the power with an operand", with("power", "get", "on")},
	{"a power state with none", with("power", "set")},
	{"a power state with two", with("power", "set", "on", "off")},
	{"an operand that leads with a dash", with("power", "set", "-on")},
	{"an operand that is a path", with("boot", "set", "/etc/passwd")},
	{"an operand that is empty", with("power", "set", "")},
	{"an operand that is too long", with("power", "set", strings.Repeat("a", 65))},
	{"a boot word twice", with("boot", "set", "hdd", "efi", "efi")},
	{"a boot word that is none", with("boot", "set", "hdd", "always")},
	{"a boot device after its words", with("boot", "set", "persistent", "hdd", "efi", "x")},
	{"no login", []string{"-addr", "127.0.0.1:1", "-auth", "basic", "power", "get"}},
	{"no address", []string{"-login", "l", "-auth", "basic", "power", "get"}},
	{"an address with no port", at("127.0.0.1")},
	{"an address with a port out of range", at("127.0.0.1:70000")},
	{"an address with a port that is no number", at("127.0.0.1:https")},
	{"an authentication that is none", []string{"-login", "l", "-addr", "127.0.0.1:1", "-auth", "token", "power", "get"}},
	{"no authentication", []string{"-login", "l", "-addr", "127.0.0.1:1", "power", "get"}},
	{"another option", with("-x", "power", "get")},
	{"an option after the call", with("power", "get", "-login", "x")},
	{"data on a call that takes none", with("-d", `{"url":"http://a/b"}`, "power", "get")},
	{"data that is no JSON", with("-d", "{", "media", "set", "CD")},
	{"data with a member it does not read", with("-d", `{"url":"http://a/b","x":1}`, "media", "set", "CD")},
	{"data with nothing in it", with("-d", `{}`, "media", "set", "CD")},
	{"data with a system name that is empty", with("-d", `{"system":""}`, "power", "get")},
	{"data with a system name that is no string", with("-d", `{"system":1}`, "power", "get")},
	{"data with a system name that is too long", with("-d", `{"system":"`+strings.Repeat("s", 2049)+`"}`, "power", "get")},
	{"data with a URL and a system name on a call that takes no URL", with("-d", `{"url":"http://a/b","system":"S"}`,
		"boot", "set", "pxe")},
	{"data with a URL that is no string", with("-d", `{"url":1}`, "media", "set", "CD")},
	{"data with a URL that is too long", with("-d", `{"url":"`+strings.Repeat("a", 2049)+`"}`, "media", "set", "CD")},
	{"data followed by more", with("-d", `{"url":"http://a/b"} {}`, "media", "set", "CD")},
}

func TestParse(t *testing.T) {
	for _, c := range accepted {
		t.Run(c.name, func(t *testing.T) {
			got, err := parse(c.args)
			c.want.login, c.want.addr, c.want.basic = "/tmp/login.json", "127.0.0.1:8443", true
			if err != nil || !reflect.DeepEqual(got, c.want) {
				t.Errorf("parse = %+v, %v; want %+v", got, err, c.want)
			}
		})
	}
	for _, c := range refused {
		t.Run(c.name, func(t *testing.T) {
			if got, err := parse(c.args); err == nil || !reflect.DeepEqual(got, request{}) {
				t.Errorf("parse = %+v, %v; want a refusal and nothing read", got, err)
			}
		})
	}
	t.Run("a session login is not basic", func(t *testing.T) {
		got, err := parse([]string{"-login", "l", "-addr", "127.0.0.1:1", "-auth", "session", "power", "get"})
		if err != nil || got.basic {
			t.Errorf("parse = %+v, %v", got, err)
		}
	})
}

// Whatever the arguments, a request that is read is one of the calls the driver makes, with operands that are words and
// an address with a port, and one that is refused reads nothing.
func FuzzParse(f *testing.F) {
	for _, c := range accepted {
		f.Add(strings.Join(c.args, "\x00"))
	}
	for _, c := range refused {
		f.Add(strings.Join(c.args, "\x00"))
	}
	f.Fuzz(func(t *testing.T, joined string) {
		req, err := parse(strings.Split(joined, "\x00"))
		if err != nil {
			if !reflect.DeepEqual(req, request{}) {
				t.Fatalf("a refused call read %+v", req)
			}
			return
		}
		if req.login == "" || !strings.Contains(req.addr, ":") || req.url != "" && req.verb[0] != "media" {
			t.Fatalf("%q read as %+v", joined, req)
		}
		for _, w := range req.verb {
			if !word.MatchString(w) {
				t.Fatalf("%q read the operand %q", joined, w)
			}
		}
		if !callKnown(req.verb) {
			t.Fatalf("%q read the call %q", joined, req.verb)
		}
	})
}

func callKnown(verb []string) bool {
	for _, g := range grammar {
		if g.fits(verb) {
			return true
		}
	}
	return false
}
