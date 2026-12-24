// SPDX-License-Identifier: BSD-3-Clause

//go:build linux

package qemu

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// prompt bounds the waits on what has no event to wait on, such as a process that is no longer there, and on events that
// a broken reaper would never give, so that the break fails a test by what it names and not by the test's timeout.
const prompt = 5 * time.Second

// TestMain is the reaper, the program under it and the parent that is killed, as this binary is run again.
func TestMain(m *testing.M) {
	Reaper()
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "program":
			program()
		case "idle":
			select {}
		case "exits":
			os.Exit(3)
		case "signalled":
			_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
			select {}
		case "parent":
			parent()
		}
	}
	os.Exit(m.Run())
}

// program tells over the monitor its process, its child's, its group, its parent, and whether either pipe of a reaper is
// open in it, writes to the console and to standard error, and answers each line of the monitor with a line.
func program() {
	leaked := isPipe(5) || isPipe(6) // before any pipe of our own can take the number
	idle := exec.Command(os.Args[0], "idle")
	if err := idle.Start(); err != nil {
		os.Exit(9)
	}
	monitor := os.NewFile(3, "monitor")
	fmt.Fprintf(monitor, "%d %d %d %d %v\n", os.Getpid(), idle.Process.Pid, syscall.Getpgrp(), os.Getppid(), leaked)
	fmt.Fprintln(os.NewFile(4, "console"), "console")
	fmt.Fprintln(os.Stderr, "stderr")
	in := bufio.NewScanner(monitor)
	for in.Scan() {
		fmt.Fprintln(monitor, "answer")
	}
	select {}
}

// isPipe says whether fd is a pipe. That it is open says nothing: where a cgroup limits the CPU, Go's runtime keeps the
// limit's file open from its start, at the first number that is free.
func isPipe(fd int) bool {
	var st syscall.Stat_t
	return syscall.Fstat(fd, &st) == nil && st.Mode&syscall.S_IFMT == syscall.S_IFIFO
}

// parent runs the program under a reaper, tells its processes, and waits to be killed.
func parent() {
	p, children := build(os.Args[0], []string{"program"}, io.Discard, true)
	go p.Run(children)
	<-p.Started
	line, err := bufio.NewReader(p.Monitor).ReadString('\n')
	if p.Err != nil || err != nil {
		os.Exit(9)
	}
	fmt.Print(line)
	select {}
}

// pids is what a program tells of itself.
type pids struct {
	program, idle, group, parent int
	pipeOpen                     bool
}

func parse(t *testing.T, line string) pids {
	t.Helper()
	var p pids
	if _, err := fmt.Sscanf(line, "%d %d %d %d %t", &p.program, &p.idle, &p.group, &p.parent, &p.pipeOpen); err != nil {
		t.Fatalf("the program told %q", line)
	}
	return p
}

// gone says whether the process is no longer running: it is not there, or it has ended and waits to be taken.
func gone(pid int) bool {
	if err := syscall.Kill(pid, 0); err != nil {
		return true
	}
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	return err != nil || bytes.Contains(stat, []byte(") Z "))
}

// await waits for what a process's end is no event for: the polls are short because the wait is for the kernel, and the
// prompt bounds it.
func await(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(prompt); !ok(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%s did not happen", what)
		}
	}
}

func allGone(t *testing.T, p pids) {
	t.Helper()
	for name, pid := range map[string]int{"the program": p.program, "its child": p.idle} {
		await(t, name+" ending", func() bool { return gone(pid) })
	}
}

// reapedRun is a program run under a reaper from this process, which has said what it is.
type reapedRun struct {
	*Process
	pids    pids
	console *bufio.Reader
	monitor *bufio.Reader
	stderr  *lockedBuffer
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// start runs mode under a reaper. A program says what it is first, and must lead a group of its own and hold neither pipe of
// the reaper, which the rest of the run relies on. Whatever of it outlives a test that failed is killed.
func start(t *testing.T, mode string) *reapedRun {
	t.Helper()
	r := &reapedRun{stderr: &lockedBuffer{}}
	var children []*os.File
	r.Process, children = build(os.Args[0], []string{mode}, r.stderr, true)
	r.monitor, r.console = bufio.NewReader(r.Monitor), bufio.NewReader(r.Console)
	go r.Run(children)
	t.Cleanup(func() { killWithin(t, r.Process) })
	t.Cleanup(func() {
		if t.Failed() {
			for _, pid := range []int{r.pids.program, r.pids.idle, r.pids.parent} {
				if pid > 0 {
					_ = syscall.Kill(pid, syscall.SIGKILL)
				}
			}
		}
	})
	if mode == "program" {
		must(t, r.Monitor.SetReadDeadline(time.Now().Add(prompt)))
		line, err := r.monitor.ReadString('\n')
		if err != nil {
			t.Fatalf("the monitor: %v", err)
		}
		must(t, r.Monitor.SetReadDeadline(time.Time{}))
		r.pids = parse(t, line)
		if g, err := syscall.Getpgid(r.pids.program); err != nil || g != r.pids.program {
			t.Fatalf("the program %d is in group %d (%v), not one of its own", r.pids.program, g, err)
		}
		if r.pids.pipeOpen {
			t.Fatal("a pipe of the reaper is open in the program")
		}
	}
	select {
	case <-r.Started:
	case <-time.After(prompt):
		r.HangUp() // the reaper ends what it runs at its guard's end, and the wait for its word at the pipe's
		<-r.Exited
		t.Fatal("the reaper did not tell of the program's start: something else holds the pipe it tells on")
	}
	if r.Err != nil {
		t.Fatalf("the program did not start: %v", r.Err)
	}
	return r
}

// killWithin kills p, and fails if the kill has not returned once every bound of the kill has passed.
func killWithin(t *testing.T, p *Process) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		p.Kill()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2*reaperWait + stragglers + prompt):
		t.Error("the kill did not return")
	}
}

