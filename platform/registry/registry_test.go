// SPDX-License-Identifier: BSD-3-Clause

package registry

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

func TestBase(t *testing.T) {
	t.Run("the vendored registry is the file the source note names", func(t *testing.T) {
		sum := sha256.Sum256(base)
		if got := hex.EncodeToString(sum[:]); got != "227ea15ce0b44a514c22666b5516c782a32c17b75a5d7eaa1d9c17b002f2cd44" {
			t.Fatalf("registry digest %s", got)
		}
	})
	t.Run("a named message carries its text, resolution and severity", func(t *testing.T) {
		m := Base()["PropertyMissing"]
		if m.Text != "The property '%1' is a required property and must be included in the request." ||
			m.Resolution == "" || m.Severity != "Warning" {
			t.Fatalf("message %+v", m)
		}
	})
}

func TestLookup(t *testing.T) {
	if m, ok := Lookup("PropertyMissing"); !ok || m != Base()["PropertyMissing"] {
		t.Errorf("Lookup = %+v, %v; want the message Base gives", m, ok)
	}
	if m, ok := Lookup("NoSuchMessage"); ok || m != (Message{}) {
		t.Errorf("a name the registry lacks: %+v, %v; want none", m, ok)
	}
}
