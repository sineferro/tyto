// SPDX-License-Identifier: BSD-3-Clause

package operator

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sineferro/tyto/view/fault"
	"github.com/sineferro/tyto/view/https"
	"github.com/sineferro/tyto/view/ipmi"
)

func TestListedFaults(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	got, err := json.Marshal(listed([]fault.Listed{
		{ID: 2, Added: at, Applied: 4, Holding: 1, Fault: https.Fault{Kind: https.Status, Method: "GET", Path: "/a",
			Rule: fault.Rule{Probability: 0.5, Count: 9, After: time.Second, For: time.Minute}, Code: 503, RetryAfter: "5",
			Body: https.GivenBody, Given: []byte("x")}},
		{ID: 3, Added: at, Fault: https.Fault{Kind: https.Hang, Rule: fault.Rule{Probability: 1}, Bytes: -1}},
		{ID: 4, Added: at, Fault: https.Fault{Kind: https.Latency, Rule: fault.Rule{Probability: 1}, Delay: 2 * time.Second}},
		{ID: 5, Added: at, Applied: 1, Fault: ipmi.Fault{Kind: ipmi.FaultCode, NetFn: new(uint8), Command: new(uint8(1)),
			Rule: fault.Rule{Probability: 1, Count: 2}}},
		{ID: 6, Added: at, Fault: ipmi.Fault{Kind: ipmi.FaultTruncate, NetFn: new(uint8(6)), Rule: fault.Rule{Probability: 1}}},
		{ID: 7, Added: at, Fault: ipmi.Fault{Kind: ipmi.FaultLatency, Rule: fault.Rule{Probability: 1, For: time.Minute},
			Delay: time.Second}},
		{ID: 8, Added: at, Fault: ipmi.Fault{Kind: ipmi.FaultDrop, Rule: fault.Rule{Probability: 1}}},
	}))
	const want = `[{"id":2,"kind":"status","method":"GET","path":"/a","probability":0.5,"count":9,` +
		`"window":{"after":"1s","for":"1m0s"},"status":503,"retryAfter":"5","body":"given","given":"x",` +
		`"added":"2026-03-04T05:06:07Z","applied":4,"holding":1},` +
		`{"id":3,"kind":"hang","probability":1,"added":"2026-03-04T05:06:07Z","applied":0,"holding":0},` +
		`{"id":4,"kind":"latency","probability":1,"delay":"2s","added":"2026-03-04T05:06:07Z","applied":0,"holding":0},` +
		`{"id":5,"kind":"ipmi-code","netFn":0,"command":1,"probability":1,"count":2,"code":0,` +
		`"added":"2026-03-04T05:06:07Z","applied":1,"holding":0},` +
		`{"id":6,"kind":"ipmi-truncate","netFn":6,"probability":1,"bytes":0,` +
		`"added":"2026-03-04T05:06:07Z","applied":0,"holding":0},` +
		`{"id":7,"kind":"ipmi-latency","probability":1,"window":{"for":"1m0s"},"delay":"1s",` +
		`"added":"2026-03-04T05:06:07Z","applied":0,"holding":0},` +
		`{"id":8,"kind":"ipmi-drop","probability":1,"added":"2026-03-04T05:06:07Z","applied":0,"holding":0}]`
	if err != nil || string(got) != want {
		t.Errorf("listed as %s, %v; want %s", got, err, want)
	}
	if got, _ := json.Marshal(listed(nil)); string(got) != "[]" {
		t.Errorf("no faults listed as %s, want []", got)
	}
}
