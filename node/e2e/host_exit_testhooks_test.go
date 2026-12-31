// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks && linux

package e2e_test

import (
	"bufio"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/internal/command"
	"github.com/sineferro/tyto/machine/vm"
	"github.com/sineferro/tyto/node"
	"github.com/sineferro/tyto/testing/guest"
)

const childEnv = "TYTO_TEST_HOST_CHILD"

// locked is the child's standard output, which its serve and the guest's console both write.
type locked struct {
	mu sync.Mutex
}

func (l *locked) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return os.Stdout.Write(b)
}

// TestHostServeChild is tyto serve run as a process of its own, by the tests that stop one: its arguments are the ones
// the variable gives, one to a line, its guest's reports are written after its own lines, and a line "panic" on its
// standard input makes a goroutine of it panic. It does nothing where the variable is not set.
func TestHostServeChild(t *testing.T) {
	args := os.Getenv(childEnv)
	if args == "" {
		t.Skip("run by the tests that stop a process")
	}
	out := &locked{}
	node.TapHosts(func(int) *vm.Tap {
		return &vm.Tap{Out: devNull{}, Console: func(b []byte) { _, _ = out.Write(b) }}
	})
	go func() {
		sc := bufio.NewScanner(os.Stdin)
		for sc.Scan() {
			if sc.Text() == "panic" {
				panic("a goroutine of the process")
			}
		}
	}()
	os.Exit(command.Run(context.Background(), strings.Split(args, "\n"), os.Environ(), os.Stdin, out, os.Stderr))
}

type devNull struct{}

func (devNull) Write(b []byte) (int, error) { return len(b), nil }

// tytoServe is a running tyto serve of the levels machine, its host in the program, its output read.
type tytoServe struct {
	cmd   *exec.Cmd
	in    io.WriteCloser
	lines chan string
	pid   int // the process of the host
}

func startChild(t *testing.T, qemu string, img guest.Image) *tytoServe {
	t.Helper()
	cfg := withHost(t, levelRig(t, "levels", levelsDisks()...), qemu, img)
	settings := filepath.Join(t.TempDir(), "vm.yaml")
	testkit.Must(t, os.WriteFile(settings, []byte("qemu: "+qemu+"\nmemory: 512\ndirectory: "+cfg.Host.Directory+"\n"), 0o600))
	roost := machines.Crafted(t, levelsDisks()...)
	args := strings.Join([]string{"serve", "--roost", roost, "--platform", "levels", "--bundle", "b1",
		"--addr", testkit.Loopback(), "--admin-addr", testkit.Loopback(), "--vm", settings}, "\n")
	cmd := exec.Command(os.Args[0], "-test.run=^TestHostServeChild$")
	cmd.Env = append(os.Environ(), childEnv+"="+args, "TYTO_ADMIN_TOKEN="+adminSecret)
	pipe, err := cmd.StdoutPipe()
	testkit.Must(t, err)
	in, err := cmd.StdinPipe()
	testkit.Must(t, err)
	testkit.Must(t, cmd.Start())
	c := &tytoServe{cmd: cmd, lines: make(chan string, 64)}
	c.in = in
	go func() {
		sc := bufio.NewScanner(pipe)
		for sc.Scan() {
			c.lines <- sc.Text()
		}
		close(c.lines)
	}()
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
		if c.pid != 0 && !gone(c.pid) {
			_ = syscall.Kill(c.pid, syscall.SIGKILL)
			t.Errorf("the host's process %d was left running", c.pid)
		}
	})
	c.pid = c.running(t)
	return c
}

// running waits for the guest of the child to say it is up, and gives the process that runs it: the one child of the child.
func (c *tytoServe) running(t *testing.T) int {
	t.Helper()
	for {
		select {
		case line, ok := <-c.lines:
			if !ok {
				t.Fatal("the process ended before its guest was up")
			}
			if strings.Contains(line, "@@guest ready") {
				return c.hostProcess(t)
			}
		case <-time.After(failsafe):
			t.Fatal("the guest was never up")
		}
	}
}

// hostProcess is the child's one child process.
func (c *tytoServe) hostProcess(t *testing.T) int {
	t.Helper()
	tasks, err := filepath.Glob("/proc/" + strconv.Itoa(c.cmd.Process.Pid) + "/task/*/children")
	testkit.Must(t, err)
	var pids []string
	for _, f := range tasks {
		b, err := os.ReadFile(f)
		if err == nil {
			pids = append(pids, strings.Fields(string(b))...)
		}
	}
	if len(pids) != 1 {
		t.Fatalf("the process has %d children, want the host's one", len(pids))
	}
	pid, err := strconv.Atoi(pids[0])
	testkit.Must(t, err)
	return pid
}

// A process of tyto that is stopped, however it is, leaves no process of the program behind.
func TestHostProcessEnds(t *testing.T) {
	qemu, img := realHost(t)
	t.Run("T-HOST-017", func(t *testing.T) { stopped(t, qemu, img) })
}

func stopped(t *testing.T, qemu string, img guest.Image) {
	for name, c := range map[string]struct {
		stop func(*testing.T, *tytoServe)
		ends func(*os.ProcessState) bool // how the process ended
	}{
		"SIGTERM": {func(t *testing.T, c *tytoServe) { testkit.Must(t, c.cmd.Process.Signal(syscall.SIGTERM)) },
			func(s *os.ProcessState) bool { return s.ExitCode() == 0 }},
		"SIGKILL": {func(t *testing.T, c *tytoServe) { testkit.Must(t, c.cmd.Process.Kill()) },
			func(s *os.ProcessState) bool { return s.Sys().(syscall.WaitStatus).Signal() == syscall.SIGKILL }},
		"a panic": {func(t *testing.T, c *tytoServe) {
			_, err := io.WriteString(c.in, "panic\n")
			testkit.Must(t, err)
		},
			func(s *os.ProcessState) bool { return s.ExitCode() == 2 }},
	} {
		t.Run(name, func(t *testing.T) {
			host := startChild(t, qemu, img)
			c.stop(t, host)
			_ = host.cmd.Wait()
			if !c.ends(host.cmd.ProcessState) {
				t.Errorf("the process ended as %v", host.cmd.ProcessState)
			}
			exited(t, host.pid)
		})
	}
}
