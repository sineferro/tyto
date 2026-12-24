// SPDX-License-Identifier: BSD-3-Clause

package qemutest

import "testing"

func TestQuickExit(t *testing.T) {
	for _, c := range []struct{ given, want string }{
		{"", "atexit_sleep_ms=0"},
		{"halt_on_error=1", "halt_on_error=1 atexit_sleep_ms=0"},
		{"atexit_sleep_ms=500", "atexit_sleep_ms=500 atexit_sleep_ms=0"},
	} {
		if got := quickExit(c.given); got != c.want {
			t.Errorf("quickExit(%q) = %q, want %q", c.given, got, c.want)
		}
	}
}
