// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/tyto/internal/dirlock"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/backend"
)

var epoch = time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)

const failsafe = qemutest.Failsafe

type (
	fake     = qemutest.Proc
	fakeConf = qemutest.Conf
)

func TestMain(m *testing.M) {
	qemutest.Main()
	switch filepath.Base(os.Args[0]) {
	case "holder":
		holderMain()
	case "orphan":
		orphanMain()
	default:
		os.Exit(m.Run())
	}
}

// rig is a VM's surroundings: the fake program, a directory, a clock and a machine that is told.
type rig struct {
	t       *testing.T
	root    string // short, for it holds a socket's name
	qemu    string
	prog    *qemutest.Program
	procs   chan *fake
	clk     *clock.Driven
	told    chan machine.Act
	said    chan machine.GuestWrote // the console text told, apart from the guest's words
	verdict func(machine.Act) machine.Result
	tellers sync.WaitGroup
	log     lockedBuffer
	dir     string
	code    string
	vars    string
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

func newRig(t *testing.T) *rig {
	t.Helper()
	p := qemutest.NewProgram(t)
	r := &rig{t: t, prog: p, root: p.Root, qemu: p.Path, procs: p.Procs, clk: clock.NewDriven(epoch),
		told: make(chan machine.Act, 1024), said: make(chan machine.GuestWrote, 1024), dir: filepath.Join(p.Root, "node"),
		code: p.Code, vars: p.Vars}
	r.verdict = func(machine.Act) machine.Result { return machine.Result{Outcome: machine.Applied} }
	return r
}

// configure sets how the fake behaves from its next start.
func (r *rig) configure(c fakeConf) {
	r.t.Helper()
	r.prog.Configure(r.qemu, c)
}

// next is the next process of the fake, waited for.
func (r *rig) next() *fake { return r.prog.Next() }

func (r *rig) settings() Settings {
	return Settings{QEMU: r.qemu, Code: r.code, Vars: r.vars, NoSandbox: qemutest.NoSandbox}
}

func (r *rig) config() Config {
	return Config{Directory: r.dir, Computer: "host", Clock: r.clk, Log: &r.log, Tell: r.tell,
		Cards: []Card{{ID: "nic", MAC: netMAC}}}
}

func (r *rig) tell(a machine.Act) machine.Result {
	if w, ok := a.(machine.GuestWrote); ok {
		r.said <- w
		return r.verdict(a)
	}
	r.told <- a
	return r.verdict(a)
}

// open opens a VM, whose proof process has gone by the time it returns, and closes it when the test ends.
func (r *rig) open() *VM { return r.openWith(r.config()) }

func (r *rig) openWith(c Config) *VM {
	r.t.Helper()
	v, err := Open(r.settings(), c)
	if err != nil {
		r.t.Fatalf("Open: %v", err)
	}
	r.t.Cleanup(v.Close)
	proof := r.next()
	if proof.Alive() {
		r.t.Fatal("the proof of the settings left its process")
	}
	return v
}

// start gives the VM its start n and returns the process that ran.
func (r *rig) start(v *VM, n uint64) *fake {
	r.t.Helper()
	v.Do(backend.Order{Op: backend.Start, Start: n})
	f := r.next()
	if got := f.Sync(); !slices.Equal(got, []string{"qmp_capabilities", "cont"}) {
		r.t.Fatalf("the process was asked %v", got)
	}
	return f
}

// wantTold requires the machine to be told these, in order, and then nothing: the VM has told all it holds by then.
func (r *rig) wantTold(v *VM, want ...machine.Act) {
	r.t.Helper()
	for i, w := range want {
		select {
		case got := <-r.told:
			if got != w {
				r.t.Fatalf("told %d: got %+v, want %+v", i, got, w)
			}
		case <-time.After(failsafe):
			r.t.Fatalf("told only %d of %d", i, len(want))
		}
	}
	r.none(v)
}

// none requires that nothing more is told: the queue is empty, and what the teller took has been told.
func (r *rig) none(v *VM) {
	r.t.Helper()
	r.drained(v)
	select {
	case a := <-r.told:
		r.t.Fatalf("told more: %+v", a)
	default:
	}
}

// drained waits until the VM has told all that it holds, of text and of words.
func (r *rig) drained(v *VM) {
	r.t.Helper()
	within(r.t, "the telling", func() {
		v.mu.Lock()
		defer v.mu.Unlock()
		for len(v.queue) > 0 || v.telling {
			v.cond.Wait()
		}
	})
}

// settled waits until n goroutines of the VM run and the teller is out of Tell: the teller, and a process's four if it runs.
func (v *VM) settled(n int) {
	v.mu.Lock()
	for v.active != n || v.telling {
		v.cond.Wait()
	}
	v.mu.Unlock()
}

func order(op backend.Op, n uint64) backend.Order { return backend.Order{Op: op, Start: n} }

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// holderMain is a process that holds the lock of the directory it is given until its input ends.
func holderMain() {
	f, err := dirlock.Lock(clock.Real(), os.Args[1], true)
	if err != nil {
		os.Exit(9)
	}
	defer f.Close()
	fmt.Println("locked")
	_, _ = io.Copy(io.Discard, os.Stdin)
}

// orphanMain is a process that runs a host and says the process's id, and does nothing else.
func orphanMain() {
	var c struct {
		Settings
		Directory string
	}
	b, err := os.ReadFile(os.Args[0] + ".json")
	if err == nil {
		err = json.Unmarshal(b, &c)
	}
	if err != nil {
		os.Exit(9)
	}
	v, err := Open(c.Settings, Config{Directory: c.Directory, Computer: "host", Clock: clock.Real(),
		Tell: func(machine.Act) machine.Result { return machine.Result{} }})
	if err != nil {
		os.Exit(9)
	}
	v.Do(order(backend.Start, 1))
	fmt.Println(v.cur.cmd.Process.Pid)
	select {}
}
