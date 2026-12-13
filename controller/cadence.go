// SPDX-License-Identifier: BSD-3-Clause

package controller

import "time"

// phaseOf is the offset into each interval of every at which an entry captured at captured refreshes: its seconds
// since the Unix epoch, floored, modulo every, a whole number of seconds. phaseOf and lastRefresh panic when every
// is under a second.
func phaseOf(captured time.Time, every time.Duration) time.Duration {
	return time.Duration(mod(captured.Unix(), interval(every))) * time.Second
}

// lastRefresh is the latest refresh of an entry of phase at or before t.
func lastRefresh(t time.Time, every, phase time.Duration) time.Time {
	s := t.Unix()
	return time.Unix(s-mod(s-int64(phase/time.Second), interval(every)), 0).UTC()
}

// interval is every in seconds; one under a second is the caller's error, as a non-positive one is time.NewTicker's.
func interval(every time.Duration) int64 {
	if every < time.Second {
		panic("controller: a report interval under a second")
	}
	return int64(every / time.Second)
}

func mod(a, b int64) int64 { return (a%b + b) % b }
