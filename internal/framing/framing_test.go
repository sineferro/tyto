// SPDX-License-Identifier: BSD-3-Clause

package framing

import "testing"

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
