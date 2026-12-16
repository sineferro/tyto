// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"cmp"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/internal/config"
)

var regenPins = flag.Bool("pins", false, "write the pinned settings goldens")

// pinned holds when got is the golden file of name; with -pins it writes the golden instead.
func pinned(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *regenPins {
		if err := os.WriteFile(path, []byte(got), 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("%s differs:\n%s\nwant\n%s", name, got, want)
	}
}

// dumpText is the config line of stderr, one setting a line, with the run's paths and address named.
func dumpText(t *testing.T, stderr string, names map[string]string) string {
	t.Helper()
	dump := settings(t, stderr)
	var b strings.Builder
	for _, name := range slices.Sorted(maps.Keys(dump)) {
		fmt.Fprintf(&b, "%s = %q (%s)\n", name, dump[name].Value, dump[name].Source)
	}
	return named(b.String(), names)
}

func named(s string, names map[string]string) string {
	for from, to := range names {
		s = strings.ReplaceAll(s, from, to)
	}
	return s
}

// journalText is the settings member of the journal file as written, byte for byte, then what capture.json records of
// the limits.
func journalText(t *testing.T, dir string, names map[string]string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "journal"))
	if err != nil {
		t.Fatal(err)
	}
	var j struct{ Settings json.RawMessage }
	if err := json.Unmarshal(data, &j); err != nil {
		t.Fatal(err)
	}
	limits, err := json.Marshal(captured(t, dir).Limits)
	if err != nil {
		t.Fatal(err)
	}
	return named(string(j.Settings)+"\n"+string(limits)+"\n", names)
}

