// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/capture/journal"
	"github.com/sineferro/tyto/internal/format/capdir"
)

const malformed = "tyto capture: a flag or an argument is unknown or malformed: see tyto capture --help\n"

// moved are the settings that left the command line: those of the file alone, and those of neither, whose value is
// valid and not the default.
var (
	fileKeys = []struct{ name, value string }{
		{"interval", "1s"}, {"timeout", "7s"}, {"pass2-delay", "0s"}, {"max-body", "1MiB"}, {"max-members", "5"},
		{"max-links", "5"}, {"max-link-bytes", "1MiB"}, {"log-pages", "1"}, {"log-entries", "1"},
	}
	fixed = []struct{ name, value string }{
		{"backoff-base", "1s"}, {"backoff-cap", "2s"}, {"retries", "1"}, {"error-run", "3"}, {"relogin-window", "30s"},
		{"latency-factor", "2"}, {"health-fails", "2"}, {"max-unhealthy", "1m0s"}, {"probe-timeout", "30s"},
		{"pass2-changes", "2"},
	}
)

// rawArgs is a command line of the settings every run needs and nothing else.
func rawArgs(addr, out string, extra ...string) []string {
	return append([]string{"--target", "https://" + addr, "--insecure", "--label", "plat", "--out", out, "--no-probes"}, extra...)
}

func TestMovedFlagsAreRefused(t *testing.T) {
	withCredentials(t)
	b := serve(t, nil)
	dir := t.TempDir()
	var gone []struct{ name, value string }
	gone = append(append(append(gone, fileKeys...), fixed...), struct{ name, value string }{"platform", "plat"},
		struct{ name, value string }{"role", "bmc"})
	for i, f := range gone {
		t.Run(f.name, func(t *testing.T) {
			out := filepath.Join(dir, strings.Repeat("x", i+1))
			args := rawArgs(b.Addr(), out, "--"+f.name, f.value)
			if f.name == "platform" {
				args = []string{"--target", "https://" + b.Addr(), "--insecure", "--platform", "plat", "--out", out,
					"--no-probes"}
			}
			got := asGiven(t, args...)
			if got.code != 2 || got.stderr != malformed {
				t.Errorf("--%s: exit %d, stderr %q; want 2 and %q", f.name, got.code, got.stderr, malformed)
			}
			if _, err := os.Lstat(out); err == nil {
				t.Errorf("--%s made the output", f.name)
			}
		})
	}
	if n := len(b.Log()); n != 0 {
		t.Errorf("the refused lines sent %d requests", n)
	}
	t.Run("the line without them runs", func(t *testing.T) {
		if got := command(t, rawArgs(b.Addr(), filepath.Join(dir, "control"), "--max-requests", "3")...); got.code != 10 {
			t.Errorf("exit %d, want 10 at the request cap (stderr %q)", got.code, got.stderr)
		}
	})
}

// recorded runs capture on a target that refuses connections with the file's keys, and returns what capture.json
// recorded of the limits.
func recorded(t *testing.T, file string) capdir.Limits {
	t.Helper()
	withCredentials(t)
	out := filepath.Join(t.TempDir(), "out")
	args := rawArgs(refusingAddr(t), out)
	if file != "" {
		args = append(args, "--config", writeConfig(t, file))
	}
	if got := command(t, args...); got.code != 3 {
		t.Fatalf("exit %d, want 3 (stderr %q)", got.code, got.stderr)
	}
	d, err := capdir.Open(out)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	return d.Capture.Limits
}

func TestConfigKeysTakeEffect(t *testing.T) {
	was := recorded(t, "")
	key := map[string]func(capdir.Limits) int64{
		"interval":       func(l capdir.Limits) int64 { return int64(l.IntervalMS) },
		"timeout":        func(l capdir.Limits) int64 { return int64(l.TimeoutMS) },
		"pass2-delay":    func(l capdir.Limits) int64 { return int64(l.Pass2DelayMS) },
		"max-body":       func(l capdir.Limits) int64 { return l.MaxBody },
		"max-members":    func(l capdir.Limits) int64 { return int64(*l.MaxMembers) },
		"max-links":      func(l capdir.Limits) int64 { return int64(l.MaxLinks) },
		"max-link-bytes": func(l capdir.Limits) int64 { return l.MaxLinkBytes },
		"log-pages":      func(l capdir.Limits) int64 { return int64(l.LogPages) },
		"log-entries":    func(l capdir.Limits) int64 { return int64(l.LogEntries) },
	}
	want := map[string]int64{"interval": 1000, "timeout": 7000, "pass2-delay": 0, "max-body": 1 << 20, "max-members": 5,
		"max-links": 5, "max-link-bytes": 1 << 20, "log-pages": 1, "log-entries": 1}
	for _, f := range fileKeys {
		t.Run(f.name, func(t *testing.T) {
			got := recorded(t, f.name+": "+f.value+"\n")
			if v := key[f.name](got); v != want[f.name] {
				t.Errorf("%s: %d, want %d", f.name, v, want[f.name])
			}
			if v := key[f.name](was); v == want[f.name] {
				t.Errorf("%s: the default %d is the value tried, so the row proves nothing", f.name, v)
			}
			for _, other := range fileKeys {
				if other.name != f.name && key[other.name](got) != key[other.name](was) {
					t.Errorf("%s moved %s: %d, was %d", f.name, other.name, key[other.name](got), key[other.name](was))
				}
			}
		})
	}
}

// journalKeys are the settings a first run's journal records, frozen: what a capture made before the settings moved
// holds, and what a resume reads.
var journalKeys = []string{"auth", "backoff-base", "backoff-cap", "error-run", "family", "health-fails", "interval",
	"latency-factor", "log-entries", "log-pages", "max-body", "max-link-bytes", "max-links", "max-members", "max-requests",
	"max-runtime", "max-unhealthy", "no-probes", "note", "pass2", "pass2-changes", "pass2-delay", "platform", "probe-timeout",
	"relogin-window", "retries", "role", "state", "target", "timeout", "unit"}

// journaled runs capture, unpaced where the build allows, on a stub with the extra arguments, stopped at its request
// cap so that its journal stays, and returns the settings the journal records.
func journaled(t *testing.T, extra ...string) map[string]string {
	t.Helper()
	withCredentials(t)
	b := serve(t, nil)
	out := filepath.Join(t.TempDir(), "out")
	if got := command(t, fileArgs(t, append(rawArgs(b.Addr(), out, "--max-requests", "5"), extra...), true)...); got.code != 10 {
		t.Fatalf("exit %d, want 10 (stderr %q)", got.code, got.stderr)
	}
	j, err := journal.Read(out)
	if err != nil {
		t.Fatal(err)
	}
	return j.Settings
}

func TestJournalKeysAreUnchanged(t *testing.T) {
	got := journaled(t, "--controller", "satellite")
	keys := make([]string, 0, len(got))
	for k := range got {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if !slices.Equal(keys, journalKeys) {
		t.Errorf("the journal records %v, want %v", keys, journalKeys)
	}
	if got["platform"] != "plat" || got["role"] != "satellite" {
		t.Errorf("the journal records platform %q and role %q, want plat and satellite", got["platform"], got["role"])
	}
}
