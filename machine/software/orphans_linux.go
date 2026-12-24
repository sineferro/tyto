// SPDX-License-Identifier: BSD-3-Clause

package software

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"
)

// adopt has the kernel give this process every process below it whose parent ends.
func adopt() { _ = unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0) }

// endOrphans ends every process below this one, each generation's end giving it the next. One that refuses the kill, as another
// user's process does, is left running with what is below it, and not waited for.
func endOrphans(kill func(int, syscall.Signal) error) {
	var refused []int
	for {
		pids := slices.DeleteFunc(children(), func(pid int) bool { return slices.Contains(refused, pid) })
		if len(pids) == 0 {
			return
		}
		for _, pid := range pids { // each is our own child and not yet waited for, so its number is no other's
			if kill(pid, syscall.SIGKILL) != nil {
				refused = append(refused, pid)
				continue
			}
			_, _ = syscall.Wait4(pid, nil, 0, nil)
		}
	}
}

// children are the processes whose parent is this one.
func children() []int {
	stats, _ := filepath.Glob("/proc/[0-9]*/stat")
	var pids []int
	for _, name := range stats {
		b, err := os.ReadFile(name)
		if err != nil {
			continue // it has gone
		}
		// The name, in parentheses, may hold any byte; the state and the parent follow it.
		f := bytes.Fields(b[bytes.LastIndexByte(b, ')')+1:])
		if len(f) > 1 && string(f[1]) == strconv.Itoa(os.Getpid()) {
			if pid, err := strconv.Atoi(filepath.Base(filepath.Dir(name))); err == nil {
				pids = append(pids, pid)
			}
		}
	}
	return pids
}
