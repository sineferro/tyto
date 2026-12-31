// SPDX-License-Identifier: BSD-3-Clause

// Command tyto runs the tools, capture, record and sanitize, serves simulated nodes, and makes and checks roosts.
package main

import (
	"os"

	"github.com/sineferro/libhootl/process/group"
	"github.com/sineferro/roost/program/version"
	"github.com/sineferro/tyto/internal/command"
	"github.com/sineferro/tyto/machine/software"
)

// stamped is the version that a build gives with -ldflags -X; see scripts/version.sh.
var stamped string

func main() {
	group.Reaper() // before anything else: a reaper is this binary run again
	software.Reaper()
	version.Set(stamped)
	os.Exit(command.Main(os.Args[1:], os.Stdout, os.Stderr))
}
