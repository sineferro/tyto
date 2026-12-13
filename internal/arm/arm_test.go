// SPDX-License-Identifier: BSD-3-Clause

package arm_test

import (
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/arm"
)

var at = time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)

func TestLive(t *testing.T) {
	for _, c := range []struct {
		name string
		e    arm.Entry
		at   time.Duration
		want bool
	}{
		{"no window and attempts left", arm.Entry{Count: 2, Applied: 1}, time.Hour, true},
		{"attempts used up", arm.Entry{Count: 2, Applied: 2}, 0, false},
		{"no limit however many applied", arm.Entry{Applied: 99}, 0, true},
		{"before the window opens", arm.Entry{After: time.Minute}, time.Minute - 1, false},
		{"as the window opens", arm.Entry{After: time.Minute}, time.Minute, true},
		{"as the window shuts", arm.Entry{After: time.Minute, For: time.Minute}, 2 * time.Minute, false},
		{"just inside the window", arm.Entry{After: time.Minute, For: time.Minute}, 2*time.Minute - 1, true},
		{"a window that never shuts", arm.Entry{After: time.Minute}, 1000 * time.Hour, true},
	} {
		c.e.Added = at
		if got := c.e.Live(at.Add(c.at)); got != c.want {
			t.Errorf("%s: Live = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestWindowAndValid(t *testing.T) {
	if w := (arm.Entry{Count: 3}).Window(); w != nil {
		t.Errorf("an entry with no window reports %+v, want none", w)
	}
	if w := (arm.Entry{After: time.Minute}).Window(); w == nil || *w != (arm.Window{After: "1m0s"}) {
		t.Errorf("an entry opening after a minute reports %+v, want only After", w)
	}
	if w := (arm.Entry{For: 90 * time.Second}).Window(); w == nil || *w != (arm.Window{For: "1m30s"}) {
		t.Errorf("an entry open for 90s reports %+v, want only For", w)
	}
	if !(arm.Entry{Count: 1, After: 1, For: 1, Applied: 1}).Valid() {
		t.Error("an entry of positive members is not valid")
	}
	for _, e := range []arm.Entry{{Count: -1}, {After: -1}, {For: -1}, {Applied: -1}} {
		if e.Valid() {
			t.Errorf("%+v is valid", e)
		}
	}
}
