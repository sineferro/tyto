// SPDX-License-Identifier: BSD-3-Clause

package clock

import "time"

// Shifted is base read by later, or earlier for a negative by, running at base's rate. An instant a timer is armed at
// is one of the shifted reading. The value on a timer's channel is base's reading, not the shifted one.
func Shifted(base Clock, by time.Duration) Clock { return shifted{base, by} }

// The base is not embedded, so that a method added to Clock cannot pass through unshifted.
type shifted struct {
	base Clock
	by   time.Duration
}

func (s shifted) Now() time.Time                            { return s.base.Now().Add(s.by) }
func (s shifted) After(d time.Duration) <-chan time.Time    { return s.base.After(d) }
func (s shifted) NewTimer(d time.Duration) Timer            { return s.base.NewTimer(d) }
func (s shifted) AfterFunc(d time.Duration, f func()) Timer { return s.base.AfterFunc(d, f) }
func (s shifted) NewTimerAt(at time.Time) Timer             { return s.base.NewTimerAt(at.Add(-s.by)) }
func (s shifted) AfterFuncAt(at time.Time, f func()) Timer {
	return s.base.AfterFuncAt(at.Add(-s.by), f)
}
