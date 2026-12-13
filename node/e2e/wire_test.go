// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"testing"

	rf "github.com/sineferro/tyto/internal/redfish"

	"github.com/sineferro/tyto/internal/wire"
)

// fetchWith sends method on target with the account's credentials and the extra headers hs, and returns the answer
// as it came off the wire.
func fetchWith(t *testing.T, r *replay, method, target string, hs ...wire.Header) *wire.Response {
	t.Helper()
	return r.send(t, r.request(method, target, hs))
}

// servedLiteral is the literal at pointer in the body r serves at path, which must answer 200.
func servedLiteral(t *testing.T, r *replay, path, pointer string) string {
	t.Helper()
	got := r.fetch(t, "GET", path)
	if got.Status != 200 {
		t.Fatalf("GET %s = %d %s", path, got.Status, got.Body)
	}
	at, err := rf.Locate(got.Body, pointer)
	if err != nil {
		t.Fatalf("%s holds nothing at %s: %s", path, pointer, got.Body)
	}
	return string(got.Body[at.Start:at.End])
}
