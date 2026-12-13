// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package version

import "github.com/sineferro/tyto/testing/hooks/stamp"

func hooked(v string) string { return stamp.Version(v) }
