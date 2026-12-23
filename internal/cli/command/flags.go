// SPDX-License-Identifier: BSD-3-Clause

package command

import (
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sineferro/tyto/internal/cli"
	"github.com/sineferro/tyto/internal/config"
	"github.com/sineferro/tyto/internal/exit"
)

func bind(cmd *cobra.Command, flags []config.Flag) { cli.Bind(cmd.Flags(), flags) }

func given(cmd *cobra.Command) map[string]string { return cli.Given(cmd.Flags()) }

// tool is one command of the tools: its flags, its help and its exits drawn from one place, and the one way every
// refusal reaches standard error.
type tool struct {
	use, short, long string
	exits            []exit.Row
	flags            []config.Flag
	// noArgs refuses an argument as it refuses a flag it does not know.
	noArgs bool
	// passes is a command that passes its environment to a program it runs, and so refuses no TYTO_ variable as
	// stale: one set for serve, in the harness the program runs in, is not the command's.
	passes bool
	// run is nil for a command that only prints its help.
	run func(cmd *cobra.Command, set map[string]string, args []string) error
}

// malformed is the refusal of a flag or an argument the command does not know. Its words repeat nothing of the
// command line: the parser's own can repeat a value, which may be a secret.
func malformed(cmd *cobra.Command) error {
	return exit.Usagef("a flag or an argument is unknown or malformed: see %s --help", cmd.CommandPath())
}

// command is the tool as a Cobra command, run with the environment environ lists.
func (t tool) command(environ []string) *cobra.Command {
	long := t.long
	if len(t.exits) > 0 {
		long += "\n\n" + exit.Block(t.exits)
	}
	cmd := &cobra.Command{Use: t.use, Short: t.short, Long: long, Args: cobra.ArbitraryArgs}
	report := func(cmd *cobra.Command, err error) error {
		exit.Report(cmd.ErrOrStderr(), cmd.CommandPath(), err)
		return err
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if t.noArgs && len(args) > 0 {
			return report(cmd, malformed(cmd))
		}
		if t.run == nil {
			return cmd.Help()
		}
		if !t.passes {
			if err := stale(environ, cmd.CommandPath(), t.flags); err != nil {
				return report(cmd, err)
			}
		}
		return report(cmd, t.run(cmd, given(cmd), args))
	}
	cmd.SetFlagErrorFunc(func(cmd *cobra.Command, _ error) error { return report(cmd, malformed(cmd)) })
	bind(cmd, t.flags)
	return cmd
}

// lookup is os.LookupEnv over the environment environ lists.
func lookup(environ []string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		for _, kv := range slices.Backward(environ) {
			if v, ok := strings.CutPrefix(kv, name+"="); ok {
				return v, true
			}
		}
		return "", false
	}
}

// testPrefix begins the variables of the test lanes, which no command reads and none refuses.
const testPrefix = "TYTO_TEST_"

// stale refuses a TYTO_ variable that is set though the command at path, whose settings are flags, reads no such
// variable: one left over, misspelled or meant for another command would otherwise be dropped without a word. It
// names the first in byte order and never a value.
func stale(environ []string, path string, flags []config.Flag) error {
	var names []string
	for _, kv := range environ {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(name, "TYTO_") && !strings.HasPrefix(name, testPrefix) &&
			!slices.ContainsFunc(flags, func(f config.Flag) bool { return f.Env == name }) {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	slices.Sort(names)
	names = slices.Compact(names)
	more := ""
	if len(names) > 1 {
		more = fmt.Sprintf(", and %d more", len(names)-1)
	}
	if name := names[0]; len(name) <= 64 && !strings.ContainsFunc(name, func(r rune) bool {
		return (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '_'
	}) {
		return exit.Usagef("%s is set, and %s reads no such variable: unset it%s", name, path, more)
	}
	return exit.Usagef("a TYTO_ variable is set whose name tyto never uses: unset it%s", more)
}
