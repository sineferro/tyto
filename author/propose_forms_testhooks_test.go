// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package author

import (
	"strings"
	"testing"
)

func TestFormedBodyNotDecoded(t *testing.T) {
	t.Run("T-ROOST-061", func(t *testing.T) {
		calls := 0
		was := decodeBody
		t.Cleanup(func() { decodeBody = was })
		decodeBody = func(b []byte) (Map, bool) { calls++; return was(b) }
		if _, notes := formedBody([]byte(`{"a":"` + strings.Repeat("x", 4<<10) + `"}`)); len(notes) != 1 || calls != 0 {
			t.Errorf("a body over 4 KiB: %v after %d decodes, want judged before any", notes, calls)
		}
	})
}
