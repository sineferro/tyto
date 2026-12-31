// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package qemu

// reaped says whether a program runs under a reaper on Linux too, whose kernel ends the program with its parent.
const reaped = false
