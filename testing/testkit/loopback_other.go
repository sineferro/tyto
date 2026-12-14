// SPDX-License-Identifier: BSD-3-Clause

//go:build !linux

package testkit

// Loopback is a listen address, port 0, on 127.0.0.1: the other unix systems configure no other loopback address.
func Loopback() string { return "127.0.0.1:0" }
