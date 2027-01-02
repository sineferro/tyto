// SPDX-License-Identifier: BSD-3-Clause

// Package qemutest is libhootl's fake program of that name with the devices of an emulated controller, for tests of what
// runs QEMU: a host's virtual machine or an emulated controller. The test binary plays it, by a link to itself, so a test
// binary that uses it calls Main first in its TestMain.
package qemutest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/libhootl/qemu/qemutest"
)

// NoSandbox is what a test's settings say of the program's sandbox: off on a system other than Linux, which has none.
const NoSandbox = runtime.GOOS != "linux"

// Conf says how the fake program behaves. The file is read afresh by each process, so a test may change it between starts.
type Conf struct {
	qemutest.Conf
	RefusePin string // the pin of the GPIO device that qom-get and qom-set of it answer with an error; "*" for every pin
	Snoops    bool   // its LPC device has the snoop channels of the host's POST codes
	NoADC     bool   // it refuses every property of the converter's engines, as an emulator without them does
}

// Program is a fake program on disk, with the stand-ins for its firmware, and the processes it has run.
type Program struct {
	*qemutest.Program
	t *testing.T
	// Code and Vars are files that stand in for the firmware's code and its variables' template.
	Code, Vars string
	// Procs are the processes that said they started and have not been taken by Next.
	Procs chan *Proc
	own   sync.Map // of each *qemutest.Proc its *Proc
}

// NewProgram makes a fake program that behaves as Conf{} says from its next start, and removes it when t ends.
func NewProgram(t *testing.T) *Program {
	t.Helper()
	p := &Program{t: t, Procs: make(chan *Proc, 64)}
	p.Program = qemutest.NewProgram(t, qemutest.Options{Started: p.started, Heard: p.heard})
	p.Code, p.Vars = filepath.Join(p.Root, "code.fd"), filepath.Join(p.Root, "template.fd")
	for f, text := range map[string]string{p.Code: "code", p.Vars: string(NVRAM())} {
		if err := os.WriteFile(f, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

func (p *Program) started(f *qemutest.Proc) {
	own := newProc(p.t, f)
	p.own.Store(f, own)
	p.Procs <- own
}

func (p *Program) heard(f *qemutest.Proc, line json.RawMessage) {
	if own, ok := p.own.Load(f); ok {
		own.(*Proc).heard(line)
	}
}

// Configure sets how the program at path, which is this one or a rename of it, behaves from its next start.
func (p *Program) Configure(path string, c Conf) {
	p.t.Helper()
	b, err := json.Marshal(extras{c.RefusePin, c.Snoops, c.NoADC})
	if err != nil {
		p.t.Fatal(err)
	}
	c.Player = b
	p.Program.Configure(path, c.Conf)
}

// Next is the next process of the program, waited for.
func (p *Program) Next() *Proc {
	p.t.Helper()
	select {
	case f := <-p.Procs:
		return f
	case <-time.After(Failsafe):
		p.t.Fatal("no process started")
		return nil
	}
}
