// SPDX-License-Identifier: BSD-3-Clause

package operator

import (
	"net/http"
	"testing"
)

// Only an answer of a success takes a body: an answer that writes no status at all takes none.
func TestServedAnswer(t *testing.T) {
	t.Parallel()
	a := Act{Name: "x", Method: http.MethodPost, Path: "/admin/v1/x"}
	writes := func(codes ...int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			for _, c := range codes {
				w.WriteHeader(c)
			}
		}
	}
	for name, c := range map[string]struct {
		h    http.HandlerFunc
		want error
	}{
		"a 204":                    {writes(http.StatusNoContent), nil},
		"a body with no status":    {func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("{}")) }, nil},
		"a 400":                    {writes(http.StatusBadRequest), ErrBody},
		"a status after the first": {writes(http.StatusNoContent, http.StatusConflict), nil},
		"nothing written":          {writes(), ErrBody},
	} {
		if got := served(c.h, a, []byte("{}")); got != c.want {
			t.Errorf("%s: served = %v, want %v", name, got, c.want)
		}
	}
}
