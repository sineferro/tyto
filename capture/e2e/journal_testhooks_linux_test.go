// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"bytes"
	"errors"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"
)

func init() {
	journalRenames = append(journalRenames, trip{"the journal is renamed into place, once at the start and after each line",
		inBubble(func(t *testing.T) {
			b := serve(t, nil)
			r := killable(t, b)
			seen := journalEvents(t, r.Out.Path)
			clean(t, driven(t, r, b))
			moved := 0
			for _, m := range seen() {
				switch {
				case m&unix.IN_MOVED_TO != 0:
					moved++
				case m&unix.IN_DELETE != 0:
				default:
					t.Errorf("the journal was written in place: inotify mask %#x", m)
				}
			}
			if moved != len(wholeRun(session1))+1 {
				t.Errorf("the journal was replaced %d times, want once at the start and once after each line, %d", moved,
					len(wholeRun(session1))+1)
			}
		})})
}

// journalEvents reports, in order, what happened to the file named journal in dir since it was called.
func journalEvents(t *testing.T, dir string) func() []uint32 {
	t.Helper()
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { unix.Close(fd) })
	mask := uint32(unix.IN_CREATE | unix.IN_MODIFY | unix.IN_CLOSE_WRITE | unix.IN_MOVED_TO | unix.IN_DELETE)
	if _, err := unix.InotifyAddWatch(fd, dir, mask); err != nil {
		t.Fatal(err)
	}
	var seen []uint32
	return func() []uint32 {
		buf := make([]byte, 1<<20)
		for {
			n, err := unix.Read(fd, buf)
			if errors.Is(err, unix.EAGAIN) {
				return seen
			}
			if err != nil {
				t.Fatal(err)
			}
			for off := 0; off+unix.SizeofInotifyEvent <= n; {
				ev := (*unix.InotifyEvent)(unsafe.Pointer(&buf[off]))
				name := buf[off+unix.SizeofInotifyEvent : off+unix.SizeofInotifyEvent+int(ev.Len)]
				if string(bytes.TrimRight(name, "\x00")) == "journal" {
					seen = append(seen, ev.Mask)
				}
				off += unix.SizeofInotifyEvent + int(ev.Len)
			}
		}
	}
}
