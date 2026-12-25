// SPDX-License-Identifier: BSD-3-Clause

package software

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"syscall"
)

// reaperArg is the first argument of a process that is a reaper, and the program's path the second.
const reaperArg = "--host-software-reaper"

// askEnd is what a reaper is told to ask its program to end, a byte of the pipe whose closing ends it.
const askEnd = "t"

// statusOff is how a program ended that turned its host off.
const statusOff = "status 0"

// unrun is how one ended that never began, with the system's word for why.
const unrun = "it could not be run"

// Reaper plays the reaper if this process was started as one, and never returns then; otherwise it returns. Call it first in
// main, and in a TestMain of a test that runs a program through this package.
//
// The program leads a session and a group of its own, which the reaper is not in: what the program does to its whole group does
// not reach it. The reaper tells the program's process, and later how that ended. Once it has ended, or the pipe that the
// reaper's parent holds has, the reaper kills the group. A process that left the group is ended too on Linux, where the reaper
// has the kernel give it every process below it whose parent has gone. Elsewhere it is left running.
//
// Left running everywhere are a process of another user, as sudo starts one, which refuses the signals of this one, and what
// was never below the program, as a container is that a daemon runs at its request. So is a program whose reaper is killed from
// outside in the moment between its start and the word of its process.
func Reaper() {
	if len(os.Args) != 3 || os.Args[1] != reaperArg {
		return
	}
	const orders, tell = 3, 4
	syscall.CloseOnExec(orders)
	syscall.CloseOnExec(tell)
	// A signal to every process of this binary's name is its parent's to answer, which ends the reaper by the pipe. Caught and
	// not ignored, as the program would inherit that.
	signal.Notify(make(chan os.Signal, 1), syscall.SIGHUP, syscall.SIGINT, syscall.SIGQUIT, syscall.SIGTERM)
	adopt()
	// Written with no os.File, which the collector would close: the pipe's end tells the parent that the reaper is gone.
	told := func(how string) { _, _ = syscall.Write(tell, []byte(how+"\n")) }
	path := os.Args[2]
	//nolint:gosec // the program is the one the user named
	p, err := os.StartProcess(path, []string{path}, &os.ProcAttr{Files: []*os.File{os.Stdin, os.Stdout, os.Stderr},
		Sys: &syscall.SysProcAttr{Setsid: true}})
	if err != nil {
		told(unrunFor(err))
		os.Exit(1)
	}
	told(strconv.Itoa(p.Pid))
	go func() {
		guard, b := os.NewFile(orders, "orders"), make([]byte, 1)
		for {
			if _, err := io.ReadFull(guard, b); err != nil {
				_ = p.Kill()
				return
			}
			_ = p.Signal(syscall.SIGTERM)
		}
	}()
	told(waitFor(p.Pid))
	// The group keeps its number for as long as it has a process. One that is empty has just lost it, too lately for the system
	// to have given it to another.
	_ = syscall.Kill(-p.Pid, syscall.SIGKILL)
	endOrphans(syscall.Kill)
	os.Exit(0)
}

// unrunFor is how a program ended that err kept from beginning. It takes the system's word alone, as err may name a path.
func unrunFor(err error) string {
	if errno, ok := errors.AsType[syscall.Errno](err); ok {
		return unrun + ": " + errno.Error()
	}
	return unrun
}

// waitFor returns how the process pid ended, and waits meanwhile for those that were given to the reaper.
func waitFor(pid int) string {
	for {
		var ws syscall.WaitStatus
		switch got, err := syscall.Wait4(-1, &ws, 0, nil); {
		case err == syscall.EINTR: //nolint:errorlint // a system call's own error is never wrapped
		case err != nil:
			return "unknown"
		case got == pid && ws.Signaled():
			return fmt.Sprintf("signal %d", ws.Signal())
		case got == pid:
			return fmt.Sprintf("status %d", ws.ExitStatus())
		}
	}
}
