// SPDX-License-Identifier: BSD-3-Clause

// Command tyto runs the tools, capture and record, serves simulated nodes, makes and checks roosts, and probes firmware.
package command

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"sync"

	"github.com/spf13/cobra"

	"github.com/sineferro/libhootl/api/ended"
	"github.com/sineferro/libhootl/process/watch"
	"github.com/sineferro/roost/program/cli"
	"github.com/sineferro/roost/program/commands"
	"github.com/sineferro/tyto/serve"
)

// usage is the line of all that tools offer.
func usage(tools []cli.Tool) string {
	line := "usage: "
	for _, t := range tools {
		if t.Run != nil {
			line += "tyto " + t.Use + " [flags], "
		}
		var verbs []string
		for _, s := range t.Sub {
			verb, _, _ := strings.Cut(s.Use, " ")
			verbs = append(verbs, verb)
		}
		if len(verbs) > 0 {
			line += "tyto " + t.Use + " " + strings.Join(verbs, "|") + " [flags], "
		}
	}
	return line + "or tyto --version"
}

// Main runs the tyto command line with args, writing to stdout and stderr, and returns the process exit code.
func Main(args []string, stdout, stderr io.Writer) int {
	return Run(context.Background(), args, os.Environ(), os.Stdin, stdout, stderr)
}

// Run is Main on the given context, environment (as os.Environ lists it) and standard input: a command that serves or
// records stops as it does on a signal when ctx ends.
func Run(ctx context.Context, args, environ []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return cli.Run(ctx, newRoot(environ), args, stdin, stdout, stderr)
}

// newRoot is tyto's command tree, run with the environment environ lists.
func newRoot(environ []string) *cobra.Command {
	root := cli.New(serve.Program, usage(tools()), tools(), environ)
	root.Long += "\n\n" + watch.Help("tyto")
	return root
}

// Watched is Main for watch.Run, which takes TYTO_TELL, so it is made before. Only where somebody is told is stderr not the
// file itself to what tyto starts: its last line is the error then.
func Watched() func() (int, error) {
	told := os.Getenv("TYTO_TELL") != ""
	return func() (int, error) {
		if !told {
			return Main(os.Args[1:], os.Stdout, os.Stderr), nil
		}
		last := &lastLine{to: os.Stderr}
		code := Main(os.Args[1:], os.Stdout, last)
		return code, last.failure(code)
	}
}

// lastLine writes to to, and keeps the last line that was written, as far as a message of an end takes it.
type lastLine struct {
	to   io.Writer
	mu   sync.Mutex
	line []byte
	over bool // the line has ended, so that the next byte begins another
}

func (l *lastLine) Write(p []byte) (int, error) {
	l.mu.Lock()
	for _, b := range p {
		if b == '\n' {
			l.over = true
			continue
		}
		if l.over {
			l.line, l.over = l.line[:0], false
		}
		if len(l.line) < ended.MaxError {
			l.line = append(l.line, b)
		}
	}
	l.mu.Unlock()
	return l.to.Write(p)
}

// failure is the error with which a run of exit code code ended, nil for code 0.
func (l *lastLine) failure(code int) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if code == 0 || len(l.line) == 0 {
		return nil
	}
	return errors.New(string(l.line))
}

// tools are tyto's commands, which the references are drawn from too.
func tools() []cli.Tool {
	return append(commands.Tools(), serveTool(), roostTool(), fwTool())
}
