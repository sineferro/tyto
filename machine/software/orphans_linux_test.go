// SPDX-License-Identifier: BSD-3-Clause

package software

import (
	"os"
	"os/exec"
	"slices"
	"syscall"
	"testing"

	"github.com/sineferro/libhootl/testing/await"
	"github.com/sineferro/tyto/machine/backend"
)

// A process of another user, as sudo leaves one, refuses the kill. Only root can make one, so the kill is told to refuse.
func TestEndOrphansRefused(t *testing.T) {
	var pids []int
	for range 3 {
		c := exec.Command("sleep", "1000")
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = c.Process.Kill()
			_ = c.Wait()
		})
		pids = append(pids, c.Process.Pid)
	}
	refuses := pids[1]
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		endOrphans(func(pid int, s syscall.Signal) error {
			if pid == refuses {
				return syscall.EPERM
			}
			return syscall.Kill(pid, s)
		})
	}()
	await.Within(t, ended, "the end, with a child that refuses its kill,")
	if got := children(); !slices.Equal(got, []int{refuses}) {
		t.Errorf("the children %v are left, want %d alone", got, refuses)
	}
}

// One that got away may hold the console open for as long as it likes.
func TestProgramConsoleHeldOpen(t *testing.T) {
	h := begun(t, "echo $$; read line")
	held, err := os.OpenFile("/proc/"+line(t, h.console)+"/fd/1", os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		h.order(backend.Kill)
	}()
	await.Within(t, ended, "the program's end")
}

// limited has this process open no file more until the test's end or the call of what it returns.
func limited(t *testing.T) func() {
	t.Helper()
	var was syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &was); err != nil {
		t.Fatal(err)
	}
	restore := func() { _ = syscall.Setrlimit(syscall.RLIMIT_NOFILE, &was) }
	t.Cleanup(restore)
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &syscall.Rlimit{Cur: 0, Max: was.Max}); err != nil {
		t.Fatal(err)
	}
	return restore
}

func TestProgramNoFiles(t *testing.T) {
	h := opened(t, script(t, ""))
	restore := limited(t)
	h.order(backend.Handover)
	restore()
	if got, want := await.Within(t, h.crashes, "the crash"), "it could not be run: too many open files"; got != want {
		t.Errorf("it ended with %q, want %q", got, want)
	}
}
