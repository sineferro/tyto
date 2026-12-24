// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package probe

// ReportAt is the report of a run whose furthest stage, and stage at the end, is at, with why it stopped and the
// emulator's last words.
func ReportAt(at Stage, stopped string, emulator []byte) *Report {
	return &Report{reached: []Reached{{Stage: at}}, end: at, stopped: stopped, emulator: emulator}
}
