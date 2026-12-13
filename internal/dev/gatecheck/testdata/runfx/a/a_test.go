// SPDX-License-Identifier: BSD-3-Clause

package a

import "testing"

func TestStub(t *testing.T) {
	t.Run("T-GCX-001", func(t *testing.T) {})
	t.Run("T-GCX-002", func(t *testing.T) { t.Error("wrong bytes") })
	t.Run("T-GCX-003", func(t *testing.T) { t.Skip("PENDING: waits on capture") })
	t.Run("T-GCX-004", func(t *testing.T) { t.Skip("needs root") })
	t.Run("T-GCX-005", func(t *testing.T) {
		t.Run("idle", func(t *testing.T) {})
		t.Run("expired", func(t *testing.T) { t.Skip("PENDING: session timeout") })
	})
	t.Run("T-GCX-006", func(t *testing.T) {
		t.Run("table", func(t *testing.T) { t.Skip("not on this OS") })
	})
	t.Run("T-GCX-007", func(t *testing.T) {})
	t.Run("T-GCX-007", func(t *testing.T) {})
	t.Run("T-GCX-011", func(t *testing.T) { t.Error("fails here, passes in package b") })
	t.Run("T-GCX-009", func(t *testing.T) { t.Log("PENDING is only a word here") })
	t.Run("T-GCX-012", func(t *testing.T) {
		t.Run("pending", func(t *testing.T) { t.Skip("PENDING: later") })
		t.Run("failing", func(t *testing.T) { t.Error("broken") })
	})
	t.Run("T-GCX-013", func(t *testing.T) {
		t.Run("skipped", func(t *testing.T) { t.Skip("not on this OS") })
		t.Run("pending", func(t *testing.T) { t.Skip("PENDING: later") })
	})
	t.Run("T-GCX-014", func(t *testing.T) { t.Skip("waits on capture, PENDING later") })
	t.Run("T-GCX-015", func(t *testing.T) {
		t.Log("PENDING noted in a log line")
		t.Skip("needs root")
	})
}

func TestUnrelated(t *testing.T) {
	t.Run("contains T-GCX-020 but is not a case", func(t *testing.T) {})
	t.Run("T-GCX-020x", func(t *testing.T) {})
	t.Run("see T-GCX-021", func(t *testing.T) {})
}

func TestOtherGrammars(t *testing.T) {
	t.Run("T-GCZ9-001", func(t *testing.T) {})
	t.Run("GCXR-50", func(t *testing.T) {})
}
