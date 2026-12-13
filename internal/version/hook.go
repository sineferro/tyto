// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package version

func hooked(v string) string { return v }