// TestSettingsPins pins what the settings table must keep: the dump of a run and of a resume, the journal a run writes
// and a resume rewrites, and the words of every refusal, byte for byte.
func TestSettingsPins(t *testing.T) {
	withCredentials(t)
	b := serve(t, nil)
	tgt := "https://" + b.Addr()
	rost := aRoost(t)
	writeFamily(t, rost, "extra", "seeds: [/redfish/v1/Extra]\n")
	out := filepath.Join(t.TempDir(), "out")
	names := map[string]string{out: "OUT", rost: "ROOST", b.Addr(): "ADDR"}

	// Every setting away from its default, those of no flag from the file.
	first := command(t, "--target", tgt, "--label", "plat", "--out", out, "--roost", rost, "--no-probes", "--family", "extra",
		"--controller", "satellite", "--note", "first run", "--pass2", "all", "--pass2-delay", "3s", "--timeout", "45s",
		"--max-requests", "5", "--max-runtime", "3h", "--max-body", "2MiB", "--relogin-window", "70s", "--health-fails", "4",
		"--probe-timeout", "80s", "--max-link-bytes", "32MiB", "--max-links", "90000", "--log-pages", "3",
		"--log-entries", "30", "--max-members", "7", "--error-run", "6", "--latency-factor", "3", "--max-unhealthy", "11m",
		"--pass2-changes", "900", "--backoff-base", "1s", "--backoff-cap", "2s", "--retries", "1", "--interval", "1500us",
		"--insecure")
	if first.code != 10 {
		t.Fatalf("the first run exited %d, want 10 at its request cap (stderr %q)", first.code, first.stderr)
	}
	t.Run("the dump of a first run", func(t *testing.T) {
		pinned(t, "pin-dump-first.golden", dumpText(t, first.stderr, names))
	})
	t.Run("the journal of a first run", func(t *testing.T) {
		pinned(t, "pin-journal-first.golden", journalText(t, out, names))
	})

	t.Run("the dump and journal of a resume that raises a cap by flag, and is given a higher one by file", func(t *testing.T) {
		dir := copyCapture(t, out)
		file := writeConfig(t, "interval: 1h\nmax-links: 5\nmax-runtime: 9h\n")
		got := command(t, "--target", tgt, "--resume", dir, "--roost", rost, "--config", file, "--max-requests", "8")
		if got.code != 10 {
			t.Fatalf("the resume exited %d, want 10 at the raised cap (stderr %q)", got.code, got.stderr)
		}
		names[dir] = "DIR"
		pinned(t, "pin-dump-resume.golden", dumpText(t, got.stderr, names))
		pinned(t, "pin-journal-resumed.golden", journalText(t, dir, names))
	})
	t.Run("the dump of a resume given its pin and roost by file and environment", func(t *testing.T) {
		t.Setenv("TYTO_ROOST", rost)
		dir := copyCapture(t, out)
		names[dir] = "DIR"
		pin := strings.Repeat("ab", 32)
		got := command(t, "--target", tgt, "--resume", dir, "--max-requests", "8", "--config",
			writeConfig(t, "tls-fingerprint: "+pin+"\n"))
		if got.code != 3 {
			t.Fatalf("the resume exited %d, want 3 at the pin the file named (stderr %q)", got.code, got.stderr)
		}
		pinned(t, "pin-dump-resume-anywhere.golden", dumpText(t, got.stderr, names))
	})

	t.Run("the words of every refusal", func(t *testing.T) {
		var b strings.Builder
		refuse := func(label string, args ...string) {
			t.Helper()
			got := command(t, args...)
			if got.code != 2 {
				t.Errorf("%s: exit %d, want 2 (stderr %q)", label, got.code, got.stderr)
			}
			fmt.Fprintf(&b, "%s: exit %d: %s", label, got.code, named(got.stderr, names))
		}
		// line is a first run's command line with its settings, each from the one name it is given.
		line := func(override ...string) []string {
			set := map[string]string{"--target": tgt, "--label": "plat", "--out": filepath.Join(t.TempDir(), "x")}
			for i := 0; i < len(override); i += 2 {
				set[override[i]] = override[i+1]
			}
			var args []string
			for _, name := range slices.Sorted(maps.Keys(set)) {
				if set[name] != "-" {
					args = append(args, name, set[name])
				}
			}
			return append(args, "--no-probes")
		}
		refuse("no target", line("--target", "-")...)
		refuse("no label", line("--label", "-")...)
		refuse("a target with a path", line("--target", "https://h/x")...)
		refuse("a target over http", line("--target", "http://h")...)
		refuse("a bad fingerprint", line("--tls-fingerprint", "xyz")...)
		refuse("a bad auth", line("--auth", "kerberos")...)
		refuse("a bad pass2", line("--pass2", "most")...)
		refuse("pass2 in capitals", line("--pass2", "ALL")...)
		// Of two bad settings the refusal names the first in the order of the help.
		refuse("a bad auth and a bad fingerprint", line("--auth", "kerberos", "--tls-fingerprint", "xyz")...)
		refuse("a max-body over its ceiling and no pass2-changes", line("--max-body", "9999MiB", "--pass2-changes", "0")...)
		for _, f := range capture.Flags {
			if f.Type != "duration" && f.Type != "count" && f.Type != "bytes" {
				continue
			}
			if len(badValues[f.Name]) == 0 {
				t.Errorf("no bad value is tried for %s", f.Name)
			}
			for _, bad := range badValues[f.Name] {
				refuse(f.Name+" "+bad, line("--"+f.Name, bad)...)
			}
		}
		refuse("a bad no-probes", "--config", writeConfig(t, "no-probes: maybe\n"), "--target", tgt, "--label", "plat",
			"--out", filepath.Join(t.TempDir(), "x"))
		refuse("a bad raw", "--raw=maybe")

		res := func(label string, args ...string) {
			t.Helper()
			refuse(label, append([]string{"--resume", copyCapture(t, out), "--target", tgt, "--roost", rost}, args...)...)
		}
		res("a lowered max-requests", "--max-requests", "4")
		res("a lowered max-runtime", "--max-runtime", "1h")
		res("a max-requests that is no count", "--max-requests", "many")
		res("a max-runtime that is no duration", "--max-runtime", "long")
		refuse("a higher max-requests by file alone", "--resume", copyCapture(t, out), "--target", tgt, "--roost", rost,
			"--config", writeConfig(t, "max-requests: 9\n"))
		res("a bad fingerprint", "--tls-fingerprint", "xyz")
		refuse("no target", "--resume", copyCapture(t, out), "--roost", rost)
		refuse("another target", "--resume", copyCapture(t, out), "--target", "https://elsewhere.invalid", "--roost", rost)
		refuse("no roost", "--resume", copyCapture(t, out), "--target", tgt)
		for _, f := range capture.Flags {
			switch f.Name {
			case "resume", "config", "target", "max-requests", "max-runtime", "tls-fingerprint", "roost", "user", "password":
				continue
			}
			if f.Where == config.Anywhere {
				res("the setting "+f.Name, "--max-requests", "8", "--"+f.Name+"="+cmp.Or(given[f.Name], f.Default))
			}
		}
		// A journal whose settings no longer read.
		for _, spoilt := range []struct{ key, value string }{{"auth", "kerberos"}, {"no-probes", "maybe"}, {"pass2", "most"},
			{"target", "http://h"}, {"max-links", "many"}, {"interval", "soon"}, {"timeout", "0s"}, {"max-body", "big"},
			{"health-fails", "0"}} {
			dir := copyCapture(t, out)
			edited(t, dir, "journal", editJSON(t, func(m map[string]any) {
				m["settings"].(map[string]any)[spoilt.key] = spoilt.value
			}))
			refuse("a journal whose "+spoilt.key+" is "+spoilt.value, "--resume", dir, "--target", tgt, "--roost", rost)
		}
		both := copyCapture(t, out)
		edited(t, both, "journal", editJSON(t, func(m map[string]any) {
			m["settings"].(map[string]any)["auth"], m["settings"].(map[string]any)["interval"] = "kerberos", "soon"
		}))
		refuse("a journal whose auth and interval are both bad", "--resume", both, "--target", tgt, "--roost", rost)
		for _, edit := range []struct {
			label string
			do    func(map[string]string)
		}{{"a journal without its retries", func(m map[string]string) { delete(m, "retries") }},
			{"a journal with a setting no build records", func(m map[string]string) { m["verbosity"] = "3" }}} {
			dir := copyCapture(t, out)
			edited(t, dir, "journal", editJSON(t, func(m map[string]any) {
				set := map[string]string{}
				for k, v := range m["settings"].(map[string]any) {
					set[k] = v.(string)
				}
				edit.do(set)
				m["settings"] = set
			}))
			refuse(edit.label, "--resume", dir, "--target", tgt, "--roost", rost)
		}
		pinned(t, "pin-refusals.golden", b.String())
	})
}

