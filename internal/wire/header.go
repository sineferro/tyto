// SPDX-License-Identifier: BSD-3-Clause

package wire

import "strings"

// Get is the value of the first header of hs named name, matched without case, and whether hs has one. It is the
// answer where a header given twice is read as its first line; a caller that must refuse, join or count the lines
// asks for Values.
func Get(hs []Header, name string) (string, bool) {
	for _, h := range hs {
		if strings.EqualFold(h.Name, name) {
			return h.Value, true
		}
	}
	return "", false
}

// Values are the values of every header of hs named name, matched without case, in the order they were sent.
func Values(hs []Header, name string) []string {
	var out []string
	for _, h := range hs {
		if strings.EqualFold(h.Name, name) {
			out = append(out, h.Value)
		}
	}
	return out
}
