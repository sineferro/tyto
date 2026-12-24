// SPDX-License-Identifier: BSD-3-Clause

package record

import (
	"context"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
)

// A read that is not sent, past the auth-failure limit or with the run stopping, takes no number of the trace's,
// which no line would hold.
func TestUnsentRoleReadTakesNoNumber(t *testing.T) {
	tm, err := NewTemplater(nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, row := range map[string]struct {
		header  string
		limit   bool
		stopped bool
	}{
		"Basic past the limit":  {header: "Authorization", limit: true},
		"a token, run stopping": {header: "X-Auth-Token", stopped: true},
	} {
		ctx, cancel := context.WithCancel(context.Background())
		if row.stopped {
			cancel()
		}
		s := &server{p: &Proxy{}, clk: clock.NewDriven(time.Unix(0, 0)), tm: tm, authLimit: row.limit, roleCtx: ctx}
		r := &roleReader{s: s, cred: cred{name: row.header, value: "v"}}
		if _, ok := r.get(AccountsPath); ok || s.seq.Load() != 0 {
			t.Errorf("%s: ok %v after %d numbers taken, want the read ended and none", name, ok, s.seq.Load())
		}
		cancel()
	}
}
