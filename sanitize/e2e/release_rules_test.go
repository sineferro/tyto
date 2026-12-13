// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package e2e_test

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestReleaseRules(t *testing.T) {
	t.Run("T-SAN-236", func(t *testing.T) {
		// A release build carries no test rule file: naming it is an unknown rule file to both tools.
		in := small(t, nil, jsonAt(sys, classify("SerialNumber", "RVSER23602")))
		const unknown = "tyto capture sanitize: rule file testvendor is unknown\n"
		r := runSanitize(t, "--in", in, "--out", filepath.Join(t.TempDir(), "out"), "--key", keyFile(t, testKey),
			"--rules", "testvendor")
		if r.code != 2 || !strings.HasSuffix(r.stderr, unknown) {
			t.Errorf("sanitize with the test rule file exited %d, said %q; want 2 and %q", r.code, r.stderr, unknown)
		}
		out, _ := sanitized(t, in, testKey)
		const verifyUnknown = "tyto capture verify: rule file testvendor is unknown\n"
		if v := runVerify(t, "--in", out, "--rules", "testvendor"); v.code != 2 || !strings.HasSuffix(v.stderr, verifyUnknown) {
			t.Errorf("verify with the test rule file exited %d, said %q; want 2 and %q", v.code, v.stderr, verifyUnknown)
		}
	})
}
