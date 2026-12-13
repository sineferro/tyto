// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package main

import (
	"strings"
	"testing"

	"github.com/sineferro/tyto/testing/hooks/stamp"
)

func TestSummary(t *testing.T) {
	defer stamp.OnVersion("")
	gates := gatesFile(t, "GCX ./p: T-GCX-001..003\n")
	for _, build := range []string{"v1.2.0-ae54678", "v1.3.0-1234567"} {
		stamp.OnVersion(build)
		for name, c := range map[string]struct {
			args  []string
			input string
			code  int
			want  string
		}{
			"checked":       {[]string{gates}, passing, 1, "2 of 3 gate cases passed"},
			"input refused": {[]string{gates}, "FAIL\tp [build failed]\n", 1, refusedInput},
			"usage error":   {[]string{"-suite", "NOPE", gates}, passing, 2, usageError},
		} {
			code, out, _ := runGate(c.args, c.input)
			lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
			if want := "gatecheck " + build + ": " + c.want; code != c.code || lines[len(lines)-1] != want {
				t.Errorf("built as %s, %s: exit %d, stdout %q; want %d, its last line %q", build, name, code, out, c.code, want)
			}
		}
	}
}
