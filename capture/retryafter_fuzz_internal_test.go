// SPDX-License-Identifier: BSD-3-Clause

package capture

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/capture/capturetest"
	"github.com/sineferro/tyto/internal/wire"
)

// waitAsked is the wait a head of status code and fields asks for, the head whole or, when broken, the part read
// before it was found malformed.
func waitAsked(code int, fields []wire.Header, broken bool) time.Duration {
	head := &wire.Response{Status: code, Headers: fields}
	if broken {
		return retryAfter(reply{partial: head, err: wire.ErrMalformed})
	}
	return retryAfter(reply{resp: head})
}

// The wait a Retry-After asks for is the first field's alone, on a 503 or 429 only, whether the head came whole or
// is the part read before it broke.
func FuzzRetryAfter(f *testing.F) {
	imf := func(at time.Time) string { return at.Format(http.TimeFormat) }
	const rfc850 = "Monday, 02-Jan-06 15:04:05 GMT"
	past, ahead, soon := origin.AddDate(-3, 0, 0), origin.AddDate(2, 0, 0), origin.Add(time.Minute)
	later := func(at time.Time) time.Time { return at.Add(90 * time.Second) }
	for _, v := range [][3]string{
		{"120", "200", ""}, {"2", "", ""}, {imf(later(origin)), "", ""}, {later(origin).Format(rfc850), "", ""},
		{later(origin).Format(time.ANSIC), "40", ""}, {"+120", "40", ""}, {"15.5", "", ""},
		{"99999999999999999999", "", ""}, {"soon", "40", ""}, {"120s", "", ""}, {"", "120", ""}, {" 120", "", ""},
		{"120\t", "40", ""},
		{imf(later(past)), "", imf(past)}, {imf(later(ahead)), "", imf(ahead)},
		{later(past).Format(time.ANSIC), "", past.Format(rfc850)}, {later(past).Format(rfc850), "40", past.Format(time.ANSIC)},
		{imf(soon.Add(-10 * time.Second)), "", imf(soon)}, {"120", "", imf(past)}, {imf(later(soon)), "", "yesterday"},
		{imf(later(past)), "", " " + imf(past) + "\t"}, {imf(origin.AddDate(7000, 0, 0)), "", imf(past)},
	} {
		for _, status := range []uint8{0, 1, 2, 3} {
			f.Add(status, status == 1, v[0], v[1], v[2])
		}
	}
	f.Fuzz(func(t *testing.T, status uint8, broken bool, first, second, date string) {
		code := []int{503, 429, 500, 404}[status%4]
		fields := func(vs ...string) []wire.Header {
			var out []wire.Header
			if date != "" {
				out = append(out, wire.Header{Name: "Date", Value: strings.Trim(date, " \t")})
			}
			for _, v := range vs {
				out = append(out, wire.Header{Name: "Retry-After", Value: strings.Trim(v, " \t")})
			}
			return out
		}
		var want time.Duration
		if code == 503 || code == 429 {
			want = capturetest.AskedWait(first, date)
		}
		got := waitAsked(code, fields(first, second), broken)
		if alone := waitAsked(code, fields(first), broken); got != want || alone != want {
			t.Fatalf("a %d with Retry-After %q then %q and Date %q: %v, and %v with the first alone; want %v", code,
				first, second, date, got, alone, want)
		}
	})
}
