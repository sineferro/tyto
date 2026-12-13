// SPDX-License-Identifier: BSD-3-Clause

package clients_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/testing/clients"
)

// sep splits a fuzzed template into its elements, a byte no argument of a roost holds.
const sep = "\x1f"

func FuzzToolArgv(f *testing.F) {
	for _, s := range []struct {
		tpl, addr, arg, data string
		hasData              bool
	}{
		{"{args}\x1f{auth}\x1f--url\x1f{url}\x1f{data}", "h:1", "get", `{"a":1}`, true},
		{"{args}\x1f{auth}\x1f--host={addr}", "h:1", "--odd", "", false},
		{"{auth}\x1f{args}", "h:1", "{addr}", "", false},
		{"{addr}\x1f{data}", "-h:1", "x", "-1", true},
		{"{addr}/x\x1f--p={url}", "h:1", "{args}", "", false},
		{"{data}", "h:1", "x", `"-"`, true},
		{"--k=-{data}\x1f{args}\x1f{args}", "h:1", "", "1", true},
		{"{args", "h:1", "x", "", false},
		{"{user}\x1f{token}\x1f{install}x", "h:1", "x", "", false},
	} {
		f.Add(s.tpl, s.addr, s.arg, s.data, s.hasData)
	}
	f.Fuzz(func(t *testing.T, tpl, addr, arg, data string, hasData bool) {
		argv := strings.Split(tpl, sep)
		auth := []string{"--login-file", "/run/login.json"}
		var d *string
		if hasData {
			d = &data
		}
		out, err := clients.ExpandArgv(argv, []string{arg}, auth, d, addr, "/cache/install")
		again, err2 := clients.ExpandArgv(argv, []string{arg}, auth, d, addr, "/cache/install")
		if (err == nil) != (err2 == nil) || !slices.Equal(out, again) {
			t.Fatal("the expansion is not deterministic")
		}
		if err != nil {
			if out != nil {
				t.Fatal("a refused expansion returned arguments")
			}
			return
		}
		// every element not a whole splice expands to exactly one element, and none gains a leading dash
		var want int
		for _, e := range argv {
			switch e {
			case "{args}":
				want++
			case "{auth}":
				want += len(auth)
			case "{data}":
				if hasData {
					want++
				}
			default:
				want++
			}
		}
		if len(out) != want {
			t.Fatalf("%d elements from %q, want %d", len(out), argv, want)
		}
		i := 0
		for _, e := range argv {
			switch e {
			case "{args}":
				if out[i] != arg {
					t.Fatalf("an argument was changed: %q", out[i])
				}
				i++
			case "{auth}":
				if !slices.Equal(out[i:i+len(auth)], auth) {
					t.Fatalf("the authentication was changed: %q", out[i:i+len(auth)])
				}
				i += len(auth)
			case "{data}":
				if hasData {
					if out[i] != data || strings.HasPrefix(out[i], "-") {
						t.Fatalf("data came out as %q", out[i])
					}
					i++
				}
			default:
				if strings.HasPrefix(out[i], "-") && !strings.HasPrefix(e, "-") {
					t.Fatalf("%q gained a leading dash: %q", e, out[i])
				}
				i++
			}
		}
	})
}
