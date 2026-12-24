// SPDX-License-Identifier: BSD-3-Clause

package command

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/sineferro/roost/format/roostdir"
	"github.com/sineferro/tyto/internal/provenance"
)

// provenanceOf is the line roost check gives first on a roost that passes: the roost at dir's digest, and the revision
// label after it where one is given.
func provenanceOf(t *testing.T, dir, revision string) string {
	t.Helper()
	r, err := roostdir.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	d, err := r.Digest()
	if err != nil {
		t.Fatal(err)
	}
	return provenance.Line(d, revision) + "\n"
}

// digestLine is roost check's first line on a roost that passes, with no revision label.
var digestLine = regexp.MustCompile(`^roost sha256:[0-9a-f]{64}\n`)

// afterDigest is what roost check printed after its first line, and whether that line names the roost's digest alone.
func afterDigest(stdout string) (string, bool) {
	at := digestLine.FindStringIndex(stdout)
	if at == nil {
		return "", false
	}
	return stdout[at[1]:], true
}

func TestRoostProvenance(t *testing.T) {
	checked := func(environ []string, args ...string) (code int, stdout, stderr string) {
		var out, errs bytes.Buffer
		code = Run(t.Context(), append([]string{"roost", "check"}, args...), environ, strings.NewReader(""), &out, &errs)
		return code, out.String(), errs.String()
	}
	t.Run("T-ROOST-068", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "r")
		if err := roostdir.Init(dir); err != nil {
			t.Fatal(err)
		}
		// A git that would leave its mark first on the path: tyto runs none.
		trap := t.TempDir()
		mark := filepath.Join(trap, "ran")
		if err := os.WriteFile(filepath.Join(trap, "git"), []byte("#!/bin/sh\ntouch '"+mark+"'\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		path := "PATH=" + trap + string(os.PathListSeparator) + os.Getenv("PATH")
		bare := regexp.MustCompile(`^roost sha256:[0-9a-f]{64}\n$`)
		code, first, stderr := checked([]string{path}, dir)
		if code != 0 || !bare.MatchString(first) || first != provenanceOf(t, dir, "") || stderr != "" {
			t.Fatalf("exit %d, stdout %q, stderr %q; want 0 and the digest alone", code, first, stderr)
		}
		for _, c := range []struct {
			name    string
			environ []string
			args    []string
			want    string
		}{
			{"by flag", nil, []string{"--roost-revision", "v1.2-3-gabc"}, "v1.2-3-gabc"},
			{"by the environment", []string{"TYTO_ROOST_REVISION=main@4f2e"}, nil, "main@4f2e"},
			{"the flag over the environment", []string{"TYTO_ROOST_REVISION=env"}, []string{"--roost-revision=flag"}, "flag"},
			{"empty, as none", []string{"TYTO_ROOST_REVISION="}, nil, ""},
			{"at its longest", nil, []string{"--roost-revision", strings.Repeat("a", 128)}, strings.Repeat("a", 128)},
		} {
			t.Run(c.name, func(t *testing.T) {
				code, stdout, stderr := checked(append([]string{path}, c.environ...), append(c.args, dir)...)
				if want := provenanceOf(t, dir, c.want); code != 0 || stdout != want || stderr != "" {
					t.Errorf("exit %d, stdout %q, stderr %q; want 0 and %q", code, stdout, stderr, want)
				}
			})
		}
		t.Run("an edit between runs moves the digest", func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(dir, "families", "a.yaml"),
				[]byte("apiVersion: roost/v1\nkind: Family\nbaseline: dmtf\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			code, stdout, _ := checked([]string{path}, dir)
			if code != 0 || !bare.MatchString(stdout) || stdout == first {
				t.Errorf("exit %d, stdout %q; want 0 and a digest other than %q", code, stdout, first)
			}
		})
		for _, label := range []string{"HUNTER2 two", "HUNTER2\n", "HUNTER2\u00e9", strings.Repeat("HUNTER2", 19)} {
			code, stdout, stderr := checked(nil, "--roost-revision", label, dir)
			const want = "tyto roost check: --roost-revision is at most 128 bytes of printable ASCII, with no space\n"
			if code != 2 || stdout != "" || stderr != want {
				t.Errorf("label %q: exit %d, stdout %q, stderr %q; want 2 and %q", label, code, stdout, stderr, want)
			}
		}
		if _, err := os.Stat(mark); err == nil {
			t.Error("roost check ran the git first on its path")
		}
	})
}
