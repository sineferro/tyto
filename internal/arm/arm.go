// SPDX-License-Identifier: BSD-3-Clause

// Package arm is what the operator's arming acts share: how many attempts an armed entry applies to, and the window of
// node time it applies in.
package arm

import "time"

// Window is an armed entry's window, as Go durations from when it was armed.
type Window struct {
	After string `json:"after,omitempty"`
	For   string `json:"for,omitempty"`
}

// Entry is the part of an armed entry that counts and times it: it applies to the next Count attempts, 0 for no limit,
// from After and for For after Added, 0 leaving the window open, and Applied is how many it has applied to.
type Entry struct {
	Count      int
	After, For time.Duration
	Added      time.Time
	Applied    int
}

// Valid says whether e holds nothing negative.
func (e Entry) Valid() bool { return e.Count >= 0 && e.After >= 0 && e.For >= 0 && e.Applied >= 0 }

// Live says whether e has attempts left and now is in its window.
func (e Entry) Live(now time.Time) bool {
	from := e.Added.Add(e.After)
	return (e.Count == 0 || e.Applied < e.Count) && !now.Before(from) && (e.For == 0 || now.Before(from.Add(e.For)))
}

// Window is e's window as a report gives it, none where it is always open.
func (e Entry) Window() *Window {
	if e.After == 0 && e.For == 0 {
		return nil
	}
	w := &Window{}
	if e.After != 0 {
		w.After = e.After.String()
	}
	if e.For != 0 {
		w.For = e.For.String()
	}
	return w
}
