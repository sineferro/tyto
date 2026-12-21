// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"bufio"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/sineferro/tyto/machine/backend"
)

// A parent that is killed leaves no program behind: the tree is this test, the parent, and the fake that the parent runs.
func TestParentKilled(t *testing.T) {
	r := newRig(t)
	// What the parent leaves orphaned comes to us, so that we can wait for it and know it is gone.
	if _, _, e := syscall.RawSyscall(syscall.SYS_PRCTL, 36, 1, 0); e != 0 { // PR_SET_CHILD_SUBREAPER
		t.Skipf("no subreaper: %v", e)
	}
	conf, _ := json.Marshal(struct {
		Settings
		Directory string
	}{r.settings(), r.dir})
	parent := filepath.Join(r.root, "orphan")
	if err := os.Symlink(r.qemu, parent); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(parent+".json", conf, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(parent)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatal("the parent did not run a process")
	}
	pid, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	var status syscall.WaitStatus
	if _, err := syscall.Wait4(pid, &status, 0, nil); err != nil {
		t.Fatal(err)
	}
	// Under a reaper, the process is the reaper, which ends with the status of the program it killed.
	if underReaper && status.ExitStatus() != 128+int(syscall.SIGKILL) ||
		!underReaper && (!status.Signaled() || status.Signal() != syscall.SIGKILL) {
		t.Errorf("the process ended with %v, not by a kill", status)
	}
}

// A program's process that has ended is not waited for while the rest of its group runs: its number, by which the group is
// killed, could be another's by then.
func TestGroupKeepsItsNumber(t *testing.T) {
	r := newRig(t)
	r.wrapped(`"$fake" "$@" & exit 0`)
	v, err := Open(r.settings(), r.config())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(v.Close)
	<-r.next().Gone
	f := r.start(v, 1)
	v.mu.Lock()
	pid := v.cur.Pid
	v.mu.Unlock()
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		t.Fatalf("the script's process: %v", err)
	}
	defer unix.Close(fd)
	for {
		n, err := unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, int(failsafe.Milliseconds()))
		if err == unix.EINTR {
			continue
		}
		if err != nil || n == 0 {
			t.Fatalf("the script did not end: %v", err)
		}
		break
	}
	for range 100 {
		v.Do(order(backend.NMI, 1))
	}
	if len(f.Sync()) != 100 {
		t.Error("the program does not run")
	}
	if err := syscall.Kill(pid, 0); err != nil {
		t.Errorf("the number of the script's process is free: %v", err)
	}
}
