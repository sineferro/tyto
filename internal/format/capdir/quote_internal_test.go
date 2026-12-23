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

// TestDecodeNeverQuotesInput holds that a line the decoder refuses is refused in fixed words, as the checks refuse
// one: the JSON library's own words quote member names, numbers, times and bytes of what it read.
func TestDecodeNeverQuotesInput(t *testing.T) {
	for name, line := range map[string]string{
		"an unknown member":   `{"seq":1,"SECRET-VALUE":1}`,
		"a number too large":  `{"seq":98765432109876543210987}`,
		"a time":              `{"start":"SECRET-VALUE"}`,
		"a byte out of place": "{\"seq\":1\x01}",
		"a control character": "{\"phase\":\"SECRET\x01VALUE\"}",
	} {
		var into struct {
			Seq   int       `json:"seq"`
			Start time.Time `json:"start"`
			Phase string    `json:"phase"`
		}
		err := decode([]byte(line), &into)
		switch {
		case err == nil:
			t.Errorf("%s: accepted", name)
		case strings.Contains(err.Error(), "SECRET"), strings.Contains(err.Error(), "98765"),
			strings.Contains(err.Error(), "\x01"), strings.Contains(err.Error(), `\x01`):
			t.Errorf("%s: an error that quotes the input: %v", name, err)
		}
	}
}
