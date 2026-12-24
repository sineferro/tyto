// SPDX-License-Identifier: BSD-3-Clause

package command

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/version"
)

const wantUsage = "usage: tyto capture [flags], tyto capture sanitize|verify|tag [flags], tyto record [flags], " +
	"tyto record sanitize|verify|summarize|ipmi [flags], tyto serve [flags], " +
	"tyto roost init|check|scaffold|gaps|compare [flags], tyto fw probe [flags], or tyto --version\n"

const captureMalformed = "tyto capture: a flag or an argument is unknown or malformed: see tyto capture --help"

func TestRun(t *testing.T) {
	t.Run("--version prints the version alone, exit 0", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		if code := Main([]string{"--version"}, &stdout, &stderr); code != 0 || stdout.String() != version.String()+"\n" ||
			stderr.Len() != 0 {
			t.Errorf("exit %d, stdout %q, stderr %q; want 0 and %q alone", code, stdout.String(), stderr.String(),
				version.String()+"\n")
		}
	})
	t.Run("-h, --help, help and no arguments print help naming what is built, exit 0", func(t *testing.T) {
		for _, args := range [][]string{{"-h"}, {"--help"}, {"help"}, nil} {
			var stdout, stderr bytes.Buffer
			code := Main(args, &stdout, &stderr)
			help := stdout.String()
			if code != 0 || stderr.Len() != 0 || !strings.HasPrefix(help, wantUsage) {
				t.Errorf("%q: exit %d, stdout %q, stderr %q; want 0 and help", args, code, help, stderr.String())
			}
			for _, offered := range []string{"\n  capture ", "\n  record ", "\n  serve ", "\n  roost ",
				"\n  completion ", "\n  help ", "--version"} {
				if !strings.Contains(help, offered) {
					t.Errorf("%q: help %q does not offer %q", args, help, offered)
				}
			}
			if strings.Contains(help, "\n  sanitize ") {
				t.Errorf("%q: help %q offers the removed sanitize", args, help)
			}
			if strings.Contains(help, "-v,") {
				t.Errorf("%q: help %q offers -v", args, help)
			}
		}
	})
	t.Run("help for a command prints its help alone, exit 0", func(t *testing.T) {
		for _, path := range [][]string{{"capture"}, {"capture", "sanitize"}, {"capture", "verify"}, {"record"},
			{"record", "sanitize"}, {"serve"}} {
			var stdout, stderr bytes.Buffer
			code := Main(append([]string{"help"}, path...), &stdout, &stderr)
			help, verb := stdout.String(), strings.Join(path, " ")
			if code != 0 || stderr.Len() != 0 || !strings.Contains(help, "\n  tyto "+verb+" [flags]\n") ||
				strings.Contains(help, "tyto tyto") || !strings.Contains(help, "help for "+path[len(path)-1]+"\n") {
				t.Errorf("help %s: exit %d, stdout %q, stderr %q; want 0 and its help, tyto named once", verb, code, help,
					stderr.String())
			}
		}
	})
	t.Run("completion writes the script of each unix shell, exit 0", func(t *testing.T) {
		for shell, want := range map[string]string{"bash": "# bash completion V2 for tyto", "zsh": "#compdef tyto",
			"fish": "# fish completion for tyto"} {
			var stdout, stderr bytes.Buffer
			if code := Main([]string{"completion", shell}, &stdout, &stderr); code != 0 || stderr.Len() != 0 ||
				!strings.HasPrefix(stdout.String(), want) {
				t.Errorf("completion %s: exit %d, stdout starting %.40q, stderr %q; want 0 and %q", shell, code,
					stdout.String(), stderr.String(), want)
			}
		}
	})
	t.Run("--version then a bare -- prints the version, exit 0", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		if code := Main([]string{"--version", "--"}, &stdout, &stderr); code != 0 || stdout.String() != version.String()+"\n" ||
			stderr.Len() != 0 {
			t.Errorf("exit %d, stdout %q, stderr %q; want 0 and the version alone", code, stdout.String(), stderr.String())
		}
	})
	t.Run("help completes the verbs, and the subcommands of a verb", func(t *testing.T) {
		for want, args := range map[string][]string{"record\t": {"__complete", "help", "re"},
			"summarize\t": {"__complete", "help", "record", "su"}, "sanitize\t": {"__complete", "help", "capture", "s"}} {
			var stdout, stderr bytes.Buffer
			if code := Main(args, &stdout, &stderr); code != 0 || !strings.HasPrefix(stdout.String(), want) ||
				strings.Count(stdout.String(), "\t") != 1 {
				t.Errorf("%q: exit %d, stdout %q; want 0 and %q alone", args, code, stdout.String(), want)
			}
		}
	})
	t.Run("a completion request whose flags the parser refuses repeats none of what was typed", func(t *testing.T) {
		const value = "HUNTER2"
		for _, args := range [][]string{{"__complete", "capture", "sanitize", "--time-shift", value, ""},
			{"__complete", "capture", "-p" + value, ""}, {"__complete", "capture", "--" + value + "=x", ""},
			{"__complete", "record", "--debug=" + value, ""}, {"__completeNoDesc", "serve", "--admin-token", value, ""}} {
			// Cobra writes a completion's errors to the process's standard error, past the writer run is given.
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			saved := os.Stderr
			os.Stderr = w
			code := Main(args, &stdout, &stderr)
			os.Stderr = saved
			w.Close()
			leaked, err := io.ReadAll(r)
			r.Close()
			if err != nil {
				t.Fatal(err)
			}
			if code != 0 || strings.Contains(stdout.String(), value) || stderr.Len() != 0 || len(leaked) != 0 {
				t.Errorf("%q: exit %d, stdout %q, stderr %q and %q; want 0 and nothing of %s", args, code, stdout.String(),
					stderr.String(), leaked, value)
			}
		}
	})
	t.Run("a completion request is answered with the verbs, exit 0", func(t *testing.T) {
		for _, request := range []string{"__complete", "__completeNoDesc"} {
			var stdout, stderr bytes.Buffer
			code := Main([]string{request, "re"}, &stdout, &stderr)
			if got := stdout.String(); code != 0 || !strings.HasPrefix(got, "record") || strings.Contains(got, "capture") {
				t.Errorf("%s re: exit %d, stdout %q; want 0 and record alone", request, code, got)
			}
		}
	})
	t.Run("anything else is a usage error, exit 2, nothing on standard output", func(t *testing.T) {
		for name, c := range map[string]struct {
			args []string
			want string
		}{
			"an unknown tool":               {[]string{"bogus"}, wantUsage},
			"an unknown flag":               {[]string{"--bogus"}, wantUsage},
			"a misspelt --version":          {[]string{"--versions"}, wantUsage},
			"-v":                            {[]string{"-v"}, wantUsage},
			"--version and an argument":     {[]string{"--version", "bogus"}, wantUsage},
			"--version and a flag":          {[]string{"--version", "--bogus"}, wantUsage},
			"a tool after --":               {[]string{"--", "capture"}, wantUsage},
			"--version and a word after --": {[]string{"--version", "--", "x"}, wantUsage},
			"help for an unknown tool":      {[]string{"help", "bogus"}, wantUsage},
			"help past a tool":              {[]string{"help", "record", "bogus"}, wantUsage},
			"completion of no shell":        {[]string{"completion", "bogus"}, wantUsage},
			"completion of PowerShell":      {[]string{"completion", "powershell"}, wantUsage},
			"-- alone":                      {[]string{"--"}, wantUsage},
			"--version set false":           {[]string{"--version=false"}, wantUsage},
			"an empty word":                 {[]string{""}, wantUsage},
			"the removed sanitize":          {[]string{"sanitize"}, wantUsage},
			"the removed sanitize verify":   {[]string{"sanitize", "verify"}, wantUsage},
			"help for the removed sanitize": {[]string{"help", "sanitize"}, wantUsage},
			"record with a bad flag":        {[]string{"record", "--bogus"}, "tyto record"},
			"record with an argument":       {[]string{"record", "bogus"}, "tyto record"},
			"capture with a bad flag":       {[]string{"capture", "--bogus"}, captureMalformed},
			"capture with an argument":      {[]string{"capture", "bogus"}, captureMalformed},
			"capture after --version":       {[]string{"--version", "capture"}, captureMalformed},
			"serve with a bad flag":         {[]string{"serve", "--bogus"}, "tyto serve: a flag or an argument is unknown"},
			"roost with an argument":        {[]string{"roost", "bogus"}, "tyto roost: a flag or an argument is unknown"},
			"fw with an argument":           {[]string{"fw", "bogus"}, "tyto fw: a flag or an argument is unknown"},
			"fw with two arguments":         {[]string{"fw", "a", "b"}, "tyto fw: a flag or an argument is unknown"},
		} {
			var stdout, stderr bytes.Buffer
			if code := Main(c.args, &stdout, &stderr); code != 2 || stdout.Len() != 0 ||
				!strings.Contains(stderr.String(), c.want) {
				t.Errorf("%s: exit %d, stdout %q, stderr %q; want 2, nothing, and %q", name, code, stdout.String(),
					stderr.String(), c.want)
			}
		}
	})
}

