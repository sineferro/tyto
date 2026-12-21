// SPDX-License-Identifier: BSD-3-Clause

//go:build !linux

package qemu

import "syscall"

// attrs puts the child in a process group of its own, so that a terminal's interrupt does not reach it. The kernel is asked to
// kill a child with its parent on Linux alone, so here the child outlives a process that crashes or is ended by a signal it
// does not take.
func attrs() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setpgid: true} }
