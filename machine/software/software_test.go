// SPDX-License-Identifier: BSD-3-Clause

package software

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/libhootl/testing/await"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/backend"
)

// prompt bounds a wait for what a break would keep from ever coming.
const prompt = 20 * time.Second

const parentArg = "parent"

// TestMain is the reaper, and the parent that is killed, as this binary is run again.
func TestMain(m *testing.M) {
	Reaper()
	if len(os.Args) == 3 && os.Args[1] == parentArg {
		r, err := launch(os.Args[2], os.Environ())
		if err != nil {
			os.Exit(9)
		}
		_, _ = io.Copy(os.Stdout, r.out)
		runtime.KeepAlive(r) // else the collector closes the guard, which ends the program
		os.Exit(8)
	}
	// Under the race detector each reaper would wait a second at its exit.
	_ = os.Setenv("GORACE", "atexit_sleep_ms=0 "+os.Getenv("GORACE"))
	os.Exit(m.Run())
}

// host is a backend whose program is a shell script, and what it told.
type host struct {
	*Program
	t       *testing.T
	acts    chan machine.Act // but for what the program wrote
	crashes chan string
	console *bufio.Reader
}

// script writes a program of the shell that runs body.
func script(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "software")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil { //nolint:gosec // it is to be run
		t.Fatal(err)
	}
	return path
}

func opened(t *testing.T, path string) *host {
	t.Helper()
	h := &host{t: t, acts: make(chan machine.Act, 16), crashes: make(chan string, 16)}
	r, w := io.Pipe()
	h.console = bufio.NewReader(r)
	p, err := Open(Config{Path: path, Node: 3, Computer: "host", Serial: "a serial", UUID: "a uuid",
		Tell: func(a machine.Act) machine.Result {
			if wrote, ok := a.(machine.GuestWrote); ok {
				_, _ = io.WriteString(w, wrote.Text)
			} else {
				h.acts <- a
			}
			return machine.Result{Outcome: machine.Applied}
		},
		Crashed: func(how string) { h.crashes <- how }})
	if err != nil {
		t.Fatal(err)
	}
	h.Program = p
	t.Cleanup(p.Close)
	t.Cleanup(func() { r.Close() }) // before Close, which waits for the last of the console to be told
	return h
}

// begun is a backend whose script runs, of start 2 after 1 reset.
func begun(t *testing.T, body string) *host {
	t.Helper()
	h := opened(t, script(t, body))
	h.order(backend.Handover)
	return h
}

func (h *host) order(op backend.Op) { h.Do(backend.Order{Op: op, Start: 2, Resets: 1}) }

func (h *host) wantLine(want string) {
	h.t.Helper()
	if got := line(h.t, h.console); got != want {
		h.t.Errorf("the console has %q, want %q", got, want)
	}
}

func line(t *testing.T, r *bufio.Reader) string {
	t.Helper()
	got := make(chan string, 1)
	go func() {
		s, _ := r.ReadString('\n')
		got <- strings.TrimSuffix(s, "\n")
	}()
	return await.Within(t, got, "a line of the console")
}

// wantOff requires the next word to be the host turning itself off, of the start and the resets the program began at.
func (h *host) wantOff() {
	h.t.Helper()
	want := machine.GuestOff{Computer: "host", Start: 2, Resets: 1}
	if got := await.Within(h.t, h.acts, "the off"); got != want {
		h.t.Errorf("the word is %+v, want %+v", got, want)
	}
	h.wantNothing()
}

// wantNothing requires no word and no crash to be told by the time the backend is closed.
func (h *host) wantNothing() {
	h.t.Helper()
	h.Close()
	if len(h.acts) > 0 || len(h.crashes) > 0 {
		h.t.Errorf("%d words and %d crashes were told, want none", len(h.acts), len(h.crashes))
	}
}

// wantGone requires the process whose number text is to end.
func wantGone(t *testing.T, text string) {
	t.Helper()
	var pid int
	if _, err := fmt.Sscan(text, &pid); err != nil {
		t.Fatalf("no process in %q", text)
	}
	for end := time.Now().Add(prompt); syscall.Kill(pid, 0) == nil; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatal("a process outlived the program")
		}
	}
}

