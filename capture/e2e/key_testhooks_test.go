// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"net/http"
	"testing"

	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/internal/credential"
	"github.com/sineferro/tyto/testing/stubbmc"
)

// Stretching a key is most of a short run's work, and only a run that may hold a session's token needs one: before the
// login goes out, so whatever answers it. It counts the keys of the process, so it runs alone.
func TestKeysStretched(t *testing.T) {
	refused := addRules(answer("POST", "/redfish/v1/SessionService/Sessions", 0, http.StatusUnauthorized, nil, ""))
	for _, c := range []struct {
		name  string
		serve func(*stubbmc.Script)
		edit  func(*capture.Run)
		exit  int
		want  int64
	}{
		{"Basic auth", nil, func(r *capture.Run) { r.Auth.Basic = true }, 0, 0},
		{"a session", nil, func(*capture.Run) {}, 0, 1},
		{"a login refused", refused, func(*capture.Run) {}, 11, 1},
	} {
		t.Run(c.name, inBubble(func(t *testing.T) {
			r, _ := newRun(t, serve(t, c.serve))
			c.edit(r)
			before := credential.Keys()
			res := complete(t, r)
			if n := credential.Keys() - before; n != c.want || res.sum.Exit != c.exit {
				t.Errorf("%v stretched %d keys, want exit %d and %d", res, n, c.exit, c.want)
			}
		}))
	}
}
