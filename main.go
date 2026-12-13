// SPDX-License-Identifier: BSD-3-Clause

// Command tyto runs the tools, capture, record and sanitize, serves simulated nodes, and makes and checks roosts.
package main

import (
	"os"

	"github.com/sineferro/tyto/internal/cli/command"
)

func main() {
	os.Exit(command.Main(os.Args[1:], os.Stdout, os.Stderr))
}
