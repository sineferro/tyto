// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/qemu/qmp"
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

// An event of a process that has been ended is not the guest's of the start that runs, even where a reset gives both the same
// number. The event is held at the handler's door until the order has ended the process.
func TestEventOfAnEndedProcess(t *testing.T) {
	r := newRig(t)
	v := r.open()
	f := r.start(v, 1)
	v.mu.Lock()
	f.GuestShutdown()
	f.Sync()
	v.cur.ours = true
	v.mu.Unlock()
	v.Do(order(backend.Kill, 1))
	v.settled(liveNone)
	r.wantTold(v)
}

// The run that proves the settings is held stopped, so whatever its monitor says happened to a guest is a malfunction, and
// none of it is the machine's to hear.
func TestEventOfTheProof(t *testing.T) {
	r := newRig(t)
	v := r.clocked(&reading{})
	for _, e := range []qmp.Event{
		{Name: "RESET", Data: json.RawMessage(`{"guest": true, "reason": "guest-reset"}`)},
		{Name: "SHUTDOWN", Data: json.RawMessage(`{"guest": true, "reason": "guest-shutdown"}`)},
		{Name: "RTC_CHANGE", Data: json.RawMessage(`{"offset": 60}`)},
	} {
		v.event(&proc{start: proofStart}, e)
	}
	r.wantTold(v)
}

