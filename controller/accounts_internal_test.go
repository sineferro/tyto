// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"encoding/json"
	"testing"
	"time"
)

func TestPolicyReadsOneStore(t *testing.T) {
	kept := func(threshold, duration string) []StoredValue {
		return []StoredValue{{Place: Place{accountService, "/AccountLockoutThreshold"}, Value: json.RawMessage(threshold)},
			{Place: Place{accountService, "/AccountLockoutDuration"}, Value: json.RawMessage(duration)}}
	}
	reads := 0
	tb := &table{captured: map[string]int{}}
	tb.kept = func() []StoredValue {
		reads++
		if reads > 1 {
			return kept("2", "10") // a write landed after the first read
		}
		return kept("5", "600")
	}
	if p := tb.policy(); p.threshold != 5 || p.duration != 600*time.Second {
		t.Errorf("policy read threshold %d, duration %v, want the store as it stood when the read began", p.threshold,
			p.duration)
	}
}
