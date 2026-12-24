// SPDX-License-Identifier: BSD-3-Clause

package cli

import (
	"slices"
	"testing"

	"github.com/spf13/pflag"

	"github.com/sineferro/tyto/internal/config"
)

// shim is a table of flags beside which a command takes another program's arguments.
var shim = []config.Flag{{Name: "log"}, {Name: "ipmitool", Default: "ipmitool"}}

func TestParse(t *testing.T) {
	t.Run("flags anywhere, the arguments in order, and nothing after -- read as a flag", func(t *testing.T) {
		set, args, err := Parse(shim, []string{"a", "--log", "l", "b", "--", "--ipmitool", "-H"})
		if err != nil || len(set) != 1 || set["log"] != "l" || !slices.Equal(args, []string{"a", "b", "--ipmitool", "-H"}) {
			t.Errorf("Parse = %v, %q, %v; want log l and four arguments", set, args, err)
		}
	})
	t.Run("an unknown or short flag, or a flag missing its value, is refused", func(t *testing.T) {
		for _, argv := range [][]string{{"--bogus"}, {"-x"}, {"--log"}} {
			if set, _, err := Parse(shim, argv); err == nil {
				t.Errorf("%q: read as %v", argv, set)
			}
		}
	})
}

// A flag is read on the command line as the command reads its setting anywhere else: a boolean as strconv.ParseBool takes it,
// a duration as time.ParseDuration does, and text as given; what neither takes is refused before the command sees it.
func TestParseByKind(t *testing.T) {
	flags := []config.Flag{{Name: "text"}, {Name: "size", Type: "bytes"}, {Name: "bare", Bare: "all"},
		{Name: "bool", Kind: config.Bool}, {Name: "wait", Kind: config.Duration, Default: "1s"},
		{Name: "alone", Kind: config.Bool, Where: config.Alone}, {Name: "secret", Secret: true},
		{Name: "file", Where: config.Config}, {Name: "fixed", Where: config.Default, Default: "1"}}
	for _, c := range []struct {
		name, value, want string
		refused           bool
	}{
		{name: "text", value: "=x y", want: "x y"}, {name: "text", value: "="},
		{name: "size", value: "=1KB", want: "1KB"},
		{name: "bare", want: "all"}, {name: "bare", value: "=maybe", want: "maybe"},
		{name: "bool", want: "true"}, {name: "bool", value: "=1", want: "true"}, {name: "bool", value: "=F", want: "false"},
		{name: "bool", value: "=maybe", refused: true},
		{name: "wait", value: "=90m", want: "1h30m0s"}, {name: "wait", value: "=5", refused: true},
		{name: "wait", value: "=x", refused: true},
		{name: "alone", want: "true"},
		{name: "secret", value: "=x", refused: true}, {name: "file", value: "=1", refused: true},
		{name: "fixed", value: "=1", refused: true},
	} {
		set, _, err := Parse(flags, []string{"--" + c.name + c.value})
		if v, ok := set[c.name]; (err != nil) != c.refused || ok == c.refused || v != c.want {
			t.Errorf("--%s%s: %q, %v; want %q, refused %v", c.name, c.value, v, err, c.want, c.refused)
		}
	}
}

func TestGiven(t *testing.T) {
	fs := pflag.NewFlagSet("t", pflag.ContinueOnError)
	bind(fs, shim)
	fs.BoolP("help", "h", false, "")
	if err := fs.Parse([]string{"--help=false", "--log", "l"}); err != nil {
		t.Fatal(err)
	}
	if set := given(fs); len(set) != 1 || set["log"] != "l" {
		t.Errorf("Given = %v, want log alone: help is no setting", set)
	}
}

func TestBindRefusesABadDefault(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("a Duration flag with no duration default was bound")
		}
	}()
	bind(pflag.NewFlagSet("t", pflag.ContinueOnError), []config.Flag{{Name: "wait", Kind: config.Duration, Default: "soon"}})
}
