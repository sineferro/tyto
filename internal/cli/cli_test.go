// SPDX-License-Identifier: BSD-3-Clause

package cli_test

import (
	"slices"
	"testing"

	"github.com/spf13/pflag"

	"github.com/sineferro/tyto/internal/cli"
	"github.com/sineferro/tyto/internal/config"
	"github.com/sineferro/tyto/record"
)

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
