// SPDX-License-Identifier: BSD-3-Clause

//go:build !linux

package unixsocket

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sineferro/roost/testing/testkit"
)

// The socket is made its owner's alone, in a place no one else may enter, before it is linked at its path.
func TestSocketLinkedOnceItsOwners(t *testing.T) {
	dir := testkit.SocketDir(t)
	testkit.Must(t, os.Chmod(dir, 0o755))
	linked := 0
	link = func(at, path string) error {
		fi, err := os.Stat(at)
		testkit.Must(t, err)
		in, err := os.Stat(filepath.Dir(at))
		testkit.Must(t, err)
		if fi.Mode().Perm() != 0o600 || in.Mode().Perm()&0o077 != 0 {
			t.Errorf("the socket was linked as %v, from a directory of mode %v", fi.Mode(), in.Mode())
		}
		linked++
		return os.Link(at, path)
	}
	t.Cleanup(func() { link = os.Link })
	ln, err := ListenOwned(filepath.Join(dir, "a.sock"))
	testkit.Must(t, err)
	testkit.Must(t, ln.Close())
	if linked != 1 {
		t.Errorf("the socket was linked %d times, want once", linked)
	}
}

// A path that would fit a socket address is refused when the place it is bound in first would not.
func TestSocketBindingPlaceTooLong(t *testing.T) {
	t.Parallel()
	dir := testkit.SocketDir(t)
	deep := filepath.Join(dir, strings.Repeat("d", sunPath-tempSocket-len(dir)))
	testkit.Must(t, os.Mkdir(deep, 0o700))
	if path := filepath.Join(deep, "s"); len(path) > sunPath {
		t.Fatalf("the path is %d bytes, want one that fits", len(path))
	}
	if ln, err := ListenOwned(filepath.Join(deep, "s")); err == nil {
		ln.Close()
		t.Error("a socket whose binding place is too long was bound")
	}
	if left, err := os.ReadDir(deep); err != nil || len(left) != 0 {
		t.Errorf("the refusal left %v (%v)", left, err)
	}
}
