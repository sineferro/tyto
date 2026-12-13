// SPDX-License-Identifier: BSD-3-Clause

package capturetest

import (
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// AskedWait is the wait a Retry-After of v asks for on an answer whose first Date is date, "" for none:
// digits alone as seconds, the largest duration when they overflow; an HTTP date less the Date, none for a
// date before it or with no Date that parses; any other form asks for none. Both are read as the wire
// reads a field, without the spaces and tabs around it.
func AskedWait(v, date string) time.Duration {
	v = strings.Trim(v, " \t")
	if v != "" && strings.Trim(v, "0123456789") == "" {
		if n, err := strconv.ParseUint(v, 10, 64); err == nil && n <= math.MaxInt64/uint64(time.Second) {
			return time.Duration(n) * time.Second
		}
		return math.MaxInt64
	}
	at, err := http.ParseTime(v)
	if err != nil {
		return 0
	}
	from, err := http.ParseTime(strings.Trim(date, " \t"))
	if err != nil {
		return 0
	}
	return max(0, at.Sub(from))
}
