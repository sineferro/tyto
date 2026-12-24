// SPDX-License-Identifier: BSD-3-Clause

package scan

import (
	"strings"
	"testing"
)

// runSpans are runs as base64Runs gives them to the cursor: letters, digits, +, = and /, left to right.
func runSpans(v string) [][2]int {
	in := func(c byte) bool { return alnum(c) || c == '+' || c == '=' || c == '/' }
	var out [][2]int
	for i := 0; i < len(v); i++ {
		if !in(v[i]) {
			continue
		}
		j := i
		for j < len(v) && in(v[j]) {
			j++
		}
		out = append(out, [2]int{i, j})
		i = j
	}
	return out
}

// pathBefore is the rule read the plain way, back from the run: path characters alone join it to a /redfish/v1/.
func pathBefore(v string, i, j int) bool {
	k := i
	for k > 0 && pathByte(v[k-1]) {
		k--
	}
	at := strings.Index(v[k:j], "/redfish/v1/")
	if at < 0 {
		return false
	}
	for _, c := range []byte(v[k+at : j]) {
		if !pathByte(c) {
			return false
		}
	}
	return true
}

// Which runs are a path's is read from the text once, however many runs it holds.
func TestRedfishPathsReadOnce(t *testing.T) {
	for _, v := range []string{strings.Repeat("a.", 1<<12), "/redfish/v1/" + strings.Repeat("a.", 1<<12),
		strings.Repeat("a.", 1<<12) + "/redfish/v1/x", strings.Repeat("a=.", 1<<12),
		strings.Repeat("/redfish/v1/a=.", 1<<10)} {
		p := newRedfishPaths(v)
		for _, r := range runSpans(v) {
			p.holds(r[0], r[1])
		}
		if p.read > 3*len(v) {
			t.Errorf("%.20q: %d bytes read of %d", v, p.read, len(v))
		}
	}
}

func FuzzRedfishPaths(f *testing.F) {
	for _, s := range []string{"", "a.b", "/redfish/v1/Systems/1", "see /redfish/v1/a.b c.d", "x.y/redfish/v1/",
		"/redfish/v1/a+b.c", "a+/redfish/v1/b.c", "/redfish/v1/a.+/redfish/v1/b=.c", "/redfish/v1/.redfish/v1/a",
		"+/redfish/v1.a", "/redfish/v1/a b/redfish/v1/c d", "a/redfish/v1/+.e"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, v string) {
		p := newRedfishPaths(v)
		for _, r := range runSpans(v) {
			if got, want := p.holds(r[0], r[1]), pathBefore(v, r[0], r[1]); got != want {
				t.Fatalf("%q run %v: held %v, want %v", v, r, got, want)
			}
		}
	})
}
