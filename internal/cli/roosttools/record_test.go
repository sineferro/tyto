// SPDX-License-Identifier: BSD-3-Clause

package roosttools_test

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/testing/testkit"
)

func TestRecord(t *testing.T) {
	t.Run("record and each subcommand print their help naming tyto once, exit 0", func(t *testing.T) {
		for usage, args := range map[string][]string{
			"tyto record [flags]": {"record", "--help"},
			"tyto record verify [--denylist file] [--waivers file] <trace directory> [flags]": {"record", "verify", "-h"},
			"tyto record summarize <trace directory> [flags]":                                 {"help", "record", "summarize"},
			"tyto record sanitize [flags]":                                                    {"record", "sanitize", "-h"},
			"tyto record ipmi --log file [--ipmitool path] [--] <ipmitool arguments> [flags]": {"record", "ipmi", "--help"},
		} {
			var stdout, stderr bytes.Buffer
			if code := Main(args, &stdout, &stderr); code != 0 || stderr.Len() != 0 ||
				!strings.Contains(stdout.String(), "Usage:\n  "+usage+"\n") || strings.Contains(stdout.String(), "tyto tyto") {
				t.Errorf("%q: exit %d, stdout %q, stderr %q; want 0 and the usage %q", args, code, stdout.String(),
					stderr.String(), usage)
			}
		}
	})
}

func TestRecordSanitize(t *testing.T) {
	t.Run("its help lists the trace and metrics flags, its key, rules and roost, and neither --in nor --out", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		if code := Main([]string{"record", "sanitize", "--help"}, &stdout, &stderr); code != 0 || stderr.Len() != 0 {
			t.Fatalf("exit %d, stderr %q; want 0 and nothing on stderr", code, stderr.String())
		}
		help := stdout.String()
		for _, want := range []string{"--trace string ", "--trace-out string ", "--metrics string ", "--metrics-out string ",
			"--key string ", "--report string ", "--emit-map string ", "--config string ", "TYTO_KEY", "--roost string ",
			"TYTO_ROOST", "--rules string "} {
			if !strings.Contains(help, want) {
				t.Errorf("help lacks %q:\n%s", want, help)
			}
		}
		for _, gone := range []string{"--in ", "--out ", "--keep-logs"} {
			if strings.Contains(help, gone) {
				t.Errorf("help holds %q:\n%s", gone, help)
			}
		}
		stdout.Reset()
		code := Main([]string{"record", "--help"}, &stdout, &stderr)
		if code != 0 || !strings.Contains(stdout.String(), "\n  sanitize ") {
			t.Errorf("record --help: exit %d; want it to offer sanitize", code)
		}
	})
	t.Run("it asks for a trace or a metrics file, and --in and --out are unknown flags", func(t *testing.T) {
		const malformed = "tyto record sanitize: a flag or an argument is unknown or malformed: see tyto record sanitize --help\n"
		for _, c := range []struct {
			args []string
			want string
		}{
			{[]string{"record", "sanitize"}, "tyto record sanitize: --trace or --metrics is required\n"},
			{[]string{"record", "sanitize", "--key", "k"}, "tyto record sanitize: --trace or --metrics is required\n"},
			{[]string{"record", "sanitize", "--in", "x"}, malformed},
			{[]string{"record", "sanitize", "--out", "x"}, malformed},
		} {
			var stdout, stderr bytes.Buffer
			if code := Main(c.args, &stdout, &stderr); code != 2 || stdout.Len() != 0 || stderr.String() != c.want {
				t.Errorf("%q: exit %d, stdout %q, stderr %q; want 2 and %q", c.args, code, stdout.String(), stderr.String(),
					c.want)
			}
		}
	})
}

func TestRecordKeysAreNamedAsKeys(t *testing.T) {
	ran := []string{"record", "--intent", "write", "--upstream", "https://127.0.0.1:1", "--label", "p"}
	for name, c := range map[string]struct {
		file, want string
		more       []string
	}{
		"ca with --insecure-upstream": {"ca: x\n", "the ca key of --config and --insecure-upstream are not taken together",
			[]string{"--insecure-upstream"}},
		"ca naming no certificates": {"ca: /dev/null\n", "the ca key of --config names no file of certificates", nil},
		"path-rules naming no file": {"path-rules: /nonexistent\n",
			"the path-rules key of --config names no file that holds a list of patterns", nil},
		"path-rules that do not compile": {"path-rules: RULES\n",
			"the path-rules key of --config holds a pattern that does not compile", nil},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			rules, conf := filepath.Join(dir, "rules"), filepath.Join(dir, "conf")
			testkit.Must(t, os.WriteFile(rules, []byte("- '('\n"), 0o600))
			testkit.Must(t, os.WriteFile(conf, []byte(strings.ReplaceAll(c.file, "RULES", rules)), 0o600))
			code, stderr := runWith(t, nil, append(slices.Concat(ran, c.more), "--config", conf)...)
			if want := "tyto record: " + c.want + "\n"; code != 2 || stderr != want {
				t.Errorf("exit %d, stderr %q; want 2 and %q", code, stderr, want)
			}
		})
	}
}
