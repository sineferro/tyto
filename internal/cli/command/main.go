// SPDX-License-Identifier: BSD-3-Clause

// Command tyto runs the tools, capture and record, serves simulated nodes, makes and checks roosts, and probes firmware.
package command

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/version"
)

const usage = "usage: tyto capture [flags], tyto capture sanitize|verify|tag [flags], tyto record [flags], " +
	"tyto record sanitize|verify|summarize|ipmi [flags], tyto serve [flags], " +
	"tyto roost init|check|scaffold|gaps|compare [flags], tyto fw probe [flags], or tyto --version"

var errUsage = &exit.Error{Kind: exit.Usage}

// Main runs the tyto command line with args, writing to stdout and stderr, and returns the process exit code.
func Main(args []string, stdout, stderr io.Writer) int {
	return Run(context.Background(), args, os.Environ(), os.Stdin, stdout, stderr)
}

// Run is Main on the given context, environment (as os.Environ lists it) and standard input: a command that serves or
// records stops as it does on a signal when ctx ends.
func Run(ctx context.Context, args, environ []string, stdin io.Reader, stdout, stderr io.Writer) int {
	// A completion request's parse errors repeat what was typed, which may be a secret; Cobra writes them to the
	// process's standard error itself.
	if len(args) > 0 && (args[0] == cobra.ShellCompRequestCmd || args[0] == cobra.ShellCompNoDescRequestCmd) {
		null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
		if err != nil {
			return int(exit.Internal)
		}
		saved := os.Stderr
		os.Stderr, stderr = null, io.Discard
		defer func() {
			os.Stderr = saved
			null.Close()
		}()
	}
	root := newRoot(environ)
	root.SetArgs(args)
	root.SetIn(stdin)
	root.SetOut(stdout)
	root.SetErr(stderr)
	cmd, err := root.ExecuteContextC(ctx)
	// Cobra's own errors at the root, for a word that names no command, are untyped.
	if e := (*exit.Error)(nil); err != nil && cmd == root && !errors.As(err, &e) {
		err = errUsage
	}
	if errors.Is(err, errUsage) {
		fmt.Fprintln(stderr, usage)
	}
	return exit.Code(err)
}

// newRoot is the command tree, run with the environment environ lists.
func newRoot(environ []string) *cobra.Command {
	root := &cobra.Command{
		Use:               "tyto",
		Long:              usage,
		SilenceErrors:     true,
		SilenceUsage:      true,
		CompletionOptions: cobra.CompletionOptions{DisableDefaultCmd: true},
		// Cobra's own --version would answer whatever follows it; --version prints the version alone, and only a bare
		// tyto prints help: a word that names no command, a --, or --version set false is a usage error.
		RunE: func(cmd *cobra.Command, args []string) error {
			if v, _ := cmd.Flags().GetBool("version"); v && len(args) == 0 {
				if _, err := fmt.Fprintln(cmd.OutOrStdout(), version.String()); err != nil {
					failed := &exit.Error{Kind: exit.Internal, Err: err}
					exit.Report(cmd.ErrOrStderr(), "tyto", failed)
					return failed
				}
				return nil
			}
			if len(args) > 0 || cmd.ArgsLenAtDash() >= 0 || cmd.Flags().Changed("version") {
				return errUsage
			}
			return cmd.Help()
		},
	}
	root.Flags().Bool("version", false, "print the version of this build")
	root.SetHelpCommand(helpCommand(root))
	root.SetFlagErrorFunc(func(*cobra.Command, error) error { return errUsage })
	for _, t := range tools(environ) {
		root.AddCommand(t.command(environ))
	}
	root.AddCommand(completionCommand())
	return root
}

// tools are tyto's commands, which the references are drawn from too.
func tools(environ []string) []tool {
	return []tool{captureTool(environ), recordTool(environ), serveTool(environ), roostTool(environ), fwTool(environ)}
}

// helpCommand is Cobra's, but a topic that names no command is a usage error.
func helpCommand(root *cobra.Command) *cobra.Command {
	return &cobra.Command{
		Use:   "help [command]",
		Short: "Help about any command",
		Long: "Help provides help for any command in the application.\n" +
			"Simply type tyto help [path to command] for full details.",
		ValidArgsFunction: func(_ *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
			cmd, rest, err := root.Find(args)
			if err != nil || len(rest) > 0 {
				return nil, cobra.ShellCompDirectiveNoFileComp
			}
			var verbs []string
			for _, c := range cmd.Commands() {
				if c.IsAvailableCommand() && strings.HasPrefix(c.Name(), toComplete) {
					verbs = append(verbs, c.Name()+"\t"+c.Short)
				}
			}
			return verbs, cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(_ *cobra.Command, args []string) error {
			cmd, rest, err := root.Find(args)
			if err != nil || len(rest) > 0 {
				return errUsage
			}
			cmd.InitDefaultHelpFlag()
			return cmd.Help()
		},
	}
}

// completionCommand is Cobra's completion for the unix shells alone.
func completionCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "completion",
		Short: "Generate the autocompletion script for bash, zsh or fish",
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				return errUsage
			}
			return cmd.Help()
		},
	}
	for _, sh := range []struct {
		name string
		gen  func(root *cobra.Command, w io.Writer) error
	}{
		{"bash", func(root *cobra.Command, w io.Writer) error { return root.GenBashCompletionV2(w, true) }},
		{"zsh", func(root *cobra.Command, w io.Writer) error { return root.GenZshCompletion(w) }},
		{"fish", func(root *cobra.Command, w io.Writer) error { return root.GenFishCompletion(w, true) }},
	} {
		cmd.AddCommand(&cobra.Command{
			Use:   sh.name,
			Short: "Generate the autocompletion script for " + sh.name,
			RunE: func(cmd *cobra.Command, args []string) error {
				if len(args) > 0 {
					return errUsage
				}
				return sh.gen(cmd.Root(), cmd.OutOrStdout())
			},
		})
	}
	return cmd
}
