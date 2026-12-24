// SPDX-License-Identifier: BSD-3-Clause

//go:build linux && !testhooks

package qemu

// reaped says whether a program is run under a reaper: not on Linux, where the kernel ends the program with its parent.
const reaped = false
