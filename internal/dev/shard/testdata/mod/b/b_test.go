// SPDX-License-Identifier: BSD-3-Clause

package b

import "testing"

func TestBroken(t *testing.T) { t.Error("broken on purpose") }

func TestFine(t *testing.T) {}
