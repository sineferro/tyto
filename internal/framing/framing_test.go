// SPDX-License-Identifier: BSD-3-Clause

package framing

import (
	"bytes"
	"testing"
)

func TestMessage(t *testing.T) {
	for want, fields := range map[string][]string{
		"":                                nil,
		"0:":                              {""},
		"4:node1:211:machine:one":         {"node", "2", "machine:one"},
		"2:ab1:c":                         {"ab", "c"},
		"1:a2:bc":                         {"a", "bc"},
		"3:a\x00b2:\xc3\xa910:0123456789": {"a\x00b", "\u00e9", "0123456789"},
	} {
		if got := string(Message(fields...)); got != want {
			t.Errorf("Message(%q) = %q, want %q", fields, got, want)
		}
	}
}

func TestSeed(t *testing.T) {
	t.Parallel()
	want := Seed([]byte("a"), "b", "c")
	if !bytes.Equal(want, Seed([]byte("a"), "b", "c")) {
		t.Error("the same words of one seed name two seeds")
	}
	for name, got := range map[string][]byte{
		"another seed":            Seed([]byte("b"), "b", "c"),
		"other words":             Seed([]byte("a"), "b", "d"),
		"the words cut elsewhere": Seed([]byte("a"), "bc"),
	} {
		if bytes.Equal(got, want) {
			t.Errorf("%s: the same seed", name)
		}
	}
}
