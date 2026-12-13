// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"testing"
	"time"

	"github.com/sineferro/tyto/capture"
)

func TestResumeCapsNeverLower(t *testing.T) {
	b, out := partial(t)
	for name, lower := range map[string]func(*capture.Run){
		"requests": func(r *capture.Run) { r.Limits.MaxRequests-- },
		"runtime":  func(r *capture.Run) { r.Limits.MaxRuntime -= time.Second },
	} {
		t.Run("a run handed a lower "+name+" cap is refused", func(t *testing.T) {
			refusedResume(t, b, copyCapture(t, out), lower)
		})
	}
	t.Run("a run handed the caps in force goes on", func(t *testing.T) {
		resumedSends(t, b, copyCapture(t, out), nil)
	})
}