func TestHelpFalse(t *testing.T) {
	t.Run("--help=false is no setting: each command goes on to its own checks", func(t *testing.T) {
		for _, c := range []struct {
			args    []string
			environ []string
			want    string
		}{
			{[]string{"capture", "--help=false"}, nil, "--target is required"},
			{[]string{"record", "--help=false"}, nil, "--intent is required: read-only or write"},
			{[]string{"capture", "sanitize", "--help=false"}, nil, "--in is required"},
			{[]string{"capture", "verify", "--help=false"}, nil, "--in is required"},
			{[]string{"record", "sanitize", "--help=false"}, nil, "--trace or --metrics is required"},
			{[]string{"serve", "--help=false"}, []string{"TYTO_ADMIN_TOKEN="}, "name the capture directory to serve"},
		} {
			var stdout, stderr bytes.Buffer
			if code := Run(context.Background(), c.args, c.environ, nil, &stdout, &stderr); code != 2 ||
				!strings.Contains(stderr.String(), c.want) || strings.Contains(stderr.String(), "help") {
				t.Errorf("%q: exit %d, stderr %q; want 2 and the command's own %q", c.args, code, stderr.String(), c.want)
			}
		}
	})
	t.Run("record ipmi --help=false runs ipmitool", func(t *testing.T) {
		dir := t.TempDir()
		tool, log := filepath.Join(dir, "ipmitool"), filepath.Join(dir, "log")
		if err := os.WriteFile(tool, []byte("#!/bin/sh\nexit 7\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		var stdout, stderr bytes.Buffer
		if code := Main([]string{"record", "ipmi", "--help=false", "--log", log, "--ipmitool", tool, "chassis"}, &stdout,
			&stderr); code != 7 {
			t.Errorf("exit %d, stderr %q; want ipmitool's 7", code, stderr.String())
		}
	})
}
