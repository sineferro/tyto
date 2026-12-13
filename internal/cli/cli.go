// SPDX-License-Identifier: BSD-3-Clause

package cli

import (
	"cmp"
	"io"
	"time"

	"github.com/spf13/pflag"

	"github.com/sineferro/tyto/internal/config"
)

// Bind registers flags on fs, each read as its kind says; a secret is the environment's alone. A Duration flag whose
// default is no duration is a bug in its table, and panics.
func Bind(fs *pflag.FlagSet, flags []config.Flag) {
	for _, f := range flags {
		switch {
		case f.Secret || f.Where == config.Config || f.Where == config.Default:
		case f.Kind == config.Bool:
			fs.Bool(f.Name, f.Default == "true", f.Help)
		case f.Kind == config.Duration:
			d, err := time.ParseDuration(cmp.Or(f.Default, "0s"))
			if err != nil {
				panic("cli: the default of --" + f.Name + " is no duration")
			}
			fs.Duration(f.Name, d, f.Help)
		case f.Type == "" && f.Bare == "":
			fs.String(f.Name, f.Default, f.Help)
		default:
			fs.VarPF(&text{f.Default, f.Type}, f.Name, "", f.Help).NoOptDefVal = f.Bare
		}
	}
}

// Given is the flags the command line set, by name, with their values as text. Cobra's own help flag is no
// setting: given false, the command goes on.
func Given(fs *pflag.FlagSet) map[string]string {
	set := map[string]string{}
	fs.Visit(func(f *pflag.Flag) {
		if f.Name != "help" {
			set[f.Name] = f.Value.String()
		}
	})
	return set
}

// Parse reads argv as the command line of a command of flags: the flags set and the arguments, or the parser's
// refusal, whose words may repeat a value and are not for an operator.
func Parse(flags []config.Flag, argv []string) (set map[string]string, args []string, err error) {
	fs := pflag.NewFlagSet("tyto", pflag.ContinueOnError)
	fs.SetOutput(io.Discard)
	Bind(fs, flags)
	if err := fs.Parse(argv); err != nil {
		return nil, nil, err
	}
	return Given(fs), fs.Args(), nil
}

// text is a flag's value as given, read later as the environment's and the file's are; its kind is the type the
// help shows.
type text struct{ value, kind string }

func (t *text) String() string     { return t.value }
func (t *text) Set(v string) error { t.value = v; return nil }
func (t *text) Type() string       { return t.kind }

// IsBoolFlag has the help show a boolean read as text as it shows every other boolean.
func (t *text) IsBoolFlag() bool { return t.kind == "bool" }
