// SPDX-License-Identifier: BSD-3-Clause

package clocktest

import (
	"time"

	"github.com/sineferro/tyto/clock"
)

// Shifted is base read by later, or earlier for a negative by, running at base's rate. An instant a timer is armed at
// is one of the shifted reading. The value on a timer's channel is base's reading, not the shifted one.
func Shifted(base clock.Clock, by time.Duration) clock.Clock { return shifted{base, by} }

// The base is not embedded, so that a method added to Clock cannot pass through unshifted.
type shifted struct {
	base clock.Clock
	by   time.Duration
}

func (s shifted) Now() time.Time                                  { return s.base.Now().Add(s.by) }
func (s shifted) After(d time.Duration) <-chan time.Time          { return s.base.After(d) }
func (s shifted) NewTimer(d time.Duration) clock.Timer            { return s.base.NewTimer(d) }
func (s shifted) AfterFunc(d time.Duration, f func()) clock.Timer { return s.base.AfterFunc(d, f) }
func (s shifted) NewTimerAt(at time.Time) clock.Timer             { return s.base.NewTimerAt(at.Add(-s.by)) }
func (s shifted) AfterFuncAt(at time.Time, f func()) clock.Timer {
	return s.base.AfterFuncAt(at.Add(-s.by), f)
}
