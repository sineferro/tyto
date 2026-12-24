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
	// args is the most arguments the command takes, anyArgs where it judges them itself. One more is refused as a flag
	// it does not know is, so that a group, which takes none, refuses a word that names none of its commands.
	args int
	// passes is a command that passes its environment to a program it runs, and so refuses no TYTO_ variable as
	// stale: one set for serve, in the harness the program runs in, is not the command's.
	passes bool
	sub    []tool
	// run is nil for a command that only prints its help.
	run func(cmd *cobra.Command, set map[string]string, args []string) error
}

const anyArgs = -1

// dirArg is the directory a command was given, else the working directory.
func dirArg(args []string) string {
	if len(args) == 0 {
		return "."
	}
	return args[0]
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
	var env []string
	for _, f := range t.flags {
		env = append(env, f.Env)
	}
	cmd := &cobra.Command{Use: t.use, Short: t.short, Long: long, Args: cobra.ArbitraryArgs,
		Annotations: map[string]string{envAnnotation: strings.Join(env, " ")}}
	report := func(cmd *cobra.Command, err error) error {
		exit.Report(cmd.ErrOrStderr(), cmd.CommandPath(), err)
		return err
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if t.args != anyArgs && len(args) > t.args {
			return report(cmd, malformed(cmd))
		}
		if t.run == nil {
			return cmd.Help()
		}
		if !t.passes {
			if err := stale(environ, cmd); err != nil {
				return report(cmd, err)
			}
		}
		return report(cmd, t.run(cmd, given(cmd), args))
	}
	cmd.SetFlagErrorFunc(func(cmd *cobra.Command, _ error) error { return report(cmd, malformed(cmd)) })
	bind(cmd, t.flags)
	for _, s := range t.sub {
		cmd.AddCommand(s.command(environ))
	}
	return cmd
}

// processEnv is the process as cmd and the environment environ lists show it.
func processEnv(cmd *cobra.Command, environ []string) config.Env {
	return config.Env{Stdin: cmd.InOrStdin(), Stdout: cmd.OutOrStdout(), Stderr: cmd.ErrOrStderr(), Getenv: lookup(environ)}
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

// envAnnotation holds, on a command, the variables its settings read.
const envAnnotation = "env"

// reads says whether cmd or a command under it reads the variable name.
func reads(cmd *cobra.Command, name string) bool {
	return slices.Contains(strings.Fields(cmd.Annotations[envAnnotation]), name) ||
		slices.ContainsFunc(cmd.Commands(), func(c *cobra.Command) bool { return reads(c, name) })
}

// stale refuses cmd a TYTO_ variable that is set though no command reads it: a misspelt name would otherwise be dropped
// without a word. One another command reads passes, so that a shell set up for one command runs the rest. It names the
// first in byte order and never a value.
func stale(environ []string, cmd *cobra.Command) error {
	path := cmd.CommandPath()
	var names []string
	for _, kv := range environ {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(name, "TYTO_") && !strings.HasPrefix(name, testPrefix) && !reads(cmd.Root(), name) {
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
