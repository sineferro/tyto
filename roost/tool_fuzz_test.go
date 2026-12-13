// SPDX-License-Identifier: BSD-3-Clause

package roost_test

import (
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/roost"
)

var (
	fuzzEnvName = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,63}$`)
	fuzzBraces  = regexp.MustCompile(`\{[^{}]*\}`)
	fuzzSum     = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// FuzzTool reads whatever it is given: a tool is read or refused in a word of the fixed vocabulary, which no input can
// change; one that is read is read again, and holds the rules of a tool written apart from the code that checks them.
func FuzzTool(f *testing.F) {
	f.Add([]byte(tlFull))
	words := map[string]bool{}
	for _, c := range tlRefusals {
		f.Add([]byte(c.body))
		words[c.why] = true
	}
	for _, c := range tlAccepted {
		f.Add([]byte(c.body))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		tool, err := roost.ReadTool(data)
		switch {
		case err == nil:
			if _, again := roost.ReadTool(data); again != nil {
				t.Fatalf("read once, refused again: %v", again)
			}
			holds(t, tool)
		case strings.HasPrefix(err.Error(), tlBad):
			if !words[err.Error()] {
				t.Fatalf("a refusal outside the vocabulary: %q", err)
			}
		case !slices.Contains(machineSaid[:len(machineSaid)-1], err.Error()):
			t.Fatalf("a refusal outside the vocabulary: %q", err)
		}
	})
}

// holds fails the test unless the tool read is within the rules of a tool.
func holds(t *testing.T, tool *roost.Tool) {
	t.Helper()
	if (tool.Build == nil) == (tool.Prebuilt == nil) || tool.Output != "json" && tool.Output != "text" {
		t.Fatalf("a tool of more or fewer than one way to find it, or of an output outside the words: %+v", tool)
	}
	var texts []string
	if b := tool.Build; b != nil {
		if len(b.Steps) < 1 || len(b.Steps) > 16 || b.Limit() <= 0 || b.Limit() > time.Hour ||
			b.Exe == "" || path.IsAbs(b.Exe) || path.Clean(b.Exe) != b.Exe || b.Exe == "." || strings.HasPrefix(b.Exe, "../") {
			t.Fatalf("a build outside its rules: %+v", b)
		}
		for _, s := range b.Steps {
			if len(s) < 1 || len(s) > 64 || s[0] == "" {
				t.Fatalf("a build step outside its rules: %q", s)
			}
			texts = append(texts, s...)
			for _, a := range s {
				for _, p := range fuzzBraces.FindAllString(a, -1) {
					if p != "{install}" && p != "{src}" {
						t.Fatalf("a build step holds %s", p)
					}
				}
			}
		}
	}
	if p := tool.Prebuilt; p != nil {
		if !path.IsAbs(p.Path) || path.Clean(p.Path) != p.Path || p.Path == "/" || !fuzzSum.MatchString(p.SHA256) ||
			strings.ContainsAny(p.Path, "{}") {
			t.Fatalf("a prebuilt tool outside its rules: %+v", p)
		}
	}
	r := tool.Run
	if len(r.Argv) < 1 || len(r.Argv) > 64 || r.Limit() <= 0 || r.Limit() > 15*time.Minute || len(r.Auth) < 1 ||
		len(r.Auth) > 3 || len(r.Env) > 32 {
		t.Fatalf("a run outside its rules: %+v", r)
	}
	for _, p := range []string{"{args}", "{auth}", "{data}"} {
		whole, all := 0, 0
		for _, a := range r.Argv {
			all += strings.Count(a, p)
			if a == p {
				whole++
			}
		}
		if whole != all || whole > 1 || p != "{data}" && whole != 1 {
			t.Fatalf("an argv that holds %s other than whole and once: %q", p, r.Argv)
		}
	}
	texts = append(texts, r.Argv...)
	for word, frag := range r.Auth {
		if word != "basic" && word != "session" && word != "token" || len(frag) > 16 {
			t.Fatalf("an auth outside its rules: %s %q", word, frag)
		}
		texts = append(texts, frag...)
		for _, a := range frag {
			for _, p := range fuzzBraces.FindAllString(a, -1) {
				if want := map[bool]string{false: "{login-file}", true: "{token-file}"}[word == "token"]; p != want {
					t.Fatalf("an auth of %s holds %s", word, p)
				}
			}
		}
	}
	for name, v := range r.Env {
		if !fuzzEnvName.MatchString(name) || len(v) > 1024 {
			t.Fatalf("an env outside its rules: %q", name)
		}
		texts = append(texts, v)
		for _, p := range fuzzBraces.FindAllString(v, -1) {
			if p != "{addr}" && p != "{url}" && p != "{install}" || p == "{install}" && tool.Build == nil {
				t.Fatalf("an env value holds %s", p)
			}
		}
	}
	for _, a := range r.Argv {
		for _, p := range fuzzBraces.FindAllString(a, -1) {
			if !slices.Contains([]string{"{args}", "{auth}", "{data}", "{addr}", "{url}", "{install}"}, p) {
				t.Fatalf("an argv holds %s", p)
			}
			if tool.Build == nil && p == "{install}" {
				t.Fatalf("an argv of a tool that is not built holds {install}")
			}
		}
	}
	for _, s := range texts {
		if len(s) > 1024 || strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r == 0x7f }) {
			t.Fatalf("a text outside its rules: %q", s)
		}
		if rest := fuzzBraces.ReplaceAllString(s, ""); strings.ContainsAny(rest, "{}") {
			t.Fatalf("a brace that is no placeholder: %q", s)
		}
	}
}
