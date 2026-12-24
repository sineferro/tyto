// SPDX-License-Identifier: BSD-3-Clause

// Command tyto runs the tools, capture and record, serves simulated nodes, makes and checks roosts, and probes firmware.
package command

import (
	"context"
	"io"
	"os"

	"github.com/spf13/cobra"

	"github.com/sineferro/roost/program/cli"
	"github.com/sineferro/roost/program/commands"
	"github.com/sineferro/roost/program/config"
)

const usage = "usage: tyto capture [flags], tyto capture sanitize|verify|tag [flags], tyto record [flags], " +
	"tyto record sanitize|verify|summarize|ipmi [flags], tyto serve [flags], " +
	"tyto roost init|check|scaffold|gaps|compare [flags], tyto fw probe [flags], or tyto --version"

// Main runs the tyto command line with args, writing to stdout and stderr, and returns the process exit code.
func Main(args []string, stdout, stderr io.Writer) int {
	return Run(context.Background(), args, os.Environ(), os.Stdin, stdout, stderr)
}

// Run is Main on the given context, environment (as os.Environ lists it) and standard input: a command that serves or
// records stops as it does on a signal when ctx ends.
func Run(ctx context.Context, args, environ []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return cli.Run(ctx, newRoot(environ), args, stdin, stdout, stderr)
}

// Program is tyto, to the commands that name it.
var Program = config.Program{Name: "tyto", Env: "TYTO_", Roost: "tyto roost"}

// newRoot is tyto's command tree, run with the environment environ lists.
func newRoot(environ []string) *cobra.Command { return cli.New(Program, usage, tools(), environ) }

// tools are tyto's commands, which the references are drawn from too.
func tools() []cli.Tool {
	return append(commands.Tools(), serveTool(), roostTool(), fwTool())
}
