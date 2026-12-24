// SPDX-License-Identifier: BSD-3-Clause

package cli

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sineferro/tyto/internal/config"
	"github.com/sineferro/tyto/internal/exit"
)

// Tool is one command of a command tree: its flags, its help and its exits drawn from one place, and the one way every
// refusal reaches standard error. Its words and its flags may name the program as config.Program has it.
type Tool struct {
	Use, Short, Long string
	Exits            []exit.Row
	Flags            []config.Flag
	// Args is the most arguments the command takes, AnyArgs where it judges them itself. One more is refused as a flag
	// it does not know is, so that a group, which takes none, refuses a word that names none of its commands.
	Args int
	// Passes is a command that passes its environment to a program it runs, and so refuses none of the program's variables as
	// stale: one set for serve, in the harness the program runs in, is not the command's.
	Passes bool
	Sub    []Tool
	// Run is nil for a command that only prints its help.
	Run func(ctx context.Context, env config.Env, set map[string]string, args []string) error
}

// AnyArgs is the Args of a command that judges its arguments itself.
const AnyArgs = -1

// malformed is the refusal of a flag or an argument the command does not know. Its words repeat nothing of the
// command line: the parser's own can repeat a value, which may be a secret.
func malformed(cmd *cobra.Command) error {
	return exit.Usagef("a flag or an argument is unknown or malformed: see %s --help", cmd.CommandPath())
}

// command is the tool as a Cobra command of program, run with the environment environ lists.
func (t Tool) command(program config.Program, environ []string) *cobra.Command {
	long, flags := t.Long, program.Flags(t.Flags)
	if len(t.Exits) > 0 {
		long += "\n\n" + exit.Block(t.Exits)
	}
	var env []string
	for _, f := range flags {
		env = append(env, f.Env)
	}
	cmd := &cobra.Command{Use: t.Use, Short: program.Words(t.Short), Long: program.Words(long), Args: cobra.ArbitraryArgs,
		Annotations: map[string]string{envAnnotation: strings.Join(env, " ")}}
	report := func(cmd *cobra.Command, err error) error {
		exit.Report(cmd.ErrOrStderr(), cmd.CommandPath(), err)
		return err
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if t.Args != AnyArgs && len(args) > t.Args {
			return report(cmd, malformed(cmd))
		}
		if t.Run == nil {
			return cmd.Help()
		}
		if !t.Passes {
			if err := stale(program, environ, cmd); err != nil {
				return report(cmd, err)
			}
		}
		env := config.Env{Program: program, Stdin: cmd.InOrStdin(), Stdout: cmd.OutOrStdout(), Stderr: cmd.ErrOrStderr(),
			Getenv: lookup(environ)}
		return report(cmd, t.Run(cmd.Context(), env, given(cmd.Flags()), args))
	}
	cmd.SetFlagErrorFunc(func(cmd *cobra.Command, _ error) error { return report(cmd, malformed(cmd)) })
	bind(cmd.Flags(), flags)
	for _, s := range t.Sub {
		cmd.AddCommand(s.command(program, environ))
	}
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

// testPrefix follows the program's own in the variables of the test lanes, which no command reads and none refuses.
const testPrefix = "TEST_"

// envAnnotation holds, on a command, the variables its settings read.
const envAnnotation = "env"

// reads says whether cmd or a command under it reads the variable name.
func reads(cmd *cobra.Command, name string) bool {
	return slices.Contains(strings.Fields(cmd.Annotations[envAnnotation]), name) ||
		slices.ContainsFunc(cmd.Commands(), func(c *cobra.Command) bool { return reads(c, name) })
}

// stale refuses cmd a variable of program's that is set though no command reads it: a misspelt name would otherwise be dropped
// without a word. One another command reads passes, so that a shell set up for one command runs the rest. It names the
// first in byte order and never a value.
func stale(program config.Program, environ []string, cmd *cobra.Command) error {
	path := cmd.CommandPath()
	var names []string
	for _, kv := range environ {
		name, _, _ := strings.Cut(kv, "=")
		own, ok := strings.CutPrefix(name, program.Env)
		if ok && !strings.HasPrefix(own, testPrefix) && !reads(cmd.Root(), name) {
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
	return exit.Usagef("a %s variable is set whose name %s never uses: unset it%s", program.Env, program.Name, more)
}
