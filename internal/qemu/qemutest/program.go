// SPDX-License-Identifier: BSD-3-Clause

// Package qemutest is the fake program that stands in for QEMU in tests of what runs it, a host's virtual machine or an
// emulated controller: the test binary itself, linked under a name and run again, which plays a monitor and a console
// from a script or a recording over the descriptors it is passed, and tells the test what it was asked. Processes are
// real, so that a start, a kill, a loss and a hang are too. A test binary that uses it calls Main first in its TestMain.
package qemutest

import (
	"bytes"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/roost/testing/testkit"
)

// NoSandbox is what a test's settings say of the program's sandbox: off on a system other than Linux, which has none.
const NoSandbox = runtime.GOOS != "linux"

// Program is a fake program on disk, with the stand-ins for its firmware, and the processes it has run.
type Program struct {
	t    *testing.T
	ln   net.Listener
	Root string // a short directory of the program's, which a socket's name fits in
	Path string // the program
	// Code and Vars are files that stand in for the firmware's code and its variables' template.
	Code, Vars string
	// Procs are the processes that said they started and have not been taken by Next.
	Procs chan *Proc
}

// NewProgram makes a fake program that behaves as Conf{} says from its next start, and removes it when t ends.
func NewProgram(t *testing.T) *Program {
	t.Helper()
	root := testkit.SocketDir(t) // a controller's directory is under it, and its sockets there
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	p := &Program{t: t, Root: root, Path: filepath.Join(root, "fake"), Procs: make(chan *Proc, 64),
		Code: filepath.Join(root, "code.fd"), Vars: filepath.Join(root, "template.fd")}
	if err := os.Symlink(self, p.Path); err != nil {
		t.Fatal(err)
	}
	for f, text := range map[string]string{p.Code: "code", p.Vars: string(NVRAM())} {
		if err := os.WriteFile(f, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if p.ln, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.ln.Close() })
	p.Configure(p.Path, Conf{})
	go p.accept()
	return p
}

// Configure sets how the program at path, which is this one or a rename of it, behaves from its next start.
func (p *Program) Configure(path string, c Conf) {
	p.t.Helper()
	c.Ctl = p.ln.Addr().String()
	if err := writeConf(path+".json", c); err != nil {
		p.t.Fatal(err)
	}
}

// Died is the arguments of each start of the program at path that died as its Conf said, in order.
func (p *Program) Died(path string) [][]string {
	p.t.Helper()
	b, err := os.ReadFile(path + ".died")
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		p.t.Fatal(err)
	}
	var out [][]string
	for line := range bytes.Lines(b) {
		var args []string
		if err := json.Unmarshal(line, &args); err != nil {
			p.t.Fatal(err)
		}
		out = append(out, args)
	}
	return out
}

func (p *Program) accept() {
	for {
		conn, err := p.ln.Accept()
		if err != nil {
			return
		}
		f, ok := newProc(p.t, conn)
		if !ok {
			continue
		}
		p.t.Cleanup(func() {
			_ = syscall.Kill(f.PID, syscall.SIGKILL)
			if f.Stray != 0 {
				_ = syscall.Kill(f.Stray, syscall.SIGKILL)
			}
		})
		// Listed before it may go on, so that a node it greets has it listed; the test's lines wait behind the go.
		f.wmu.Lock()
		p.Procs <- f
		f.write(map[string]any{"go": true})
		f.wmu.Unlock()
	}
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
