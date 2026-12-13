// SPDX-License-Identifier: BSD-3-Clause

package command

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestConfigFileRead(t *testing.T) {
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
	for _, c := range []struct {
		verb []string
		file string // a file the verb reads and refuses, in words only its reading shows
		read string
	}{
		{[]string{"capture", "--target", "https://127.0.0.1:1", "--label", "p"}, "auth: bogus\n",
			"--auth is session or basic"},
		{[]string{"capture", "sanitize"}, "keep-logs: maybe\n",
			"a setting or the settings file is not as required: see tyto capture sanitize --help"},
		{[]string{"record", "sanitize"}, "keep-logs: maybe\n",
			"a setting or the settings file is not as required: see tyto record sanitize --help"},
		{[]string{"serve"}, "replay: /x\nfamily: bogus\n", "--family names no family this build has profiles for"},
		{[]string{"record"}, "intent: bogus\n", "--intent is read-only or write"},
	} {
		name := c.verb[0]
		if len(c.verb) > 1 && !strings.HasPrefix(c.verb[1], "--") {
			name += " " + c.verb[1]
		}
		regular := filepath.Join(t.TempDir(), "regular.yaml")
		if err := os.WriteFile(regular, []byte(c.file), 0o600); err != nil {
			t.Fatal(err)
		}
		for kind, path := range map[string]string{"a FIFO": pipe, "a symlink to a FIFO": toPipe,
			"a directory": dir} {
			t.Run(name+" refuses "+kind, func(t *testing.T) {
				var stdout, stderr bytes.Buffer
				code := Main(append(c.verb[:len(c.verb):len(c.verb)], "--config", path), &stdout, &stderr)
				if code != 2 || !strings.Contains(stderr.String(), words) || strings.Contains(stderr.String(), path) {
					t.Errorf("exit %d, stderr %q; want 2 and the fixed words", code, stderr.String())
				}
			})
		}
		t.Run(name+" reads a regular file", func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := Main(append(c.verb[:len(c.verb):len(c.verb)], "--config", regular), &stdout, &stderr)
			if code != 2 || !strings.Contains(stderr.String(), c.read) || strings.Contains(stderr.String(), words) {
				t.Errorf("exit %d, stderr %q; want 2 in the words %q of the file read", code, stderr.String(), c.read)
			}
		})
	}
}
