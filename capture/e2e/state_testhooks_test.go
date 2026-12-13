// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"path/filepath"
	"reflect"
	"testing"
)

func init() { stateResume = keptOnResume }

func keptOnResume(t *testing.T) {
	withCredentials(t)
	b := serveMockup(t, nil)
	out := filepath.Join(t.TempDir(), "out")
	killedChild(t, nil, "journal", 9, cliArgs(t, "https://"+b.Addr(), "plat", "--out", out, "--auth", "basic",
		"--no-probes", "--pass2-delay", "0s", "--max-requests", "100", "--interval", "0s",
		"--state", "psu2-pulled", "--unit", "u1")...)
	if got := captured(t, out).States; !reflect.DeepEqual(got, []string{"psu2-pulled"}) {
		t.Fatalf("the first run's capture.json records states %v, want psu2-pulled", got)
	}
	if got := captured(t, out).Unit; got != "u1" {
		t.Fatalf("the first run's capture.json records unit %q, want u1", got)
	}
	commandRefused(t, b, out, "--unit", "u1")
	commandRefused(t, b, out, "--unit", "u2")
	commandRefused(t, b, out, "--state", "psu2-pulled")
	commandRefused(t, b, out, "--state", "fan3-failed")
	resumed := copyCapture(t, out)
	if got := command(t, "--target", "https://"+b.Addr(), "--resume", resumed); got.code != 10 {
		t.Fatalf("a resume exited %d, want 10 at the first run's request cap (stderr %q)", got.code, got.stderr)
	}
	if got := captured(t, resumed).States; !reflect.DeepEqual(got, []string{"psu2-pulled"}) {
		t.Errorf("the resumed capture.json records states %v, want psu2-pulled", got)
	}
	if got := captured(t, resumed).Unit; got != "u1" {
		t.Errorf("the resumed capture.json records unit %q, want u1", got)
	}
}
