// SPDX-License-Identifier: BSD-3-Clause

//go:build unix

package dirlock

import (
	"os"
	"syscall"
	"time"

	"github.com/sineferro/roost/clock"
)

// lockWait bounds the wait on a lock another holds, asked for again every lockPoll. A brief foreign lock, such as a temp
// cleaner's as it walks the tree, is not a run holding the directory.
const (
	lockWait = time.Second
	lockPoll = 10 * time.Millisecond
)

// Lock takes a lock on the directory dir, exclusive or shared, waiting at most a second on clk while another holds it.
// The kernel drops it when the returned file is closed or the process ends.
func Lock(clk clock.Clock, dir string, exclusive bool) (*os.File, error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	how := syscall.LOCK_SH
	if exclusive {
		how = syscall.LOCK_EX
	}
	if err := wait(clk, int(f.Fd()), how); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// wait polls, since nothing wakes a flock that blocks: a wait given up on would go on, and hold the lock once granted.
func wait(clk clock.Clock, fd, how int) error {
	err := syscall.Flock(fd, how|syscall.LOCK_NB)
	if err != syscall.EWOULDBLOCK {
		return err
	}
	over := clk.NewTimer(lockWait)
	defer over.Stop()
	for err == syscall.EWOULDBLOCK {
		again := clk.NewTimer(lockPoll)
		select {
		case <-again.C():
			err = syscall.Flock(fd, how|syscall.LOCK_NB)
		case <-over.C():
			again.Stop()
			return err
		}
	}
	return err
}
