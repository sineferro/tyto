// SPDX-License-Identifier: BSD-3-Clause

package operator_test

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/pins"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/view/fault"
	"github.com/sineferro/tyto/view/https"
)

var rewrite = flag.Bool("update", false, "rewrite the testdata golden files")

// faultRows are listed faults whose fields hold the zero values, empty values and nil slices an encoder may treat
// differently.
type faultRows struct{ rows []fault.Listed }

func (f faultRows) Add(x fault.Fault) (fault.Listed, error) {
	return fault.Listed{ID: 0, Fault: x, Added: noon}, nil
}
func (f faultRows) List() []fault.Listed { return f.rows }
func (f faultRows) Clear(int) error      { return nil }
func (f faultRows) ClearAll()            {}

// responses is one request per operation that answers a body, each against a backend whose values hold zero numbers,
// an empty given body, an empty window, nil lists, markup characters and bytes that are not UTF-8.
func responses() (reqs []struct{ method, path, body string }, b operator.Backend) {
	at := time.Date(2026, 3, 4, 5, 6, 7, 123456789, time.UTC)
	b = operator.Backend{
		Validity: func() operator.Validity {
			return operator.Validity{
				Mode:        operator.Mode{Run: "R-replay"},
				Unvalidated: []operator.Unvalidated{{Controller: "bmc", Key: "<k&>", Why: "none"}},
				Pins: []pins.Pin{{Target: pins.Target{Controller: "bmc", Path: "/s", Pointer: "/A"},
					Value: json.RawMessage(`{"a": 1.50}`), At: at}},
				Unknown:      0,
				Uncalibrated: []operator.Uncalibrated{{Controller: "bmc"}},
				Fixtures:     []operator.Fixture{{Controller: "bmc", Level: "1", Taken: at, Age: "1h0m0s"}},
				Unmodelled:   []controller.UnmodelledWrite{{Method: "PATCH", Path: "/s", Property: "P", Count: 2}},
				Unlisted:     3,
				Dropped:      4,
				Divergences: []operator.Divergence{{Kind: "zero"},
					{Kind: operator.ExpandBounds, Count: 5, Where: "w", What: "x", From: "f"}},
				Failures: []operator.Failure{{Kind: "panic", Unit: "admin", Marker: "crash-1", At: at}},
			}
		},
		Requests: func() ([]controller.LogEntry, error) {
			return []controller.LogEntry{
				{Method: "GET", Path: "/a\xffb", RawQuery: "q=<&>", Auth: "none", At: at, Done: at},
				{Method: "POST", Path: "/p", Status: 201, At: at, Done: at, Fault: "reset", Pinned: true},
			}, nil
		},
		Clock: &steered{now: at, scale: 1.5},
		Faults: faultRows{rows: []fault.Listed{
			{ID: 1, Added: at, Fault: https.Fault{Kind: https.Status, Rule: fault.Rule{Probability: 1}, Code: 503,
				Body: https.GivenBody, Given: []byte{}}},
			{ID: 2, Added: at, Applied: 2, Holding: 1, Fault: https.Fault{Kind: https.Truncate,
				Rule: fault.Rule{Probability: 0.5}}},
			{ID: 3, Added: at, Fault: https.Fault{Kind: https.Hang, Rule: fault.Rule{Probability: 1, After: time.Second},
				Bytes: -1}},
			{ID: 4, Added: at, Fault: https.Fault{Kind: https.Latency, Rule: fault.Rule{Probability: 1, For: time.Hour},
				Delay: time.Minute}},
		}},
	}
	reqs = []struct{ method, path, body string }{
		{"GET", "/admin/v1/status", ""},
		{"GET", "/admin/v1/requests", ""},
		{"GET", "/admin/v1/clock", ""},
		{"POST", "/admin/v1/clock/advance", `{"by":"1s"}`},
		{"POST", "/admin/v1/clock/scale", `{"scale":2}`},
		{"GET", "/admin/v1/protocol/faults", ""},
		{"POST", "/admin/v1/protocol/faults/add", `{"kind":"reset"}`},
	}
	return reqs, b
}

func TestResponseEncoding(t *testing.T) {
	t.Run("T-MODEL-088", func(t *testing.T) {
		reqs, b := responses()
		h := handler(secret, b)
		var got strings.Builder
		for _, r := range reqs {
			w := send(h, r.method, r.path, r.body)
			fmt.Fprintf(&got, "%s %s\n%d %s\n%s\n", r.method, r.path, w.Code, w.Header().Get("Content-Type"), w.Body.String())
		}
		const golden = "testdata/responses.golden"
		if *rewrite {
			if err := os.WriteFile(golden, []byte(got.String()), 0o644); err != nil {
				t.Fatal(err)
			}
			return
		}
		want, err := os.ReadFile(golden)
		if err != nil {
			t.Fatal(err)
		}
		if got.String() != string(want) {
			t.Errorf("the responses differ from %s:\n%s\nwant\n%s", golden, got.String(), want)
		}
	})
}
