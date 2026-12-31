// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/libhootl/testing/await"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/backend"
)

// noneLeft requires that no goroutine of the VM or of its monitor client is left. A goroutine is counted out a moment
// before it returns, so the stacks are read until none is there.
func noneLeft(t *testing.T) {
	t.Helper()
	var left []string
	for range 1 << 20 {
		buf := make([]byte, 1<<22)
		buf = buf[:runtime.Stack(buf, true)]
		left = left[:0]
		for _, g := range strings.Split(string(buf), "\n\n") {
			if strings.Contains(g, "vm.(*VM).") || strings.Contains(g, "vm.(*proc).") || strings.Contains(g, "qmp.(*Client).") {
				left = append(left, g)
			}
		}
		if len(left) == 0 {
			return
		}
		runtime.Gosched()
	}
	t.Fatalf("goroutines left:\n%s", strings.Join(left, "\n\n"))
}

// A launch that finds the VM closed, as one does that Close overtook, runs nothing.
func TestLaunchAfterClose(t *testing.T) {
	r := newRig(t)
	v := r.open()
	v.mu.Lock()
	v.closed = true
	v.mu.Unlock()
	v.launch(1, 0, backend.Boot{}, nil, false)
	if len(r.procs) != 0 {
		t.Error("a process was started")
	}
	v.Close()
	noneLeft(t)
}

func TestHangs(t *testing.T) {
	t.Run("a program that never greets is lost, and ended, once the clock has passed its bound", func(t *testing.T) {
		r := newRig(t)
		v := r.open()
		r.configure(fakeConf{Hang: "greeting"})
		done := make(chan struct{})
		go func() { v.Do(order(backend.Start, 1)); close(done) }()
		f := r.next()
		if err := r.clk.BlockUntil(1, failsafe); err != nil {
			t.Fatal(err)
		}
		select {
		case <-done:
			t.Fatal("the start returned before its bound")
		default:
		}
		r.clk.Advance(time.Hour)
		<-done
		if f.Alive() {
			t.Error("the process was left")
		}
		r.wantTold(v, lostFor(1, ungreeted))
	})
	t.Run("a program that stops answering an order is lost, and ended", func(t *testing.T) {
		r := newRig(t)
		v := r.open()
		r.configure(fakeConf{Hang: "system_powerdown"})
		f := r.start(v, 1)
		done := make(chan struct{})
		go func() { v.Do(order(backend.Press, 1)); close(done) }()
		if err := r.clk.BlockUntil(1, failsafe); err != nil {
			t.Fatal(err)
		}
		r.clk.Advance(time.Hour)
		<-done
		<-f.Gone
		r.wantTold(v, lostFor(1, unanswering))
		v.settled(liveNone)
	})
	t.Run("a program that dies at once, writing to its standard error, is a start that is lost", func(t *testing.T) {
		r := newRig(t)
		v := r.open()
		r.configure(fakeConf{Die: "it broke"})
		v.Do(order(backend.Start, 1))
		r.wantTold(v, lostFor(1, endedEarly))
		v.mu.Lock()
		dead := v.cur
		v.mu.Unlock()
		if dead != nil {
			t.Error("the process that did not start is the one that runs")
		}
		if !strings.Contains(r.log.String(), "it broke") {
			t.Errorf("the log holds %q", r.log.String())
		}
		r.configure(fakeConf{})
		v.Do(order(backend.Start, 2))
		if got := r.next().Sync(); len(got) != 2 {
			t.Errorf("the next start was asked %v", got)
		}
	})
	t.Run("what a running program writes to its standard error is bounded, and has nothing of its guest", func(t *testing.T) {
		r := newRig(t)
		v := r.open()
		f := r.start(v, 1)
		f.Tell(map[string]any{"stderr": "program: Slirp: open_unix(): Connection refused\n" + tooHuge})
		f.Sync()
		f.Die()
		r.wantTold(v, lost(1))
		if n := len(r.log.String()); n != maxStderr {
			t.Errorf("the log holds %d bytes, want %d", n, maxStderr)
		}
		if strings.Contains(r.log.String(), "Slirp") {
			t.Error("the log holds a line of the guest's making")
		}
	})
}

// The thread that starts a process lives as long as it does.
func TestProcessKeepsItsThread(t *testing.T) {
	r := newRig(t)
	v := r.open()
	f := r.start(v, 1)
	for range 20 {
		var wg sync.WaitGroup
		for range 200 {
			wg.Add(1)
			go func() {
				runtime.LockOSThread() // a locked goroutine that returns takes its thread with it
				wg.Done()
			}()
		}
		wg.Wait()
	}
	v.Do(order(backend.Press, 1))
	if got := f.Sync(); !slices.Equal(got, []string{"system_powerdown"}) || !f.Alive() {
		t.Errorf("the process was asked %v, and lives: %v", got, f.Alive())
	}
}

