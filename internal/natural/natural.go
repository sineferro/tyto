// SPDX-License-Identifier: BSD-3-Clause

// Package natural orders names as a reader does who counts.
package natural

import (
	"cmp"
	"regexp"
	"strings"
)

var numbered = regexp.MustCompile(`^(.*?)([0-9]*)$`)

// Compare orders names by the number at their end, so that link10 comes after link9.
func Compare(a, b string) int {
	x, y := numbered.FindStringSubmatch(a), numbered.FindStringSubmatch(b)
	m, n := strings.TrimLeft(x[2], "0"), strings.TrimLeft(y[2], "0")
	return cmp.Or(cmp.Compare(x[1], y[1]), cmp.Compare(len(m), len(n)), cmp.Compare(m, n), cmp.Compare(a, b))
}