// given are the values the resume refusals try where a setting's default is empty.
var given = map[string]string{"label": "plat", "note": "n", "family": "extra", "out": "x", "key": "k"}

// badValues are the values each limit refuses, by name.
var badValues = map[string][]string{
	"interval": {"soon", "-1s"}, "backoff-base": {"soon", "-1s"}, "backoff-cap": {"soon", "-1s"},
	"max-runtime": {"soon", "-1s"}, "relogin-window": {"soon", "-1s"}, "pass2-delay": {"soon", "-1s"},
	"timeout": {"soon", "-1s", "0s"}, "max-unhealthy": {"soon", "-1s", "0s"}, "probe-timeout": {"soon", "-1s", "0s"},
	"retries": {"many", "-1"}, "max-requests": {"many", "-1"}, "log-pages": {"many", "-1"}, "log-entries": {"many", "-1"},
	"max-members": {"many", "-1"}, "max-links": {"many", "-1", "0"}, "latency-factor": {"many", "-1"},
	"error-run": {"many", "-1", "0"}, "health-fails": {"many", "-1", "0"}, "pass2-changes": {"many", "-1", "0"},
	"max-body":       {"big", "-1", "0", "9999MiB", "1.5MiB", ""},
	"max-link-bytes": {"big", "-1", "0", "1.5MiB", ""},
}

// edited replaces the file name of the capture at dir with what edit makes of it.
func edited(t *testing.T, dir, name string, edit func([]byte) []byte) {
	t.Helper()
	p := filepath.Join(dir, name)
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, edit(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

// editJSON makes a rewrite of a JSON object by its top-level members.
func editJSON(t *testing.T, edit func(map[string]any)) func([]byte) []byte {
	return func(data []byte) []byte {
		t.Helper()
		var m map[string]any
		if err := json.Unmarshal(data, &m); err != nil {
			t.Fatal(err)
		}
		edit(m)
		out, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
}
