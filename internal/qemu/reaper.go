// SPDX-License-Identifier: BSD-3-Clause

package qemu

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"syscall"
)

// reaperArg is the first argument of a process that is a reaper, then the number of descriptors the program is to inherit,
// its path and its arguments. It is an argument and no variable of the environment, which the release build does not read.
const reaperArg = "--qemu-reaper"

// errUnstarted is the start of a program that its reaper could not start.
var errUnstarted = errors.New("qemu: the program did not start")

// self is this binary, found at the first start of a reaper and kept, so that every reaper of a run is the same binary.
var self = sync.OnceValues(os.Executable)

// reap has the program run under a reaper: this binary, run again, the leader of a group of its own, which starts the
// program in another group, the program's, with the descriptors it was given: ours, then the read end of a guard whose
// write end we keep, then the write end of a pipe it tells the program's start on. The guard ends however we do, a crash or
// a signal that is not taken included, and the reaper then ends the program's whole group, waits for the program and ends.
func (p *Process) reap() error {
	path, err := self()
	if err != nil {
		return err
	}
	cmd := p.Cmd
	guard, held, err := os.Pipe()
	if err != nil {
		return err
	}
	told, tell, err := os.Pipe()
	if err != nil {
		guard.Close()
		held.Close()
		return err
	}
	n := len(cmd.ExtraFiles)
	cmd.ExtraFiles = append(cmd.ExtraFiles, guard, tell)
	cmd.Args = append([]string{path, reaperArg, strconv.Itoa(n), cmd.Path}, cmd.Args[1:]...)
	cmd.Path = path
	p.guard, p.told = held, told
	return nil
}

// told reads what a reaper tells of the program's start, and closes the pipe: its process, or nothing if it did not start.
func told(f *os.File) (int, error) {
	defer f.Close()
	b, _ := io.ReadAll(io.LimitReader(f, 32))
	pid, err := strconv.Atoi(string(b))
	if err != nil || pid <= 0 {
		return 0, errUnstarted
	}
	return pid, nil
}

// Reaper plays the reaper if this process was started as one, and never returns then; otherwise it returns. Call it first
// in main, and in a TestMain of a test that runs a program through this package where there is a reaper.
//
// The program's group is killed only while the program is not yet waited for, so that its number is no other process's,
// and only once the guard has ended: a program that ends by itself is left, with what it leaves running, as on Linux. The
// reaper then ends with the program's status, 128 and the signal for one that a signal ended.
func Reaper() {
	if len(os.Args) < 2 || os.Args[1] != reaperArg {
		return
	}
	n, err := 0, error(nil)
	if len(os.Args) >= 4 {
		n, err = strconv.Atoi(os.Args[2])
	}
	// A reaper is started as the leader of a group of its own; a process that was not is not one of ours.
	if len(os.Args) < 4 || err != nil || n < 0 || syscall.Getpgrp() != syscall.Getpid() {
		os.Exit(2)
	}
	guard, tell := os.NewFile(uintptr(3+n), "guard"), os.NewFile(uintptr(4+n), "tell")
	syscall.CloseOnExec(3 + n)
	syscall.CloseOnExec(4 + n)
	cmd := exec.Command(os.Args[3], os.Args[4:]...) //nolint:gosec // the program is the one the user named
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	for i := range n {
		cmd.ExtraFiles = append(cmd.ExtraFiles, os.NewFile(uintptr(3+i), "inherited"))
	}
	if err := cmd.Start(); err != nil {
		os.Stderr.WriteString("the program did not start\n")
		os.Exit(127)
	}
	for _, f := range cmd.ExtraFiles {
		f.Close() // the streams end with the program, not with us
	}
	_, _ = tell.WriteString(strconv.Itoa(cmd.Process.Pid))
	tell.Close()
	_, _ = io.Copy(io.Discard, guard) // nothing is ever written: it returns at the end of the pipe
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	os.Exit(status(cmd.Wait()))
}

// status is the exit status a reaper takes from its program's end.
func status(err error) int {
	if err == nil {
		return 0
	}
	ee, ok := errors.AsType[*exec.ExitError](err)
	if !ok {
		return 1
	}
	if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return ee.ExitCode()
}