func TestProgramOrders(t *testing.T) {
	t.Run("the program begins at the handover, and not at the start", func(t *testing.T) {
		h := opened(t, script(t, "echo up; exec sleep 1000"))
		h.order(backend.Start)
		if h.running() != nil {
			t.Error("the program runs before the POST is over")
		}
		h.order(backend.Handover)
		h.wantLine("up")
	})
	for _, op := range []backend.Op{backend.Kill, backend.Reset} {
		t.Run("a "+string(op)+" ends it at once, unasked, and it is no word of the host's", func(t *testing.T) {
			h := begun(t, "trap '' TERM; echo $$; while :; do sleep 1000; done")
			pid := line(t, h.console)
			h.order(op)
			wantGone(t, pid)
			h.wantNothing()
		})
	}
	t.Run("a handover ends what an earlier one began", func(t *testing.T) {
		h := begun(t, "trap '' TERM; echo $$; while :; do sleep 1000; done")
		pid := line(t, h.console)
		h.order(backend.Handover)
		wantGone(t, pid)
		if next := line(t, h.console); next == pid {
			t.Errorf("the console has %q again, want a program begun anew", next)
		}
		h.wantNothing()
	})
	t.Run("a press asks it to end, and its end turns the computer off, whatever its status", func(t *testing.T) {
		h := begun(t, "trap 'echo ending; exit 7' TERM; echo up; while :; do sleep 1000 & wait; done")
		h.wantLine("up")
		h.order(backend.Press)
		h.wantLine("ending")
		h.wantOff()
	})
	t.Run("a press ends one that takes no notice of the signal", func(t *testing.T) {
		h := begun(t, "echo up; exec sleep 1000")
		h.wantLine("up")
		h.order(backend.Press)
		h.wantOff()
	})
	t.Run("an NMI, and a press while nothing runs, do nothing", func(t *testing.T) {
		h := opened(t, script(t, "echo up; read line; echo $line; exec sleep 1000"))
		h.order(backend.Press)
		h.order(backend.Handover)
		h.wantLine("up")
		h.order(backend.NMI)
		h.Do(backend.Order{Op: backend.Type, Start: 2, Resets: 1, Data: "typed\n"})
		h.wantLine("typed")
		h.wantNothing()
	})
	t.Run("typing that a program does not read holds up no order", func(t *testing.T) {
		h := begun(t, "echo up; exec sleep 1000")
		h.wantLine("up")
		for range 64 {
			h.Do(backend.Order{Op: backend.Type, Start: 2, Resets: 1, Data: strings.Repeat("x", 4<<10)})
		}
		h.order(backend.Kill)
	})
	t.Run("a closed backend begins nothing", func(t *testing.T) {
		h := opened(t, script(t, "exit 1"))
		h.Close()
		h.order(backend.Handover)
		h.wantNothing()
	})
}