// A launch that finds the VM closed, as one does that Close overtook, runs nothing.
func TestLaunchAfterClose(t *testing.T) {
	r := newRig(t)
	v := r.open()
	v.mu.Lock()
	v.closed = true
	v.mu.Unlock()
	v.launch(1, 0, backend.Boot{}, false)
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
		r.wantTold(v, lost(1))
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
		r.wantTold(v, lost(1))
		v.settled(liveNone)
	})
	t.Run("a program that dies at once, writing to its standard error, is a start that is lost", func(t *testing.T) {
		r := newRig(t)
		v := r.open()
		r.configure(fakeConf{Die: "it broke"})
		v.Do(order(backend.Start, 1))
		r.wantTold(v, lost(1))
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
	t.Run("what a running program writes to its standard error is kept to a bound", func(t *testing.T) {
		r := newRig(t)
		v := r.open()
		f := r.start(v, 1)
		f.Tell(map[string]any{"stderr": tooHuge})
		f.Sync()
		f.Die()
		r.wantTold(v, lost(1))
		if n := len(r.log.String()); n != maxStderr {
			t.Errorf("the log holds %d bytes, want %d", n, maxStderr)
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
	if f.PGID != f.PID || f.PGID == syscall.Getpgrp() {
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
	select {
	case <-done:
	case <-time.After(failsafe):
		t.Fatalf("%s hangs", what)
	}
}

// A program that a script runs, or leaves running, ends with the script: in the proof of the settings, at a kill and at
// Close, none of which hangs.
func TestWrappedProgram(t *testing.T) {
	for name, line := range map[string]string{
		"a script that waits for it":       `"$fake" "$@"; exit $?`,
		"a script that leaves it running":  `"$fake" "$@" & exit 0`,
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
		if got := <-r.told; got != lost(1) {
			t.Errorf("told %+v, want %+v", got, lost(1))
		}
	})
	v.Do(order(backend.Press, 1))
	r.wantTold(v, lost(1))
	v.settled(liveNone)
	v.Do(order(backend.Reset, 1)) // which launches again what a start could not
	f := r.next()
	v.Close()
	<-f.Gone
	noneLeft(t)
}

func TestClose(t *testing.T) {
	t.Run("ends the process, and no goroutine is left", func(t *testing.T) {
		r := newRig(t)
		v := r.open()
		f := r.start(v, 1)
		v.Close()
		if f.Alive() {
			t.Error("the process is left")
		}
		noneLeft(t)
		r.wantTold(v)
	})
	t.Run("during a start that waits for the program's greeting", func(t *testing.T) {
		r := newRig(t)
		v := r.open()
		r.configure(fakeConf{Hang: "greeting"})
		done := make(chan struct{})
		go func() { v.Do(order(backend.Start, 1)); close(done) }()
		f := r.next()
		if err := r.clk.BlockUntil(1, failsafe); err != nil {
			t.Fatal(err)
		}
		v.Close()
		<-done
		if f.Alive() {
			t.Error("the process is left")
		}
		noneLeft(t)
		r.wantTold(v)
	})
	t.Run("during an order that waits for an answer", func(t *testing.T) {
		r := newRig(t)
		v := r.open()
		r.configure(fakeConf{Hang: "inject-nmi"})
		f := r.start(v, 1)
		done := make(chan struct{})
		go func() { v.Do(order(backend.NMI, 1)); close(done) }()
		if err := r.clk.BlockUntil(1, failsafe); err != nil {
			t.Fatal(err)
		}
		v.Close()
		<-done
		if f.Alive() {
			t.Error("the process is left")
		}
		noneLeft(t)
		r.wantTold(v)
	})
	t.Run("during a Tell that waits on the caller of Close: Close does not wait for it, and it ends after", func(t *testing.T) {
		r := newRig(t)
		inTell, release := make(chan struct{}), make(chan struct{})
		r.verdict = func(machine.Act) machine.Result {
			inTell <- struct{}{}
			<-release
			return machine.Result{Outcome: machine.Refused, Constraint: "transition"}
		}
		v := r.open()
		f := r.start(v, 1)
		f.GuestShutdown()
		f.GuestReset()
		<-inTell
		v.Close()
		if f.Alive() {
			t.Error("the process is left")
		}
		close(release)
		v.Close() // a later Close, which need not wait for the Tell either
		noneLeft(t)
		r.wantTold(v, off(1))
		v.Do(order(backend.Press, 1))
		r.wantTold(v)
	})
	t.Run("takes away the socket the killed program listened at", func(t *testing.T) {
		r := newRig(t)
		v := r.open()
		r.start(v, 1)
		path := filepath.Join(v.cfg.Directory, ipmiSocket)
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		v.Close()
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Close left the socket (%v)", err)
		}
	})
	t.Run("twice, and at once", func(t *testing.T) {
		r := newRig(t)
		v := r.open()
		f := r.start(v, 1)
		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() { defer wg.Done(); v.Close() }()
		}
		wg.Wait()
		v.Close()
		if f.Alive() {
			t.Error("the process is left")
		}
		noneLeft(t)
		r.open()
	})
	t.Run("a Do after Close does nothing", func(t *testing.T) {
		r := newRig(t)
		v := r.open()
		v.Close()
		for _, op := range []backend.Op{backend.Start, backend.Reset, backend.Press, backend.NMI, backend.Kill} {
			v.Do(order(op, 1))
		}
		if len(r.procs) != 0 {
			t.Error("a process was started")
		}
		noneLeft(t)
	})
}

// Events, orders and Close from many goroutines at once.
func TestConcurrent(t *testing.T) {
	r := newRig(t)
	v := r.open()
	f := r.start(v, 1)
	var wg sync.WaitGroup
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 10 {
				f.GuestReset()
				f.Event("RESUME", `{}`)
			}
			f.GuestShutdown()
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for _, o := range []backend.Order{order(backend.Press, 1), order(backend.NMI, 1), order(backend.Reset, 1),
			order(backend.Start, 2), order(backend.Reset, 2), order(backend.Press, 2), order(backend.Kill, 2),
			order(backend.Start, 3), order(backend.Press, 3)} {
			v.Do(o)
		}
	}()
	for range 3 {
		wg.Add(1)
		go func() { defer wg.Done(); v.Close() }()
	}
	wg.Wait()
	v.Close()
	noneLeft(t)
	for len(r.procs) > 0 {
		if p := <-r.procs; p.Alive() {
			t.Error("a process is left")
		}
	}
}