// state is the state letter the kernel gives a process, or 0 where it is not there.
func state(pid int) byte {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if i := bytes.LastIndexByte(stat, ')'); err == nil && i >= 0 && i+2 < len(stat) {
		return stat[i+2]
	}
	return 0
}

func TestReaper(t *testing.T) {
	t.Run("the program is given the monitor, the console and standard error, and neither pipe", func(t *testing.T) {
		r := start(t, "program")
		if line, err := r.console.ReadString('\n'); err != nil || line != "console\n" {
			t.Errorf("the console gave %q, %v", line, err)
		}
		if _, err := fmt.Fprintln(r.Monitor, "ask"); err != nil {
			t.Fatal(err)
		}
		if line, err := r.monitor.ReadString('\n'); err != nil || line != "answer\n" {
			t.Errorf("the monitor answered %q, %v", line, err)
		}
		killWithin(t, r.Process)
		if !strings.Contains(r.stderr.String(), "stderr") {
			t.Errorf("standard error held %q", r.stderr.String())
		}
	})
	t.Run("the program leads a group of its own, apart from the reaper's, and runs while the guard is open", func(t *testing.T) {
		r := start(t, "program")
		reaper := r.Cmd.Process.Pid
		if r.pids.group != r.pids.program || r.pids.program != r.Pid || r.pids.parent != reaper {
			t.Errorf("the program %d (told %d), of the reaper %d (its parent %d), is in group %d", r.pids.program, r.Pid,
				reaper, r.pids.parent, r.pids.group)
		}
		if g, err := syscall.Getpgid(reaper); err != nil || g != reaper {
			t.Errorf("the reaper is in group %d, %v", g, err)
		}
		if _, err := fmt.Fprintln(r.Monitor, "ask"); err != nil {
			t.Fatal(err)
		}
		if _, err := r.monitor.ReadString('\n'); err != nil {
			t.Fatal(err)
		}
		if gone(r.pids.program) || gone(r.pids.idle) || gone(reaper) {
			t.Error("the reaper ended what it runs with its guard open")
		}
	})
	t.Run("a kill returns once the program and the reaper are no longer there, and ends the program's child", func(t *testing.T) {
		r := start(t, "program")
		killWithin(t, r.Process)
		for name, pid := range map[string]int{"the program": r.pids.program, "the reaper": r.Cmd.Process.Pid} {
			if err := syscall.Kill(pid, 0); err != syscall.ESRCH {
				t.Errorf("%s is there as the kill returns: %v", name, err)
			}
		}
		await(t, "its child ending", func() bool { return gone(r.pids.idle) })
	})
	t.Run("a program that ends by itself is left until the kill, and the reaper ends with its status", func(t *testing.T) {
		for mode, want := range map[string]int{"exits": 3, "signalled": 128 + int(syscall.SIGTERM)} {
			r := start(t, mode)
			must(t, r.Monitor.SetReadDeadline(time.Now().Add(prompt)))
			if _, err := r.monitor.ReadString('\n'); err != io.EOF { // the monitor ends with the program
				t.Fatalf("%s: the monitor gave %v, want its end: the reaper holds the program's streams", mode, err)
			}
			if gone(r.Cmd.Process.Pid) {
				t.Errorf("%s: the reaper ended before the kill", mode)
			}
			killWithin(t, r.Process)
			if code := r.Cmd.ProcessState.ExitCode(); code != want {
				t.Errorf("%s: the reaper ended with %d, want %d", mode, code, want)
			}
		}
	})
	t.Run("a program the reaper cannot start is a start that failed", func(t *testing.T) {
		p, children := build(filepath.Join(t.TempDir(), "nothing"), nil, io.Discard, true)
		guard := readEnd(t, children[len(children)-2])
		go p.Run(children)
		<-p.Started
		t.Cleanup(func() { killWithin(t, p) })
		if p.Err == nil {
			t.Fatal("the start did not fail")
		}
		killWithin(t, p)
		if p.Cmd.ProcessState == nil {
			t.Error("the reaper was not waited for")
		}
		// No kill is sent to a run that did not start, so the run itself lets go of the guard.
		must(t, syscall.SetNonblock(guard, true)) // the start made the descriptor that this one copies block
		if n, err := syscall.Read(guard, make([]byte, 1)); n != 0 || err != nil {
			t.Errorf("the guard read %d, %v; want its end", n, err)
		}
	})
	t.Run("a run that is never started leaves neither pipe of the reaper open once hung up", func(t *testing.T) {
		p, children := build(os.Args[0], []string{"program"}, io.Discard, true)
		guard, tell := readEnd(t, children[len(children)-2]), readEnd(t, children[len(children)-1])
		for _, f := range children {
			f.Close()
		}
		p.HangUp()
		if n, err := syscall.Read(guard, make([]byte, 1)); n != 0 || err != nil {
			t.Errorf("the guard read %d, %v; want its end", n, err)
		}
		if _, err := syscall.Write(tell, []byte{0}); err != syscall.EPIPE {
			t.Errorf("a write to the reaper's other pipe gave %v; want a broken pipe", err)
		}
	})
	t.Run("a reaper that is not its group's leader ends at once, starting nothing", func(t *testing.T) {
		guard, held, err := os.Pipe()
		must(t, err)
		told, tell, err := os.Pipe()
		must(t, err)
		cmd := exec.Command(os.Args[0], reaperArg, "0", os.Args[0], "idle")
		cmd.ExtraFiles = []*os.File{guard, tell}
		must(t, cmd.Start())
		guard.Close()
		tell.Close()
		b, _ := io.ReadAll(told)
		told.Close()
		held.Close()
		_ = cmd.Wait()
		if code := cmd.ProcessState.ExitCode(); code != 2 || len(b) != 0 {
			t.Errorf("the reaper ended with %d, having told %q", code, b)
		}
	})
	t.Run("the whole group ends when the process that started it is killed", func(t *testing.T) {
		cmd := exec.Command(os.Args[0], "parent")
		out, w, err := os.Pipe()
		must(t, err)
		t.Cleanup(func() { out.Close() })
		cmd.Stdout = w
		must(t, cmd.Start())
		w.Close()
		must(t, out.SetReadDeadline(time.Now().Add(prompt)))
		var started []int
		t.Cleanup(func() {
			if t.Failed() {
				for _, pid := range started {
					_ = syscall.Kill(pid, syscall.SIGKILL)
				}
			}
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		})
		lines := bufio.NewReader(out)
		line, err := lines.ReadString('\n')
		if err != nil {
			t.Fatalf("the parent told nothing: %v", err)
		}
		p := parse(t, line)
		started = append(started, p.program, p.idle, p.parent)
		if gone(p.program) || gone(p.idle) || gone(p.parent) {
			t.Fatal("the program does not run while its parent does")
		}
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		allGone(t, p)
		await(t, "the reaper ending", func() bool { return gone(p.parent) })
	})
	t.Run("a kill ends the program and its group though the reaper was killed", func(t *testing.T) {
		r := start(t, "program")
		reaper := r.Cmd.Process.Pid
		must(t, syscall.Kill(reaper, syscall.SIGKILL))
		await(t, "the reaper ending", func() bool { return gone(reaper) })
		killWithin(t, r.Process)
		if err := syscall.Kill(r.pids.program, 0); err != syscall.ESRCH {
			t.Errorf("the program is there as the kill returns: %v", err)
		}
		await(t, "its child ending", func() bool { return gone(r.pids.idle) })
	})
	t.Run("a kill passes over a stopped reaper within its bound, and ends the program", func(t *testing.T) {
		was := reaperWait
		reaperWait = time.Second
		t.Cleanup(func() { reaperWait = was })
		r := start(t, "program")
		reaper := r.Cmd.Process.Pid
		must(t, syscall.Kill(reaper, syscall.SIGSTOP))
		await(t, "the reaper stopping", func() bool { return state(reaper) == 'T' })
		done := make(chan struct{})
		go func() {
			r.Kill()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(2*reaperWait + stragglers + prompt):
			t.Fatal("the kill waits on the stopped reaper")
		}
		if err := syscall.Kill(r.pids.program, 0); err != syscall.ESRCH {
			t.Errorf("the program is there as the kill returns: %v", err)
		}
		await(t, "its child ending", func() bool { return gone(r.pids.idle) })
	})
}

// readEnd is a copy of f's descriptor that does not block, closed with the test.
func readEnd(t *testing.T, f *os.File) int {
	t.Helper()
	fd, err := syscall.Dup(int(f.Fd()))
	must(t, err)
	must(t, syscall.SetNonblock(fd, true))
	t.Cleanup(func() { syscall.Close(fd) })
	return fd
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// A shell set up for capture holds a BMC's credentials, which the program is not to inherit.
func TestEnvironment(t *testing.T) {
	t.Setenv("TYTO_PASSWORD", "fake-pass")
	t.Setenv("QEMU_TEST_KEPT", "1")
	p, children := New(os.Args[0], []string{"idle"}, io.Discard)
	t.Cleanup(p.HangUp)
	for _, f := range children {
		f.Close()
	}
	env := strings.Join(p.Cmd.Environ(), "\n") + "\n"
	if strings.Contains(env, "TYTO_") {
		t.Error("the program inherits a TYTO_ variable")
	}
	if !strings.Contains(env, "QEMU_TEST_KEPT=1\n") {
		t.Error("the program does not inherit the rest of the environment")
	}
}
