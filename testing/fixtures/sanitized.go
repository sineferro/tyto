// SPDX-License-Identifier: BSD-3-Clause

package fixtures

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/sanitize"
	"github.com/sineferro/tyto/testing/build"
)

// SanitizeKey is the key SanitizedTree sanitizes with: fixed, so a build's pseudonyms are the same every run.
var SanitizeKey = []byte("tyto-fixtures-sanitize-key-32by!")

// Sanitized is a capture directory as tyto capture sanitize leaves it, the marker taken off by the sanitizer.
type Sanitized struct {
	Dir      string
	Manifest Manifest // the build's, naming the values as planted, before the sanitizer replaced them
	// Pseudonyms maps each original the sanitizer replaced, of the classes its identity map carries, to what it
	// wrote; a planted value is found in the output as its pseudonym.
	Pseudonyms map[string]string
}

// SanitizedTree builds a machine's tree as BuildTree does, as a capture directory, and runs it through tyto capture
// sanitize's own entry with SanitizeKey, failing tb unless the run is clean. form is CaptureDir or CaptureDirPasses.
func SanitizedTree(tb testing.TB, form Form, t *build.Tree, o Tree) Sanitized {
	tb.Helper()
	in := builtIn(tb, form)
	m, err := BuildTree(in, form, t, o)
	if err != nil {
		tb.Fatal(err)
	}
	return sanitizeBuilt(tb, in, m)
}

// builtIn is a path under a new directory for the build of a capture directory form.
func builtIn(tb testing.TB, form Form) string {
	tb.Helper()
	if form != CaptureDir && form != CaptureDirPasses {
		tb.Fatalf("fixtures: form %d is no capture directory", form)
	}
	return filepath.Join(tb.TempDir(), "built")
}

// sanitizeBuilt runs tyto capture sanitize on the build in, which sits in a directory of the test's own.
func sanitizeBuilt(tb testing.TB, in string, m Manifest) Sanitized {
	tb.Helper()
	tmp := filepath.Dir(in)
	key := filepath.Join(tmp, "sanitize.key")
	if err := os.WriteFile(key, SanitizeKey, 0o600); err != nil {
		tb.Fatal(err)
	}
	out, maps := filepath.Join(tmp, "sanitized"), filepath.Join(tmp, "map")
	var stdout, stderr bytes.Buffer
	// No file is named and no environment is given, so no setting comes from the caller's.
	set := map[string]string{"in": in, "out": out, "key": key, "emit-map": maps,
		"report": filepath.Join(tmp, "report.json"), "rules": "", "map-in": ""}
	err := sanitize.Main(sanitize.Env{Stdout: &stdout, Stderr: &stderr}, set)
	if code := exit.Report(&stderr, "tyto capture sanitize", err); code != 0 {
		tb.Fatalf("fixtures: tyto capture sanitize exited %d on the build:\n%s%s", code, stdout.String(), stderr.String())
	}
	return Sanitized{Dir: out, Manifest: m, Pseudonyms: pseudonyms(tb, filepath.Join(maps, "identity-map.jsonl"))}
}

// pseudonyms reads the identity map the run emitted: a header line, then one original per line.
func pseudonyms(tb testing.TB, path string) map[string]string {
	tb.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		tb.Fatal(err)
	}
	out := map[string]string{}
	s := bufio.NewScanner(bytes.NewReader(data))
	s.Buffer(nil, len(data)+1)
	for first := true; s.Scan(); first = false {
		var l struct{ Original, Pseudonym string }
		if first || len(s.Bytes()) == 0 {
			continue
		}
		if err := json.Unmarshal(s.Bytes(), &l); err != nil || l.Original == "" {
			tb.Fatalf("fixtures: an identity map line that does not read: %v", err)
		}
		out[l.Original] = l.Pseudonym
	}
	if err := s.Err(); err != nil {
		tb.Fatal(err)
	}
	return out
}
