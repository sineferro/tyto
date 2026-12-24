// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package credential

import (
	"bytes"
	"testing"

	"golang.org/x/crypto/scrypt"
)

// TestKeyCost pins the release build's key at scrypt's full cost: a lower one makes a guess at the password cheap.
func TestKeyCost(t *testing.T) {
	salt := []byte("a capture's salt, thirty-two b!!")
	want, err := scrypt.Key([]byte("fake-pass"), salt, 1<<15, 8, 1, 32)
	if err != nil {
		t.Fatal(err)
	}
	if got := NewKey("fake-pass", salt).mac(); !bytes.Equal(got, want) {
		t.Error("the key is not scrypt's at N = 2^15, r = 8, p = 1")
	}
	if NewKey("fake-pass", []byte("another salt")).mac() == nil || bytes.Equal(NewKey("other-pass", salt).mac(), want) {
		t.Error("the key does not depend on the password")
	}
}
