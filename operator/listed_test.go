// SPDX-License-Identifier: BSD-3-Clause

package operator

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sineferro/tyto/view/https"
)

func TestListedFaults(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	got, err := json.Marshal(listed([]https.Listed{
		{ID: 2, Added: at, Applied: 4, Holding: 1, Fault: https.Fault{Kind: https.Status, Method: "GET", Path: "/a",
			Probability: 0.5,
			Count:       9, After: time.Second, For: time.Minute, Code: 503, RetryAfter: "5", Body: https.GivenBody,
			Given: []byte("x")}},
		{ID: 3, Added: at, Fault: https.Fault{Kind: https.Hang, Probability: 1, Bytes: -1}},
		{ID: 4, Added: at, Fault: https.Fault{Kind: https.Latency, Probability: 1, Delay: 2 * time.Second}},
	}))
	const want = `[{"id":2,"kind":"status","method":"GET","path":"/a","probability":0.5,"count":9,` +
		`"window":{"after":"1s","for":"1m0s"},"status":503,"retryAfter":"5","body":"given","given":"x",` +
		`"added":"2026-03-04T05:06:07Z","applied":4,"holding":1},` +
		`{"id":3,"kind":"hang","probability":1,"added":"2026-03-04T05:06:07Z","applied":0,"holding":0},` +
		`{"id":4,"kind":"latency","probability":1,"delay":"2s","added":"2026-03-04T05:06:07Z","applied":0,"holding":0}]`
	if err != nil || string(got) != want {
		t.Errorf("listed as %s, %v; want %s", got, err, want)
	}
	if got, _ := json.Marshal(listed(nil)); string(got) != "[]" {
		t.Errorf("no faults listed as %s, want []", got)
	}
}
