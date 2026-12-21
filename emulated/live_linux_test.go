// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package emulated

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
	"time"

	"github.com/sineferro/tyto/clock"
)

func init() { children["orphan"] = orphanMain }

type orphanConf struct{ QEMU, Image, Directory string }

// orphanMain is the parent that the test kills: it runs a controller on the real emulator, says so once the firmware writes
// to its console, and waits to be killed.
func orphanMain() {
	var conf orphanConf
	b, err := os.ReadFile(os.Args[0] + ".json")
	if err == nil {
		err = json.Unmarshal(b, &conf)
	}
	rec := sdkRecipeOf()
	if err != nil || rec == nil {
		os.Exit(9)
	}
	wrote := make(chan struct{})
	cfg := Config{QEMU: conf.QEMU, Directory: conf.Directory, Image: conf.Image, Recipe: rec,
		MACs: map[string][6]byte{"eth0": macOne}, Addr: "127.0.0.1:0", Clock: clock.Real(), Log: os.Stderr, Tell: func(Word) {}}
	cfg.onConsole = func([]byte) {
		select {
		case <-wrote:
		default:
			close(wrote)
		}
	}
	c, err := Open(cfg)
	if err != nil {
		os.Exit(9)
	}
	c.Start()
	<-wrote
	os.Stdout.WriteString("running\n")
	select {}
}

// childrenOf are the processes whose parent is pid.
func childrenOf(pid int) []int {
	ents, _ := os.ReadDir("/proc")
	var out []int
	for _, e := range ents {
		n, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		b, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		// pid (comm) state ppid ...: the name may hold spaces and brackets, so read from its last bracket.
		rest := string(b[strings.LastIndexByte(string(b), ')')+1:])
		if f := strings.Fields(rest); len(f) > 1 && f[1] == strconv.Itoa(pid) {
			out = append(out, n)
		}
	}
	return out
}

func TestLiveParentKilled(t *testing.T) {
	t.Run("T-EMUC-013", func(t *testing.T) {
		qemu, image := liveSettings(t)
		// What the parent leaves orphaned comes to us, so that we can wait for it and know it is gone.
		if _, _, e := syscall.RawSyscall(syscall.SYS_PRCTL, 36, 1, 0); e != 0 { // PR_SET_CHILD_SUBREAPER
			t.Skipf("no subreaper: %v", e)
		}
		root := t.TempDir()
		self, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		parent := filepath.Join(root, "orphan")
		if err := os.Symlink(self, parent); err != nil {
			t.Fatal(err)
		}
		conf, _ := json.Marshal(orphanConf{QEMU: qemu, Image: image, Directory: filepath.Join(root, "bmc")})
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
		line := make(chan string, 1)
		go func() { s, _ := bufio.NewReader(out).ReadString('\n'); line <- s }()
		select {
		case s := <-line:
			if s != "running\n" {
				t.Fatal("the parent did not run the emulator")
			}
		case <-time.After(liveSlack):
			_ = cmd.Process.Kill()
			t.Fatal("the parent's emulator wrote nothing to its console")
		}
		pids := childrenOf(cmd.Process.Pid)
		if len(pids) == 0 {
			t.Fatal("the parent has no child")
		}
		for _, pid := range pids {
			t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
		}
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		for _, pid := range pids {
			var status syscall.WaitStatus
			if _, err := syscall.Wait4(pid, &status, 0, nil); err != nil {
				t.Fatal(err)
			}
			if !status.Signaled() || status.Signal() != syscall.SIGKILL {
				t.Errorf("process %d ended with %v, not by a kill", pid, status)
			}
		}
	})
}
