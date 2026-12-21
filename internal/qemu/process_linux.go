// SPDX-License-Identifier: BSD-3-Clause

package qemu

import "syscall"

// attrs puts the child in a process group of its own, so that a terminal's interrupt does not reach it, and has the
// kernel kill it when the thread that started it ends.
func attrs() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
}
