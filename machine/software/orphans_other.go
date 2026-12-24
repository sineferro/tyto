// SPDX-License-Identifier: BSD-3-Clause

//go:build !linux

package software

import "syscall"

// The orphans below a process are given to it on Linux only here, though other systems may have a way of their own.
func adopt() {}

func endOrphans(func(int, syscall.Signal) error) {}
