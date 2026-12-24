// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"bytes"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/sineferro/roost/testing/testkit"
)

func TestShellUploadSeen(t *testing.T) {
	// The image manager watches its directory for files closed after writing, and for nothing else.
	dir := t.TempDir()
	images := filepath.Join(dir, "images")
	testkit.Must(t, os.Mkdir(images, 0o700))
	fd, err := syscall.InotifyInit1(syscall.IN_NONBLOCK | syscall.IN_CLOEXEC)
	testkit.Must(t, err)
	defer syscall.Close(fd)
	_, err = syscall.InotifyAddWatch(fd, images, syscall.IN_CLOSE_WRITE)
	testkit.Must(t, err)
	body := []byte("image")
	part, placed := filepath.Join(dir, "part"), filepath.Join(images, "up.tar")
	testkit.Must(t, shellUpload(t.Context(), localShell(len(body)), part, placed, body))
	events := make([]byte, 1024)
	n, err := syscall.Read(fd, events)
	if err != nil || !bytes.Contains(events[:n], []byte("up.tar\x00")) {
		t.Errorf("the placed file was not told of as written: %v", err)
	}
}
