// SPDX-License-Identifier: BSD-3-Clause

package roosttools_test

import (
	"bytes"
	"context"
	"io"
	"os"
	"testing"

	"github.com/sineferro/tyto/internal/cli"
	"github.com/sineferro/tyto/internal/cli/roosttools"
	"github.com/sineferro/tyto/internal/config"
	"github.com/sineferro/tyto/testing/testkit"
)

// TestMain keeps the caller's TYTO_ variables from the runs of Main.
func TestMain(m *testing.M) { os.Exit(testkit.Isolated(m.Run)) }

// Main runs the commands that need no node, and no other, as a program named tyto has them.
func Main(args []string, stdout, stderr io.Writer) int {
	return Run(context.Background(), args, os.Environ(), nil, stdout, stderr)
}

func Run(ctx context.Context, args, environ []string, stdin io.Reader, stdout, stderr io.Writer) int {
	tools := append(roosttools.Tools(), cli.Tool{Use: "roost", Sub: []cli.Tool{roosttools.Init()}})
	root := cli.New(config.Program{Name: "tyto", Env: "TYTO_"}, "", tools, environ)
	return cli.Run(ctx, root, args, stdin, stdout, stderr)
}

// runWith runs tyto with the environment given, as name=value pairs, and returns the exit code and standard error.
func runWith(t *testing.T, environ []string, args ...string) (code int, stderr string) {
	t.Helper()
	var out, errs bytes.Buffer
	code = Run(context.Background(), args, environ, nil, &out, &errs)
	return code, errs.String()
}

func staleLine(name, path string) string {
	return path + ": " + name + " is set, and " + path + " reads no such variable: unset it\n"
}
