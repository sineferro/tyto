// SPDX-License-Identifier: BSD-3-Clause

package record

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var shimOption = regexp.MustCompile(`^-[A-Za-z0-9?]$`)

// The shim logs only words of its vocabulary, at most maxShimVerbs and nothing past a command that sets a value, and
// option names; never anything else an argument holds.
func FuzzShimLine(f *testing.F) {
	for _, args := range [][]string{
		{"-I", "lanplus", "-H", "h", "-U", "u", "-P", "p", "user", "set", "password", "2", "s"},
		{"-E", "sdr", "list"}, {"lan", "set", "1", "ipaddr", "192.0.2.5"}, {"-f", "pwfile", "chassis", "status"},
		{"-Hh", "-Pp", "-vv", "user", "set", "name", "3", "n"}, {"-X", "status", "chassis", "power", "on"},
		{"-H", "h", "--", "chassis", "power", "status"}, {"channel", "setkg", "plain", "k"}, {"exec", "file"},
		{"delloem", "lan", "set", "shared", "with", "failover", "all", "nics"}, {"chassis", "restart_cause"},
		{"-S", "c", "-O", "o", "-L", "ADMINISTRATOR", "-p", "623", "-o", "t", "-t", "0x20", "-m", "0x20", "mc", "info"},
		{"channel", "setkg", "plain", "password"}, {"exec", "dump"}, {"sel", "save", "list"}, {"-H", "list", "chassis"},
		{"-vH", "status", "sel", "list"},
	} {
		f.Add(strings.Join(args, "\x00"))
	}
	f.Fuzz(func(t *testing.T, joined string) {
		args := strings.Split(joined, "\x00")
		verbs, options := shimLine(args)
		again, opts := shimLine(args)
		if !slices.Equal(verbs, again) || !slices.Equal(options, opts) {
			t.Fatal("the same call logged two ways")
		}
		if len(verbs) > maxShimVerbs {
			t.Fatalf("%d words logged", len(verbs))
		}
		for i, v := range verbs {
			if !shimWords[v] {
				t.Fatalf("logged %q, not a word of the vocabulary", v)
			}
			if i < len(verbs)-1 && shimStops[strings.Join(verbs[:i+1], " ")] {
				t.Fatalf("logged %q past %q", verbs[i+1:], verbs[:i+1])
			}
		}
		for _, o := range options {
			if !shimOption.MatchString(o) {
				t.Fatalf("logged option %q", o)
			}
		}
		// A word given only as an option's value, never where a sub-command's word may stand, is never logged.
		values, words := map[string]bool{}, map[string]bool{}
		for i := 0; i < len(args); i++ {
			a := args[i]
			if a == "--" {
				for _, w := range args[i+1:] {
					words[w] = true
				}
				break
			}
			if len(a) > 1 && a[0] == '-' {
				// The first option that takes a value takes the rest of the argument, or the next when none is left.
				if j := strings.IndexFunc(a[1:], func(r rune) bool { return strings.ContainsRune(shimValued, r) }); j >= 0 &&
					j == len(a)-2 && i+1 < len(args) {
					values[args[i+1]] = true
					i++
				}
				continue
			}
			words[a] = true
		}
		for _, v := range verbs {
			if values[v] && !words[v] {
				t.Fatalf("logged %q, given only as an option's value", v)
			}
		}
		if _, err := json.Marshal(verbs); err != nil {
			t.Fatal(err)
		}
	})
}
