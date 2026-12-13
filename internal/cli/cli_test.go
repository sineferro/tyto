// SPDX-License-Identifier: BSD-3-Clause

package cli_test

import (
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/spf13/pflag"

	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/internal/cli"
	"github.com/sineferro/tyto/internal/config"
	"github.com/sineferro/tyto/record"
	"github.com/sineferro/tyto/sanitize"
	"github.com/sineferro/tyto/serve"
)

var tables = map[string][]config.Flag{"capture": capture.Flags, "record": record.Flags, "record verify": record.VerifyFlags,
	"record ipmi": record.ShimFlags, "capture sanitize": sanitize.Flags, "record sanitize": sanitize.PairedFlags,
	"capture verify": sanitize.VerifyFlags, "serve": serve.Flags}

// Every flag of every command reads as its library reads it: a boolean as strconv.ParseBool takes it, a duration as
// time.ParseDuration does, and text as given; what neither takes is refused before the library sees it.
func TestTablesAgree(t *testing.T) {
	for name, flags := range tables {
		for _, f := range flags {
			if f.Secret {
				if _, _, err := cli.Parse(flags, []string{"--" + f.Name, "x"}); err == nil {
					t.Errorf("%s --%s: a secret taken on the command line", name, f.Name)
				}
				continue
			}
			if f.Where == config.Config || f.Where == config.Default {
				if _, _, err := cli.Parse(flags, []string{"--" + f.Name + "=1"}); err == nil {
					t.Errorf("%s --%s: a setting of the file taken on the command line", name, f.Name)
				}
				continue
			}
			var rows []struct{ argv, want string }
			switch {
			case f.Kind == config.Bool:
				rows = []struct{ argv, want string }{{"", "true"}, {"=1", "true"}, {"=F", "false"}, {"=maybe", ""}}
			case f.Kind == config.Duration:
				rows = []struct{ argv, want string }{{"=90m", "1h30m0s"}, {"=5", ""}, {"=x", ""}}
			case f.Bare != "":
				rows = []struct{ argv, want string }{{"", f.Bare}, {"=maybe", "maybe"}}
			default:
				rows = []struct{ argv, want string }{{"=x y", "x y"}, {"=", ""}}
			}
			for _, r := range rows {
				set, _, err := cli.Parse(flags, []string{"--" + f.Name + r.argv})
				refused := f.Kind != config.Text && r.want == ""
				switch {
				case refused && err == nil:
					t.Errorf("%s --%s%s: read as %q, want it refused", name, f.Name, r.argv, set[f.Name])
				case !refused && (err != nil || set[f.Name] != r.want):
					t.Errorf("%s --%s%s: %q, %v; want %q", name, f.Name, r.argv, set[f.Name], err, r.want)
				}
				if v, ok := set[f.Name]; ok && f.Kind == config.Bool {
					if _, err := strconv.ParseBool(v); err != nil {
						t.Errorf("%s --%s%s: %q, which the library cannot read", name, f.Name, r.argv, v)
					}
				}
				if v, ok := set[f.Name]; ok && f.Kind == config.Duration {
					if _, err := time.ParseDuration(v); err != nil {
						t.Errorf("%s --%s%s: %q, which the library cannot read", name, f.Name, r.argv, v)
					}
				}
			}
		}
	}
}

func TestParse(t *testing.T) {
	t.Run("flags anywhere, the arguments in order, and nothing after -- read as a flag", func(t *testing.T) {
		set, args, err := cli.Parse(record.ShimFlags, []string{"a", "--log", "l", "b", "--", "--ipmitool", "-H"})
		if err != nil || len(set) != 1 || set["log"] != "l" || !slices.Equal(args, []string{"a", "b", "--ipmitool", "-H"}) {
			t.Errorf("Parse = %v, %q, %v; want log l and four arguments", set, args, err)
		}
	})
	t.Run("an unknown or short flag, or a flag missing its value, is refused", func(t *testing.T) {
		for _, argv := range [][]string{{"--bogus"}, {"-x"}, {"--log"}} {
			if set, _, err := cli.Parse(record.ShimFlags, argv); err == nil {
				t.Errorf("%q: read as %v", argv, set)
			}
		}
	})
}

func TestGiven(t *testing.T) {
	fs := pflag.NewFlagSet("t", pflag.ContinueOnError)
	cli.Bind(fs, record.ShimFlags)
	fs.BoolP("help", "h", false, "")
	if err := fs.Parse([]string{"--help=false", "--log", "l"}); err != nil {
		t.Fatal(err)
	}
	if set := cli.Given(fs); len(set) != 1 || set["log"] != "l" {
		t.Errorf("Given = %v, want log alone: help is no setting", set)
	}
}

func TestBindRefusesABadDefault(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("a Duration flag with no duration default was bound")
		}
	}()
	cli.Bind(pflag.NewFlagSet("t", pflag.ContinueOnError), []config.Flag{{Name: "wait", Kind: config.Duration, Default: "soon"}})
}
