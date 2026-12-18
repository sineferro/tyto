// SPDX-License-Identifier: BSD-3-Clause

package roost_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/roost"
)

// FuzzScenario reads whatever it is given: a scenario is read or refused in a word of the fixed vocabulary, which no
// input can change, and one that is read is read again.
func FuzzScenario(f *testing.F) {
	f.Add([]byte(scFull))
	words := map[string]bool{}
	for _, c := range slices.Concat(scRefusals, scScheduleRefusals) {
		f.Add([]byte(c.body))
		words[unplaced(c.why)] = true
	}
	for _, c := range slices.Concat(scAccepted, scScheduleAccepted) {
		f.Add([]byte(c.body))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		s, err := roost.ReadScenario(data)
		switch {
		case err == nil:
			if s == nil {
				t.Fatal("a scenario read as none")
			}
			if _, again := roost.ReadScenario(data); again != nil {
				t.Fatalf("read once, refused again: %v", again)
			}
		case strings.HasPrefix(err.Error(), bad):
			if !words[unplaced(err.Error())] {
				t.Fatalf("a refusal outside the vocabulary: %q", err)
			}
		case !slices.Contains(machineSaid, err.Error()):
			t.Fatalf("a refusal outside the vocabulary: %q", err)
		}
	})
}

// FuzzPathOK holds PathOK to a reading of its rules written apart from its code: under /redfish, at most 2 KiB of
// printable ASCII, no empty segment but one at the end, no dot segment, fragment, backslash, broken escape or escaped
// separator or dot, and after the path at most one query, which is not empty and holds no second question mark. The two
// agree on every input, admitted or refused.
func FuzzPathOK(f *testing.F) {
	at := "/redfish/" + strings.Repeat("a", 2048-len("/redfish/"))
	for _, p := range []string{"/redfish", "/redfish/", "/redfish/v1/Systems/1", "/redfish/v1/Systems/1/", "/redfish//",
		"/redfish/v1//", "/redfish//x", "/redfish/v1/./", "/redfish/v1/%2e/", "/redfish/v1/a%2Fb", "/redfish/v1/x?y",
		"/redfish/v1/x?", "/redfish/v1/x/?y=1", "/redfish/v1/x?$select=a,b&$top=2&only",
		"/redfish/v1/x?a?b", "/redfish/v1/x?a#b", "/redfish/v1/x?a b", "/redfish/v1/x?\u00e9",
		"/redfish/v1/x?\x7f", "/redfish/v1/x?a=%zz", "/redfish/v1/../x?a=1",
		"/redfish/v1/x#y", "/redfish/\\", "/redfish/a\\b", "/redfish/v1/a%20b", "/redfish/v1/%zz/", "/redfish/v1/%",
		"/redfish/v1/a b", "/redfish/v1/\t/", "/redfish/v1/\x00", "/redfish/v1/\x7f", "/redfish/v1/\u00e9", "/", "",
		"/redfishx/", "/redfish/v1/../x/", at, at + "/", at[:len(at)-1] + "/"} {
		f.Add(p)
	}
	f.Fuzz(func(t *testing.T, p string) {
		path, query, asked := strings.Cut(p, "?")
		want := wantPath(path) && len(p) <= 2048
		for i := 0; asked && i < len(query); i++ {
			want = want && query[i] > ' ' && query[i] < 0x7f && query[i] != '#' && query[i] != '?'
		}
		if want = want && (!asked || query != ""); roost.PathOK(p) != want {
			t.Fatalf("PathOK(%q) = %v, want %v", p, !want, want)
		}
	})
}

// FuzzResourcePathOK holds a machine's path to the rules of a scenario's, bar the slash at the end it never takes.
func FuzzResourcePathOK(f *testing.F) {
	for _, p := range []string{"/redfish", "/redfish/", "/redfish/v1/Systems/1", "/redfish/v1/Systems/1/", "/redfish//",
		"/redfish/v1/./x", "/redfish/v1/%2e/x", "/redfish/v1/a%2Fb", "/redfish/v1/a%5cb", "/redfish/a\\b", "/redfish/v1/a%20b",
		"/redfish/v1/a b", "/redfish/v1/\u00e9", "/redfish/v1/x?y", "/redfish/v1/x#y", "/redfish/v1/%zz", "", "/"} {
		f.Add(p)
	}
	f.Fuzz(func(t *testing.T, p string) {
		if got, want := roost.ResourcePathOK(p), wantPath(p) && !strings.HasSuffix(p, "/"); got != want {
			t.Fatalf("ResourcePathOK(%q) = %v, want %v", p, got, want)
		}
	})
}

// FuzzDefectPathOK holds a defect's path to a machine's, with one query at most: not empty, and of printable ASCII
// with no fragment or second query, the whole within a path's length.
func FuzzDefectPathOK(f *testing.F) {
	for _, p := range []string{"/redfish/v1/Oem/Dup", "/redfish/v1/Oem/Dup/", "/redfish/v1/Oem/Dup?$skip=2",
		"/redfish/v1/Oem/Dup?", "/redfish/v1/Oem/Dup?a=1?b=2", "/redfish/v1/Oem/Dup?a#b", "/redfish/v1/Oem/Dup#/Name",
		"/redfish/v1/Oem/Dup?a b", "/redfish/v1/Oem/Dup?\u00e9", "/redfish/v1/Oem/Dup?\x7f", "/redfish/v1/./Dup?a=1",
		"/redfish/v1/Oem/Dup/?a=1", "?a=1", "", "/redfish/" + strings.Repeat("a", 2030) + "?" + strings.Repeat("b", 20)} {
		f.Add(p)
	}
	f.Fuzz(func(t *testing.T, p string) {
		path, query, asked := strings.Cut(p, "?")
		want := wantPath(path) && !strings.HasSuffix(path, "/") && len(p) <= 2048
		for i := 0; asked && i < len(query); i++ {
			want = want && query[i] > ' ' && query[i] < 0x7f && query[i] != '#' && query[i] != '?'
		}
		if want = want && (!asked || query != ""); roost.DefectPathOK(p) != want {
			t.Fatalf("DefectPathOK(%q) = %v, want %v", p, !want, want)
		}
	})
}

// wantPath is the rules of a scenario path read byte by byte.
func wantPath(p string) bool {
	if len(p) > 2048 {
		return false
	}
	for i := range len(p) {
		if c := p[i]; c <= ' ' || c >= 0x7f || c == '\\' || c == '?' || c == '#' {
			return false
		}
	}
	rest, ok := strings.CutPrefix(strings.TrimSuffix(p, "/"), "/redfish")
	if !ok || rest != "" && rest[0] != '/' {
		return false
	}
	if rest == "" {
		return true
	}
	for _, seg := range strings.Split(rest[1:], "/") {
		low := strings.ToLower(seg)
		if seg == "" || seg == "." || seg == ".." || strings.Contains(low, "%2f") || strings.Contains(low, "%5c") ||
			strings.Contains(low, "%2e") {
			return false
		}
		for i := range len(seg) {
			if seg[i] == '%' && (i+2 >= len(seg) || !isHex(seg[i+1]) || !isHex(seg[i+2])) {
				return false
			}
		}
	}
	return true
}

func isHex(c byte) bool { return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F' }
