// SPDX-License-Identifier: BSD-3-Clause

package command

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"

	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/serve"
)

func TestServe(t *testing.T) {
	t.Run("serve prints its help with every flag but the tokens, which are the environment's alone, exit 0", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := Main([]string{"serve", "-h"}, &stdout, &stderr)
		help := stdout.String()
		if code != 0 || stderr.Len() != 0 || !strings.Contains(help, "\n  tyto serve [flags]\n") ||
			!strings.Contains(help, "--replay string ") || !strings.Contains(help, `--count count `) ||
			!strings.Contains(help, "TYTO_ADMIN_TOKEN") || strings.Contains(help, "--admin-token ") ||
			!strings.Contains(help, "TYTO_ADMIN_READ_TOKEN") || strings.Contains(help, "--admin-read-token ") {
			t.Errorf("serve -h: exit %d, stdout %q, stderr %q; want 0 and the help", code, help, stderr.String())
		}
	})
	t.Run("a flag the parser refuses is told without a value, exit 2", func(t *testing.T) {
		const value, malformed = "HUNTER2", "a flag or an argument is unknown or malformed"
		for _, c := range []struct {
			args []string
			why  string
		}{{[]string{"serve", "--" + value}, malformed}, {[]string{"serve", "-" + value}, malformed},
			{[]string{"serve", "--admin-token", value}, "unknown flag --admin-token"},
			{[]string{"serve", "--replay"}, malformed}} {
			var stdout, stderr bytes.Buffer
			want := "tyto serve: " + c.why + ": see tyto serve --help\n"
			if code := Main(c.args, &stdout, &stderr); code != 2 || stdout.Len() != 0 || stderr.String() != want {
				t.Errorf("%q: exit %d, stdout %q, stderr %q; want 2 and %q", c.args, code, stdout.String(), stderr.String(), want)
			}
		}
	})
}

func TestServeHelpNamesDirectories(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := Main([]string{"serve", "-h"}, &stdout, &stderr); code != 0 {
		t.Fatalf("serve -h: exit %d", code)
	}
	help := stdout.String()
	if !strings.Contains(help, "capture directory") {
		t.Error("the help does not name a capture directory")
	}
	for _, gone := range []string{"mockup", "raw dump"} {
		if strings.Contains(strings.ToLower(help), gone) {
			t.Errorf("the help still names a %s", gone)
		}
	}
}

// The prose of serve's help names only flags serve has, so a flag removed cannot linger in it, and it says how a capture
// is modelled on a platform tree.
func TestServeHelpNamesItsFlags(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := Main([]string{"serve", "-h"}, &stdout, &stderr); code != 0 {
		t.Fatalf("serve -h: exit %d", code)
	}
	prose, _, _ := strings.Cut(stdout.String(), "\nUsage:")
	for _, named := range regexp.MustCompile(`--([a-z][a-z-]*)`).FindAllStringSubmatch(prose, -1) {
		if !strings.Contains(serveFlagNames(), " "+named[1]+" ") {
			t.Errorf("the help names --%s, which serve has no flag for", named[1])
		}
	}
	if !strings.Contains(prose, "--platform") {
		t.Error("the help does not say how --platform models the capture")
	}
}

// serveFlagNames are serve's flag names, each between spaces.
func serveFlagNames() string {
	names := " help "
	for _, f := range serve.Flags {
		names += f.Name + " "
	}
	return names
}

// A list of the operator's routes written by hand drifts from the ones registered, so the help lists none and every
// route it does name is one the operator document holds.
func TestServeHelpNamesRegisteredRoutes(t *testing.T) {
	raw, err := os.ReadFile("../../docs/reference/operator-api.json")
	testkit.Must(t, err)
	var doc struct{ Paths map[string]any }
	testkit.Must(t, json.Unmarshal(raw, &doc))
	const listing = "/admin/v1/openapi.json"
	if !strings.Contains(serveLong, "GET "+listing+" lists every route") {
		t.Errorf("serve's help does not say where every route is listed")
	}
	for _, path := range regexp.MustCompile(`/admin/v1/[a-z./-]*[a-z/]`).FindAllString(serveLong, -1) {
		found := path == listing
		for registered := range doc.Paths {
			found = found || registered == path || strings.HasSuffix(path, "/") && strings.HasPrefix(registered, path)
		}
		if !found {
			t.Errorf("serve's help names %s, which is no route", path)
		}
	}
	if strings.Contains(serveLong, "button-hold") {
		t.Errorf("serve's help lists machine acts by hand")
	}
}

func TestServeConfigFileRead(t *testing.T) {
	const words = "--config names no regular file of at most 1 MiB that can be read"
	dir := t.TempDir()
	pipe := filepath.Join(dir, "pipe")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	toPipe := filepath.Join(dir, "to-pipe")
	if err := os.Symlink(pipe, toPipe); err != nil {
		t.Fatal(err)
	}
	regular := filepath.Join(dir, "regular.yaml")
	if err := os.WriteFile(regular, []byte("replay: /x\nfamily: bogus\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for kind, path := range map[string]string{"a FIFO": pipe, "a symlink to a FIFO": toPipe, "a directory": dir} {
		t.Run("serve refuses "+kind, func(t *testing.T) {
			code, stderr := runWith(t, nil, "serve", "--config", path)
			if code != 2 || !strings.Contains(stderr, words) || strings.Contains(stderr, path) {
				t.Errorf("exit %d, stderr %q; want 2 and the fixed words", code, stderr)
			}
		})
	}
	t.Run("serve reads a regular file", func(t *testing.T) {
		const read = "--family names no family this build has profiles for"
		if code, stderr := runWith(t, nil, "serve", "--config", regular); code != 2 || !strings.Contains(stderr, read) ||
			strings.Contains(stderr, words) {
			t.Errorf("exit %d, stderr %q; want 2 in the words %q of the file read", code, stderr, read)
		}
	})
}
