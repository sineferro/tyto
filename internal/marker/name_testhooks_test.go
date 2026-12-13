// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package marker_test

import (
	"testing"

	"github.com/sineferro/tyto/internal/marker"
	"github.com/sineferro/tyto/testing/hooks/stamp"
)

func TestName(t *testing.T) {
	defer stamp.OnVersion("")
	for _, build := range []string{"ae54678-dirty"} {
		stamp.OnVersion(build)
		for tool, name := range map[marker.Tool]string{
			marker.Capture: "tyto capture", marker.Record: "tyto record",
			marker.Fixtures: "tyto fixtures", marker.Sanitize: "tyto sanitize",
		} {
			if got := tool.Name(); got != name+" "+build {
				t.Errorf("built as %s: %s is named %q, want %q", build, name, got, name+" "+build)
			}
		}
	}
}
