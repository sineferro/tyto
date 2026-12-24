// SPDX-License-Identifier: BSD-3-Clause

//go:build linux && !testhooks

package qemu

import (
	"bufio"
	"io"
	"os"
	"testing"
)

// On Linux the kernel ends a program with the thread that started it, so a program is this process's own child, with no
// reaper between.
func TestNoReaperOnLinux(t *testing.T) {
	p, children := New(os.Args[0], []string{"program"}, io.Discard)
	go p.Run(children)
	<-p.Started
	t.Cleanup(p.Kill)
	if p.Err != nil {
		t.Fatalf("the program did not start: %v", p.Err)
	}
	line, err := bufio.NewReader(p.Monitor).ReadString('\n')
	if err != nil {
		t.Fatalf("the monitor: %v", err)
	}
	if got := parse(t, line); got.parent != os.Getpid() {
		t.Errorf("the program's parent is %d, not this process, %d", got.parent, os.Getpid())
	}
}
