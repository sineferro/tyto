// SPDX-License-Identifier: BSD-3-Clause

// Package roosttools is the commands that need no node: capture, record, their children and roost init. It reaches nothing
// of a simulator, so that a command line of these alone links none; a program that has one adds its own to them.
package roosttools

import "github.com/sineferro/tyto/internal/cli"

// Tools are the commands of the tools that make and check captures and traces, which need no node.
func Tools() []cli.Tool { return []cli.Tool{captureTool(), recordTool()} }
