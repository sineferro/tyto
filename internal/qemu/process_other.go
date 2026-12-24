// SPDX-License-Identifier: BSD-3-Clause

//go:build !linux

package qemu

import "syscall"

// reaped says whether a program is run under a reaper: on every system but Linux, whose kernel ends a child with its parent.
const reaped = true

// attrs puts the child in a process group of its own, so that a terminal's interrupt does not reach it. The kernel is asked
// to kill a child with its parent on Linux alone, so elsewhere a reaper does it.
func attrs(bool) *syscall.SysProcAttr { return &syscall.SysProcAttr{Setpgid: true} }
