// SPDX-License-Identifier: BSD-3-Clause

package nodetest_test

import (
	"net/http"
	"runtime"
	"strings"
	"testing"

	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/testing/testkit"
)

// stopped is a test that notes a fatal failure and stops there, as a test does, without failing the test it wraps.
type stopped struct {
	testing.TB
	fatal bool
}

func (s *stopped) Fatal(...any)          { s.fatal = true; runtime.Goexit() }
func (s *stopped) Fatalf(string, ...any) { s.fatal = true; runtime.Goexit() }

func TestStatusAt(t *testing.T) {
	for _, c := range []struct {
		status string
		fails  bool
	}{
		{`{"runValidity":{"source":[]}}`, false},
		{`{"run-validity":{"source":[]}}`, true},
		{`{}`, true},
	} {
		srv := testkit.Unstarted(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(c.status))
		}))
		srv.Start()
		got := &stopped{TB: t}
		var block map[string]string
		done := make(chan struct{})
		go func() {
			defer close(done)
			for k, v := range nodetest.StatusBlock(got, nodetest.TCPAdmin(strings.TrimPrefix(srv.URL, "http://"))) {
				block = map[string]string{k: string(v)}
			}
		}()
		nodetest.Within(t, done)
		srv.Close()
		if got.fatal != c.fails || !c.fails && block["source"] != "[]" {
			t.Errorf("StatusBlock of %s: failed %v with %v, want failed %v", c.status, got.fatal, block, c.fails)
		}
	}
}
