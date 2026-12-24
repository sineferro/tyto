// SPDX-License-Identifier: BSD-3-Clause

package qemu

import "syscall"

// MaxSocket is the longest path a unix socket has on this system, its closing NUL left out.
const MaxSocket = len(syscall.RawSockaddrUnix{}.Path) - 1