func TestProgramEnds(t *testing.T) {
	t.Run("one that ends well turns the computer off, after all that it wrote", func(t *testing.T) {
		h := begun(t, "echo out; echo err >&2")
		h.wantLine("out")
		h.wantLine("err")
		h.wantOff()
	})
	for how, body := range map[string]string{"status 3": "exit 3", "signal 9": "kill -9 $$"} {
		t.Run("one that ends with "+how+" has crashed, and the computer stays on", func(t *testing.T) {
			h := begun(t, body)
			if got := await.Within(t, h.crashes, "the crash"); got != how {
				t.Errorf("it ended with %q, want %q", got, how)
			}
			h.wantNothing()
		})
	}
	for why, spoil := range map[string]func(path string) error{
		"exec format error":         func(path string) error { return os.WriteFile(path, []byte("no program\n"), 0) },
		"no such file or directory": os.Remove,
		"permission denied":         func(path string) error { return os.Chmod(path, 0) },
	} {
		t.Run("one that the system cannot run has crashed, by the system's word: "+why, func(t *testing.T) {
			path := script(t, "")
			h := opened(t, path)
			if err := spoil(path); err != nil {
				t.Fatal(err)
			}
			h.order(backend.Handover)
			if got, want := await.Within(t, h.crashes, "the crash"), "it could not be run: "+why; got != want {
				t.Errorf("it ended with %q, want %q", got, want)
			}
		})
	}
	t.Run("all that it wrote is told, though the machine takes it only after its end", func(t *testing.T) {
		const wrote = 60000 // more than one word of it, and less than a pipe holds
		taken, told := make(chan struct{}), make(chan int, 1)
		n := 0
		path := script(t, "head -c "+strconv.Itoa(wrote)+" /dev/zero")
		p, err := Open(Config{Path: path, Tell: func(a machine.Act) machine.Result {
			if w, ok := a.(machine.GuestWrote); ok {
				<-taken
				n += len(w.Text)
			} else {
				told <- n
			}
			return machine.Result{Outcome: machine.Applied}
		}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(p.Close)
		release := sync.OnceFunc(func() { close(taken) })
		t.Cleanup(release)
		p.Do(backend.Order{Op: backend.Handover})
		wantUnread(t, p.running().out)
		release()
		if got := await.Within(t, told, "the off"); got != wrote {
			t.Errorf("%d bytes were told before the off, want %d", got, wrote)
		}
	})
	t.Run("a program that is not there is refused, and so is one that may not be run", func(t *testing.T) {
		plain := script(t, "")
		if err := os.Chmod(plain, 0o600); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{filepath.Join(t.TempDir(), "absent"), plain, t.TempDir()} {
			if _, err := Open(Config{Path: path}); !errors.Is(err, ErrProgram) {
				t.Errorf("Open = %v, want ErrProgram", err)
			}
		}
	})
}

func TestProgramEnvironment(t *testing.T) {
	t.Setenv("TYTO_ADMIN_TOKEN", "a secret of the run's")
	t.Setenv("OTHER", "the user's")
	h := begun(t, "env | grep -e ^TYTO_ -e ^OTHER= | sort; echo end")
	var got []string
	for l := line(t, h.console); l != "end"; l = line(t, h.console) {
		got = append(got, l)
	}
	want := []string{"OTHER=the user's", "TYTO_COMPUTER=host", "TYTO_NODE=3", "TYTO_SERIAL=a serial", "TYTO_UUID=a uuid"}
	if !slices.Equal(got, want) {
		t.Errorf("the program was given %q, want %q", got, want)
	}
}

// wantUnread waits until reads of the console are cut off, as they are once the program has ended.
func wantUnread(t *testing.T, out *os.File) {
	t.Helper()
	c, err := out.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(prompt); !errors.Is(c.Read(func(uintptr) bool { return true }), os.ErrDeadlineExceeded); {
		if time.Now().After(end) {
			t.Fatal("the console is read still")
		}
		time.Sleep(time.Millisecond)
	}
}

// aside starts a process that leaves the program's group and loses its parent, and writes its number. It is found on Linux
// only, so elsewhere it stays in the group.
func aside() string {
	if runtime.GOOS != "linux" {
		return "(sleep 1000 & echo $!)"
	}
	return "(setsid sh -c 'echo $$; exec sleep 1000' &)"
}

// What the program started ends with it, however it ends.
func TestProgramLeavesNothing(t *testing.T) {
	const child = "sleep 1000 & echo $!; "
	t.Run("as it ends by itself", func(t *testing.T) {
		h := begun(t, child+aside()+"; read line")
		first, second := line(t, h.console), line(t, h.console)
		h.Do(backend.Order{Op: backend.Type, Start: 2, Resets: 1, Data: "\n"})
		await.Within(t, h.acts, "the off")
		wantGone(t, first)
		wantGone(t, second)
	})
	t.Run("as an order ends it", func(t *testing.T) {
		h := begun(t, child+aside()+"; wait")
		first, second := line(t, h.console), line(t, h.console)
		h.order(backend.Kill)
		wantGone(t, first)
		wantGone(t, second)
	})
	// guarded is a program whose reaper has told its group, and the process that it started. A program may write ahead of that,
	// but the reaper passes a request to end on only after it.
	guarded := func(t *testing.T) (h *host, pid string) {
		t.Helper()
		h = begun(t, "trap 'echo asked' TERM; "+child+"while :; do wait; done")
		pid = line(t, h.console)
		offer(h.running().guard, askEnd)
		h.wantLine("asked")
		return h, pid
	}
	t.Run("as its reaper is killed, which is a crash", func(t *testing.T) {
		h, pid := guarded(t)
		if err := h.running().reaper.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		await.Within(t, h.crashes, "the crash")
		wantGone(t, pid)
	})
	t.Run("as it kills its whole group, which does not reach the reaper", func(t *testing.T) {
		h := begun(t, aside()+"; read line; kill -KILL 0")
		pid := line(t, h.console)
		h.Do(backend.Order{Op: backend.Type, Start: 2, Resets: 1, Data: "\n"})
		if got := await.Within(t, h.crashes, "the crash"); got != "signal 9" {
			t.Errorf("it ended with %q, want signal 9", got)
		}
		wantGone(t, pid)
	})
	t.Run("as an order ends it, its whole group stopped", func(t *testing.T) {
		h := begun(t, "echo $$; "+aside()+"; read line")
		pid, second := line(t, h.console), line(t, h.console)
		group, err := strconv.Atoi(pid)
		if err == nil {
			group, err = syscall.Getpgid(group)
		}
		if err == nil {
			err = syscall.Kill(-group, syscall.SIGSTOP)
		}
		if err != nil {
			t.Fatal(err)
		}
		h.order(backend.Kill)
		wantGone(t, pid)
		wantGone(t, second)
	})
	t.Run("as an order ends it, its reaper stopped, which is killed for it", func(t *testing.T) {
		h, pid := guarded(t)
		r := h.running()
		r.within = time.Millisecond
		if err := r.reaper.Process.Signal(syscall.SIGSTOP); err != nil {
			t.Fatal(err)
		}
		h.order(backend.Kill)
		wantGone(t, pid)
		h.wantNothing()
	})
	t.Run("a SIGTERM to every process of this name leaves the reaper to its parent", func(t *testing.T) {
		h := begun(t, "echo up; read line")
		h.wantLine("up")
		if err := h.running().reaper.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		h.Do(backend.Order{Op: backend.Type, Start: 2, Resets: 1, Data: "\n"})
		h.wantOff()
	})
	t.Run("as the process that runs it is killed", func(t *testing.T) {
		parent := exec.Command(os.Args[0], parentArg, script(t, "echo $$; "+child+aside()+"; wait")) //nolint:gosec // our own
		out, err := parent.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := parent.Start(); err != nil {
			t.Fatal(err)
		}
		console := bufio.NewReader(out)
		pids := []string{line(t, console), line(t, console), line(t, console)}
		_ = parent.Process.Kill()
		_ = parent.Wait()
		for _, pid := range pids {
			wantGone(t, pid)
		}
	})
}
