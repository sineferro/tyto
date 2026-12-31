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
	pids := []int{pid}
	if underReaper { // it leads the group of the program, and is left to us too
		reaper, err := syscall.Getpgid(pid)
		if err != nil || reaper == pid {
			t.Fatalf("the program %d is in the group %d, %v", pid, reaper, err)
		}
		pids = append(pids, reaper)
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	for _, ours := range pids {
		var status syscall.WaitStatus
		if _, err := syscall.Wait4(ours, &status, 0, nil); err != nil {
			t.Fatal(err)
		}
		if !status.Signaled() || status.Signal() != syscall.SIGKILL {
			t.Errorf("the process %d ended with %v, not by a kill", ours, status)
		}
	}
	if err := syscall.Kill(pid, 0); err != syscall.ESRCH {
		t.Errorf("the program is still there: %v", err)
	}
}
