// SPDX-License-Identifier: BSD-3-Clause

//go:build unix

package dirlock

import (
	"os"
	"syscall"
	"time"

	"github.com/sineferro/roost/clock"
)

// lockWait bounds the wait on a lock another holds. A brief foreign lock, such as a temp cleaner's as it walks the
// tree, is not a run holding the directory.
const lockWait = time.Second

// Lock takes a lock on the directory dir, exclusive or shared, waiting at most a second on clk while another holds it.
// The kernel drops it when the returned file is closed or the process ends.
func Lock(clk clock.Clock, dir string, exclusive bool) (*os.File, error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	fd, how := int(f.Fd()), syscall.LOCK_SH
	if exclusive {
		how = syscall.LOCK_EX
	}
	if err := syscall.Flock(fd, how|syscall.LOCK_NB); err != syscall.EWOULDBLOCK {
		if err != nil {
			f.Close()
			return nil, err
		}
		return f, nil
	}
	// Closing a file does not wake a flock blocked on it, so a lock given up on is let go of once granted.
	took, gaveUp := make(chan error), make(chan struct{})
	go func() {
		err := syscall.Flock(fd, how)
		for err == syscall.EINTR {
			err = syscall.Flock(fd, how)
		}
		granted(dir)
		select {
		case took <- err:
		case <-gaveUp:
			f.Close()
		}
	}()
	wait := clk.NewTimer(lockWait)
	defer wait.Stop()
	select {
	case err := <-took:
		if err != nil {
			f.Close()
			return nil, err
		}
		return f, nil
	case <-wait.C():
		close(gaveUp)
		return nil, syscall.EWOULDBLOCK
	}
}
