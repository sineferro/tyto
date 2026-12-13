// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"net/http"
	"testing"
)

// A write the controller does not take is answered from the capture like any other request, with a real status: no
// write method and path, captured or not, is answered with the sentinel that says it was not taken.
func TestUntakenWriteAnswered(t *testing.T) {
	for _, f := range families {
		w := writeRigOn(t, f, familyTree())
		for _, c := range []struct{ method, path string }{
			{"POST", sys1 + "/not-captured"}, {"PATCH", sys1 + "/not-captured"}, {"PUT", sys1}, {"DELETE", sys1},
			{"POST", sys1},
		} {
			if got := w.write(c.method, c.path, `{}`); got.Status < http.StatusContinue || got.Status > 599 {
				t.Errorf("%s: %s %s = %d, want a real status", f.name, c.method, c.path, got.Status)
			}
		}
	}
}
