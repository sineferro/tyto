// SPDX-License-Identifier: BSD-3-Clause

package command

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sineferro/roost/testing/testkit"
)

var toolPaths = [][]string{{"serve"}, {"roost", "check"}}

func TestOneMalformedLine(t *testing.T) {
	for _, path := range toolPaths {
		name := "tyto " + strings.Join(path, " ")
		t.Run(name, func(t *testing.T) {
			want := name + ": a flag or an argument is unknown or malformed: see " + name + " --help\n"
			for _, bad := range []string{"--HUNTER2", "-HUNTER2", "--HUNTER2=HUNTER2"} {
				var stdout, stderr bytes.Buffer
				code := Main(append(path[:len(path):len(path)], bad), &stdout, &stderr)
				if code != 2 || stdout.Len() != 0 || stderr.String() != want {
					t.Errorf("%s: exit %d, stdout %q, stderr %q; want 2, nothing, %q", bad, code, stdout.String(),
						stderr.String(), want)
				}
			}
		})
	}
	t.Run("an argument to a command that takes none is the same refusal", func(t *testing.T) {
		var stderr bytes.Buffer
		code := Main([]string{"serve", "HUNTER2"}, &bytes.Buffer{}, &stderr)
		if want := "tyto serve: a flag or an argument is unknown or malformed: see tyto serve --help\n"; code != 2 ||
			stderr.String() != want {
			t.Errorf("exit %d, stderr %q; want 2 and %q", code, stderr.String(), want)
		}
	})
}

func TestExitBlocks(t *testing.T) {
	for _, verb := range []string{"serve", "roost"} {
		t.Run(verb, func(t *testing.T) {
			golden, err := os.ReadFile(filepath.Join("testdata", "exits-"+verb+".golden"))
			if err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			if code := Main([]string{verb, "--help"}, &stdout, &stderr); code != 0 {
				t.Fatalf("--help exited %d: %q", code, stderr.String())
			}
			if !strings.Contains(stdout.String(), strings.TrimSuffix(string(golden), "\n")+"\n") {
				t.Errorf("the help of tyto %s lacks its exit block:\n%s\nin\n%s", verb, golden, stdout.String())
			}
		})
	}
}

func TestRefusalsSayWhatIsMissing(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "conf")
	testkit.Must(t, os.WriteFile(conf, []byte("a: 1\n"), 0o600))
	for name, c := range map[string]struct {
		args []string
		want string
	}{
		"scaffold with nothing":   {[]string{"roost", "scaffold"}, "--capture and --platform are required"},
		"scaffold with a capture": {[]string{"roost", "scaffold", "--capture", "c"}, "--capture and --platform are required"},
		"serve with a bad file":   {[]string{"serve", "--config", conf}, "config file: line 1: an unknown key"},
		"probe past its bound": {[]string{"fw", "probe", "--machine", "m", "--image", "i", "--within", "2h"},
			"--within is above 0 and at most 30m"},
		"probe with no time": {[]string{"fw", "probe", "--machine", "m", "--image", "i", "--within", "0s"},
			"--within is above 0 and at most 30m"},
	} {
		t.Run(name, func(t *testing.T) {
			code, stderr := runWith(t, nil, c.args...)
			path := "tyto " + c.args[0]
			if len(c.args) > 1 && !strings.HasPrefix(c.args[1], "-") {
				path += " " + c.args[1]
			}
			if want := path + ": " + c.want + "\n"; code != 2 || stderr != want {
				t.Errorf("exit %d, stderr %q; want 2 and %q", code, stderr, want)
			}
		})
	}
}