func TestProcessGroup(t *testing.T) {
	r := newRig(t)
	f := r.start(r.open(), 1)
	if leads := f.PGID == f.PID; leads == underReaper || f.PGID == syscall.Getpgrp() { // else its reaper leads it
		t.Errorf("the process %d is in group %d, of ours %d", f.PID, f.PGID, syscall.Getpgrp())
	}
}

// wrapped has the rig's program be a shell script that runs the fake by line, where $fake is the fake's path.
func (r *rig) wrapped(line string) {
	r.t.Helper()
	path := filepath.Join(r.root, "wrapper")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nfake="+r.qemu+"\n"+line+"\n"), 0o700); err != nil {
		r.t.Fatal(err)
	}
	r.qemu = path
}

// within runs f, and fails the test if it has not returned within the failsafe.
func within(t *testing.T, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { f(); close(done) }()
	await.Within(t, done, what)
}

// A program that a script runs ends with the script: in the proof of the settings, at a kill and at Close, none of which hangs.
func TestWrappedProgram(t *testing.T) {
	for name, line := range map[string]string{
		"a script that waits for it":       `"$fake" "$@"; exit $?`,
		"a script that execs it as it may": `exec "$fake" "$@"`,
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.wrapped(line)
			var v *VM
			within(t, "Open", func() {
				var err error
				if v, err = Open(r.settings(), r.config()); err != nil {
					t.Errorf("Open: %v", err)
				}
			})
			if v == nil {
				t.FailNow()
			}
			ended := func(f *fake) { within(t, "the program of a process that was ended", func() { <-f.Gone }) }
			ended(r.next())
			f := r.start(v, 1)
			within(t, "a kill", func() { v.Do(order(backend.Kill, 1)) })
			ended(f)
			f = r.start(v, 2)
			within(t, "Close", v.Close)
			ended(f)
			r.wantTold(v)
			noneLeft(t)
		})
	}
}

// A process that the program left in a group of its own, which no signal of ours reaches, holds nothing up though it holds the
// program's standard error.
func TestStrayProcess(t *testing.T) {
	r := newRig(t)
	v := r.open()
	r.configure(fakeConf{Stray: true})
	f := r.start(v, 1)
	within(t, "a kill", func() { v.Do(order(backend.Kill, 1)) })
	within(t, "the program", func() { <-f.Gone })
	if syscall.Kill(f.Stray, 0) != nil {
		t.Error("the stray process is gone, so it held nothing")
	}
	within(t, "Close", v.Close)
	noneLeft(t)
}

// A start for which not even the streams of a process can be made is a lost host, told as any other loss is: once more where
// a transition had it refused, after the start itself or the order that follows it.
func TestStartWithNoStreams(t *testing.T) {
	r := newRig(t)
	v := r.open()
	res := machine.Result{Outcome: machine.Refused, Constraint: busy}
	r.verdict = func(machine.Act) machine.Result {
		was := res
		res = machine.Result{Outcome: machine.Applied}
		return was
	}
	func() {
		var was syscall.Rlimit
		if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &was); err != nil {
			t.Fatal(err)
		}
		none := was
		none.Cur = 3
		if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &none); err != nil {
			t.Fatal(err)
		}
		defer syscall.Setrlimit(syscall.RLIMIT_NOFILE, &was)
		v.Do(order(backend.Start, 1))
	}()
	within(t, "the telling of the loss", func() {
		if got := <-r.told; got != lostFor(1, notRun) {
			t.Errorf("told %+v, want %+v", got, lostFor(1, notRun))
		}
	})
	v.Do(order(backend.Press, 1))
	r.wantTold(v, lostFor(1, notRun))
	v.settled(liveNone)
	v.Do(order(backend.Reset, 1)) // which launches again what a start could not
	f := r.next()
	v.Close()
	<-f.Gone
	noneLeft(t)
}

// The process that a script leaves is not the VM's, so a script that ends before its program ends that, and is lost.
func TestScriptEndsFirst(t *testing.T) {
	t.Run("in the proof of the settings", func(t *testing.T) {
		r := newRig(t)
		r.wrapped(`"$fake" "$@" & exit 0`)
		within(t, "Open", func() {
			if _, err := Open(r.settings(), r.config()); !errors.Is(err, ErrStart) {
				t.Errorf("Open: %v, want %v", err, ErrStart)
			}
		})
		noneLeft(t)
	})
	t.Run("as it runs the host", func(t *testing.T) {
		r := newRig(t)
		end := filepath.Join(r.root, "end")
		r.wrapped(`"$fake" "$@" & while [ ! -e '` + end + `' ]; do sleep 0.01; done`)
		v, err := Open(r.settings(), r.config())
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		t.Cleanup(v.Close)
		<-r.next().Gone
		f := r.start(v, 1)
		if err := os.WriteFile(end, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		within(t, "the program's end", func() { <-f.Gone })
		r.wantTold(v, lost(1))
		v.settled(liveNone)
	})
}
