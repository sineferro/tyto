// SPDX-License-Identifier: BSD-3-Clause

package redfish_test

import (
	"slices"
	"testing"

	"github.com/sineferro/tyto/internal/redfish"
)

func TestUnescape(t *testing.T) {
	for _, c := range []struct{ token, want string }{
		{"", ""},
		{"plain", "plain"},
		{"a~1b", "a/b"},
		{"a~0b", "a~b"},
		{"~01", "~1"},
		{"~10", "/0"},
		{"~0~1", "~/"},
		{"~", "~"},
		{"a~", "a~"},
		{"~2", "~2"},
	} {
		if got := redfish.Unescape(c.token); got != c.want {
			t.Errorf("Unescape(%q) = %q, want %q", c.token, got, c.want)
		}
	}
}

func TestEscape(t *testing.T) {
	for _, c := range []struct{ name, want string }{{"", ""}, {"plain", "plain"}, {"a/b~c", "a~1b~0c"}, {"~1", "~01"}} {
		if got := redfish.Escape(c.name); got != c.want {
			t.Errorf("Escape(%q) = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestUnescapeInvertsPointer(t *testing.T) {
	for _, tokens := range [][]string{{"a/b"}, {"~"}, {"~1", "/", "~0~"}, {""}} {
		p := redfish.Pointer(tokens...)
		got, ok := redfish.Tokens(p)
		if !ok || !slices.Equal(got, tokens) {
			t.Errorf("Tokens(Pointer(%q)) = %q, %v", tokens, got, ok)
		}
	}
}
