// SPDX-License-Identifier: BSD-3-Clause

// Command tyto runs the tools, capture, record and sanitize, serves simulated nodes, and makes and checks roosts.
package main

import (
	"os"

	"github.com/sineferro/tyto/internal/cli/command"
	"github.com/sineferro/tyto/internal/qemu"
)

func main() {
	qemu.Reaper() // before anything else: a reaper is this binary run again
	os.Exit(command.Main(os.Args[1:], os.Stdout, os.Stderr))
}
