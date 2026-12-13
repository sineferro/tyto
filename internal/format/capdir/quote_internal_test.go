// SPDX-License-Identifier: BSD-3-Clause

package capdir

import (
	"strings"
	"testing"
	"time"
)

// TestChecksNeverQuoteInput holds that a refusal of a line says what is wrong in fixed words: the value that was
// wrong is a BMC's text, or a capture directory's, and an error that carried it would carry it into a log.
func TestChecksNeverQuoteInput(t *testing.T) {
	const bad = "SECRET-VALUE"
	utc := time.Time{}.UTC()
	for name, err := range map[string]error{
		"a logout":      checkCapture(Capture{Start: utc, End: utc, Logout: bad}),
		"a stop":        checkCapture(Capture{Start: utc, End: utc, Logout: logouts[0], Stop: bad}),
		"a pass2 mode":  checkCapture(Capture{Start: utc, End: utc, Logout: logouts[0], Pass2: bad}),
		"a link action": checkLink(Link{Action: bad}),
		"a link rule":   checkLink(Link{Action: "skipped", Rule: bad}),
		"a probe":       checkProbe(Probe{ID: "p", Outcome: bad}),
		"a phase":       checkRequest(Request{Seq: 1, Phase: bad}),
		"a body":        checkRequest(Request{Seq: 1, Phase: "crawl", Body: &Body{File: "../" + bad, Len: 1}}),
		"a reason":      checkVolatile(Volatile{Resources: []Refetch{{URL: "/", First: 1, Second: 2, Reason: bad}}}),
		"a change kind": checkVolatile(Volatile{Resources: []Refetch{{URL: "/", First: 1, Second: 2, Compared: true,
			Status: 200, Changes: []Change{{Kind: bad, Pointer: "/a"}}, Capped: new(bool), ETagChanged: new(bool),
			LengthChanged: new(bool)}}}),
		"a stale logout": checkRuns([]Run{{Start: utc, Stop: "done"},
			{Start: utc, Stop: "done", StaleLogout: []string{bad}}}, false),
	} {
		if err == nil {
			t.Errorf("%s: accepted", name)
		} else if strings.Contains(err.Error(), bad) {
			t.Errorf("%s: an error that quotes the input: %v", name, err)
		}
	}
}
