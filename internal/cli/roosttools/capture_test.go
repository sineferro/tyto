// SPDX-License-Identifier: BSD-3-Clause

package roosttools_test

import (
	"bytes"
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/sineferro/tyto/testing/testkit"
)

// unreached is a target, and whether a connection reached it by now: the test then dials it once itself, and the
// first connection it accepts is that one only if none came before.
func unreached(t *testing.T) (target string, reached func() bool) {
	t.Helper()
	l, err := net.Listen("tcp", testkit.Loopback())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return "https://" + l.Addr().String(), func() bool {
		own, err := net.Dial("tcp", l.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer own.Close()
		first, err := l.Accept()
		if err != nil {
			t.Fatal(err)
		}
		defer first.Close()
		return first.RemoteAddr().String() != own.LocalAddr().String()
	}
}

func TestCapture(t *testing.T) {
	t.Run("--help names the command, each flag's kind, the credential variables and the exit codes", func(t *testing.T) {
		target, reached := unreached(t)
		out := filepath.Join(t.TempDir(), "out")
		var stdout, stderr bytes.Buffer
		if code := Main([]string{"capture", "--help", "--target", target, "--label", "plat", "--out", out}, &stdout,
			&stderr); code != 0 || stderr.Len() != 0 {
			t.Fatalf("--help: exit %d, stderr %q; want 0 and nothing on stderr", code, stderr.String())
		}
		help := stdout.String()
		for _, want := range []string{"\n  tyto capture [flags]\n", "--max-requests count ", "--max-runtime duration ",
			"--no-probes[=true|false] ", "--target string ", "--auth string ", "--config string ", "TYTO_USER", "TYTO_PASSWORD",
			"TYTO_ROOST", "TYTO_KEY", "TYTO_TEST_", "interval, timeout", "backoff-base, backoff-cap", "--raw[=true|false] ",
			"--key string ", "\n  sanitize ", "\n  verify ", "is required unless both --raw and --out are given",
			"even when the logout failed (exit 12)", "one whose stop allows a resume is sanitized once a resume completes it"} {
			if !strings.Contains(help, want) {
				t.Errorf("--help lacks %q:\n%s", want, help)
			}
		}
		for _, code := range []string{"0", "1", "2", "3", "4", "5", "10", "11", "12", "13"} {
			if !regexp.MustCompile(`(?m)^ +` + code + ` +\S`).MatchString(help) {
				t.Errorf("--help does not explain exit code %s:\n%s", code, help)
			}
		}
		for _, wrong := range []string{"tyto tyto", "TYTO_<FLAG>", "--interval", "--max-body", "--retries",
			"--no-probes string", "session deleted, it is sanitized", "A partial run is not sanitized: resume it"} {
			if strings.Contains(help, wrong) {
				t.Errorf("--help holds %q:\n%s", wrong, help)
			}
		}
		if _, err := os.Lstat(out); !errors.Is(err, fs.ErrNotExist) || reached() {
			t.Error("--help made the output or reached the target")
		}
	})
	t.Run("a flag the parser refuses is a usage error that names no value, and nothing is made or sent", func(t *testing.T) {
		t.Setenv("TYTO_USER", "operator")
		t.Setenv("TYTO_PASSWORD", "password")
		target, reached := unreached(t)
		out := filepath.Join(t.TempDir(), "out")
		const value = "HUNTER2"
		for _, extra := range []string{"-p" + value, "--" + value, "--no-such-flag=" + value, "-x"} {
			var stdout, stderr bytes.Buffer
			code := Main([]string{"capture", "--target", target, "--label", "plat", "--out", out, extra}, &stdout, &stderr)
			const refused = "tyto capture: a flag or an argument is unknown or malformed: see tyto capture --help\n"
			if code != 2 || stdout.Len() != 0 || strings.Contains(stderr.String(), value) ||
				stderr.String() != refused {
				t.Errorf("%s: exit %d, stdout %q, stderr %q; want 2 and the one line naming no value", extra, code,
					stdout.String(), stderr.String())
			}
		}
		if _, err := os.Lstat(out); !errors.Is(err, fs.ErrNotExist) || reached() {
			t.Error("a refused flag made the output or reached the target")
		}
	})
	t.Run("--raw is a boolean: true in any spelling, false sanitizes, another value is refused", func(t *testing.T) {
		const value = "HUNTER2"
		const raw, notRaw = "tyto capture: --key cannot be given with --raw: the run sanitizes nothing\n",
			"tyto capture: --roost is required unless --raw: the raw capture is kept in the roost\n"
		for flag, want := range map[string]string{"--raw": raw, "--raw=1": raw, "--raw=TRUE": raw, "--raw=t": raw,
			"--raw=false": notRaw, "--raw=0": notRaw, "--raw=" + value: "tyto capture: --raw is a boolean\n"} {
			target, reached := unreached(t)
			out := filepath.Join(t.TempDir(), "out")
			var stdout, stderr bytes.Buffer
			code := Main([]string{"capture", "--target", target, "--label", "plat", "--out", out, "--key", "k", flag}, &stdout,
				&stderr)
			if code != 2 || stdout.Len() != 0 || stderr.String() != want {
				t.Errorf("%s: exit %d, stdout %q, stderr %q; want 2 and %q", flag, code, stdout.String(), stderr.String(), want)
			}
			if _, err := os.Lstat(out); !errors.Is(err, fs.ErrNotExist) || reached() {
				t.Errorf("%s: the refused run made the output or reached the target", flag)
			}
		}
	})
}

func TestCaptureSubcommands(t *testing.T) {
	t.Run("sanitize and verify print their help, each flag with its kind, exit 0", func(t *testing.T) {
		for _, c := range []struct {
			args       []string
			want, gone []string
		}{
			{[]string{"capture", "sanitize", "--help"}, []string{"\n  tyto capture sanitize [flags]\n", "--in string ",
				"--key string ", "--roost string ", "--emit-map string ", "--config string ", "TYTO_ROOST", "TYTO_KEY",
				"keep-logs"},
				[]string{"--keep-logs", "--time-shift", "--denylist", "--max-body", "--label", "--raw", "\n  verify "}},
			{[]string{"capture", "verify", "-h"},
				[]string{"\n  tyto capture verify [flags]\n", "--in string ", "--max-input bytes ", "--roost string ",
					"--rules string ", "TYTO_ROOST"},
				[]string{"--key ", "--config ", "--raw"}},
		} {
			var stdout, stderr bytes.Buffer
			code := Main(c.args, &stdout, &stderr)
			help := stdout.String()
			if code != 0 || stderr.Len() != 0 {
				t.Errorf("%q: exit %d, stderr %q; want 0 and nothing on stderr", c.args, code, stderr.String())
			}
			for _, want := range c.want {
				if !strings.Contains(help, want) {
					t.Errorf("%q: help lacks %q:\n%s", c.args, want, help)
				}
			}
			for _, gone := range c.gone {
				if strings.Contains(help, gone) {
					t.Errorf("%q: help holds %q:\n%s", c.args, gone, help)
				}
			}
		}
	})
	t.Run("a flag the parser refuses, or an argument, is the one line of fixed words, exit 2", func(t *testing.T) {
		const value = "HUNTER2"
		for _, c := range []struct {
			path string
			args []string
		}{{"capture sanitize", []string{"--" + value}}, {"capture sanitize", []string{"-" + value}},
			{"capture sanitize", []string{"--time-shift", value}}, {"capture sanitize", []string{"--keep-logs=" + value}},
			{"capture verify", []string{"--key", "k"}}, {"capture sanitize", []string{"x"}}, {"capture verify", []string{"x"}},
			{"capture sanitize", []string{"help"}}} {
			var stdout, stderr bytes.Buffer
			want := "tyto " + c.path + ": a flag or an argument is unknown or malformed: see tyto " + c.path + " --help\n"
			if code := Main(append(strings.Fields(c.path), c.args...), &stdout, &stderr); code != 2 || stdout.Len() != 0 ||
				stderr.String() != want {
				t.Errorf("%s %q: exit %d, stdout %q, stderr %q; want 2 and the fixed words", c.path, c.args, code,
					stdout.String(), stderr.String())
			}
		}
	})
	t.Run("a value of capture's is no verb, and a flag of capture's before a verb reaches the verb", func(t *testing.T) {
		const capturesOwn = "tyto capture: --target is required\n"
		for _, args := range [][]string{{"capture", "--label", "verify"}, {"capture", "--note", "sanitize"}} {
			var stdout, stderr bytes.Buffer
			if code := Main(args, &stdout, &stderr); code != 2 || stderr.String() != capturesOwn {
				t.Errorf("%q: exit %d, stderr %q; want capture's own refusal %q", args, code, stderr.String(), capturesOwn)
			}
		}
		for _, c := range []struct{ path, args string }{{"capture verify", "capture --no-probes verify"},
			{"capture sanitize", "capture --raw sanitize"}, {"capture sanitize", "capture --label x sanitize --in d"}} {
			var stdout, stderr bytes.Buffer
			want := "tyto " + c.path + ": a flag or an argument is unknown or malformed: see tyto " + c.path + " --help\n"
			if code := Main(strings.Fields(c.args), &stdout, &stderr); code != 2 || stdout.Len() != 0 || stderr.String() != want {
				t.Errorf("%q: exit %d, stdout %q, stderr %q; want 2 in the verb's fixed words", c.args, code, stdout.String(),
					stderr.String())
			}
		}
	})
	t.Run("sanitize with no --in points to record sanitize, with a trace or without, and writes nothing", func(t *testing.T) {
		out := filepath.Join(t.TempDir(), "out")
		const want = "tyto capture sanitize: --in is required: " +
			"a trace or metrics file alone is sanitized by tyto record sanitize\n"
		for _, args := range [][]string{{"--key", "k", "--trace", t.TempDir(), "--trace-out", out}, {"--key", "k"}} {
			var stdout, stderr bytes.Buffer
			code := Main(append([]string{"capture", "sanitize"}, args...), &stdout, &stderr)
			if code != 2 || stdout.Len() != 0 || stderr.String() != want {
				t.Errorf("%q: exit %d, stdout %q, stderr %q; want 2 and %q", args, code, stdout.String(), stderr.String(), want)
			}
		}
		if _, err := os.Lstat(out); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the refused run made its trace output: %v", err)
		}
	})
}
