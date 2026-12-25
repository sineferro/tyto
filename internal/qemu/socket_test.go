// SPDX-License-Identifier: BSD-3-Clause

package qemu

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sineferro/roost/testing/testkit"
)

func TestMaxSocket(t *testing.T) {
	// A short directory of its own: the test's may already be too long for a socket.
	dir, err := os.MkdirTemp("", "s")
	testkit.Must(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	at := func(n int) string { return filepath.Join(dir, strings.Repeat("s", n-len(dir)-1)) }
	ln, err := net.Listen("unix", at(MaxSocket))
	if err != nil {
		t.Fatalf("a socket whose path is at the bound: %v", err)
	}
	ln.Close()
	if ln, err := net.Listen("unix", at(MaxSocket+1)); err == nil {
		ln.Close()
		t.Error("a socket whose path is one byte past the bound was bound")
	}
}
