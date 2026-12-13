// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"testing"
	"time"
)

func cadenceAt(t *testing.T, text string) time.Time {
	t.Helper()
	ts, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		t.Fatal(err)
	}
	return ts
}

func TestCadence(t *testing.T) {
	const every = 5 * time.Second
	t.Run("the phase is epoch seconds modulo the interval, floored to the tick", func(t *testing.T) {
		for text, want := range map[string]time.Duration{
			"2026-01-01T00:00:03.250+02:00": 3 * time.Second, // 1767218403.25
			"2025-12-31T22:00:03.999Z":      3 * time.Second,
			"2026-01-01T00:00:01Z":          time.Second, // 1767225601
			"2026-01-01T00:00:00.000+00:00": 0,
			"1969-12-31T23:59:58.5Z":        3 * time.Second, // floor -1.5 is -2
		} {
			if got := phaseOf(cadenceAt(t, text), every); got != want {
				t.Errorf("phaseOf(%s) = %v, want %v", text, got, want)
			}
		}
		if got := phaseOf(cadenceAt(t, "2026-01-01T00:00:03.250+02:00"), 7*time.Second); got != 6*time.Second {
			t.Errorf("phaseOf over 7s = %v, want 6s", got)
		}
	})
	t.Run("the last refresh is the latest at or before the instant", func(t *testing.T) {
		start := cadenceAt(t, "2026-03-04T05:06:00Z") // 1772600760, a multiple of 5
		for s, want := range map[int]int{3: 3, 4: 3, 7: 3, 8: 8, 2: -2} {
			got := lastRefresh(start.Add(time.Duration(s)*time.Second+250*time.Millisecond), every, 3*time.Second)
			if w := start.Add(time.Duration(want) * time.Second); !got.Equal(w) {
				t.Errorf("lastRefresh at +%d.25s = %v, want %v", s, got, w)
			}
		}
	})
	t.Run("an interval under a second is a caller's error, and panics", func(t *testing.T) {
		for _, every := range []time.Duration{0, -time.Second, 500 * time.Millisecond} {
			for name, f := range map[string]func(){
				"phaseOf":     func() { phaseOf(time.Unix(0, 0), every) },
				"lastRefresh": func() { lastRefresh(time.Unix(0, 0), every, 0) },
			} {
				func() {
					defer func() {
						if v := recover(); v == nil {
							t.Errorf("%s with an interval of %v did not panic", name, every)
						} else if _, runtime := v.(error); runtime {
							t.Errorf("%s with an interval of %v failed with %v, not the guard's own panic", name, every, v)
						}
					}()
					f()
				}()
			}
		}
	})
}
