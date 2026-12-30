// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package vm

import (
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/libhootl/testing/await"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/machine/backend"
)

// said is what a guest's console has written, and what a test has read of it.
type said struct {
	t    *testing.T
	mu   sync.Mutex
	text strings.Builder
	more chan struct{}
	read int
}

func newSaid(t *testing.T) *said { return &said{t: t, more: make(chan struct{}, 1)} }

func (s *said) write(b []byte) {
	s.mu.Lock()
	s.text.Write(b)
	s.mu.Unlock()
	select {
	case s.more <- struct{}{}:
	default:
	}
}

func (s *said) all() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.text.String()
}

// until waits for the console to say what, which it has not said before a call that has taken it.
func (s *said) until(what string) {
	s.t.Helper()
	timeout := time.After(failsafe)
	for {
		s.mu.Lock()
		all := s.text.String()
		if i := strings.Index(all[s.read:], what); i >= 0 {
			s.read += i + len(what)
			s.mu.Unlock()
			return
		}
		s.mu.Unlock()
		select {
		case <-s.more:
		case <-timeout:
			s.t.Fatalf("the console never said %q", what)
		}
	}
}

// nmiReplay is a VM whose program plays the recorded run of a guest that is sent an NMI, started, and with the guest's first
// count read at its console: the VM, its process, the console and what the tap wrote.
func nmiReplay(t *testing.T) (*rig, *VM, *fake, *said, *await.Output) {
	t.Helper()
	r := newRig(t)
	path, err := filepath.Abs(filepath.Join("testdata", "nmi.rec"))
	if err != nil {
		t.Fatal(err)
	}
	r.configure(fakeConf{Recording: path})
	console := newSaid(t)
	c := r.config()
	var out await.Output
	c.Tap = &Tap{Out: &out, Guest: "made up", Console: console.write}
	v := r.openWith(c)
	v.Do(order(backend.Start, 1))
	f := r.next()
	console.until("ready")
	must(t, v.Type("nmi\n"))
	console.until("nmi 0")
	return r, v, f, console, &out
}

// A recorded run of a guest that is sent an NMI plays through the VM: the program is asked what it was asked then, and
// nothing is told of it to the machine but the firmware's handover.
func TestReplayNMI(t *testing.T) {
	r, v, f, console, out := nmiReplay(t)
	v.Do(order(backend.NMI, 1))
	must(t, v.Type("nmi\n"))
	console.until("nmi 1")
	r.wantTold(v, booted(1, true))
	v.Close()
	if f.Mismatch() != "" {
		t.Errorf("the VM sent what was not recorded: %s", f.Mismatch())
	}
	got, err := qemutest.ReadRecording(strings.NewReader(out.String()))
	if err != nil {
		t.Fatalf("what the tap wrote: %v", err)
	}
	typed := 0
	for _, s := range got.Steps {
		if s.Typed == "nmi\n" {
			typed++
		}
	}
	if typed != 2 {
		t.Errorf("the tap recorded %d typings of the command, want 2", typed)
	}
}

// A command that the recording has the VM send before what is typed next, and that the VM did not send, is a mismatch once
// that is typed.
func TestReplayMissesACommand(t *testing.T) {
	_, v, f, console, _ := nmiReplay(t)
	must(t, v.Type("nmi\n"))
	console.until("nmi 1")
	v.Close()
	if got := f.Mismatch(); !strings.Contains(got, "inject-nmi") {
		t.Errorf("the program found %q, want the command never sent", got)
	}
}

// What the console says before the program's greeting gives its version is kept until the head is written, which comes first.
func TestTapHeadComesFirst(t *testing.T) {
	var out await.Output
	tap := &Tap{Out: &out, Guest: "made up"}
	tap.line(map[string]any{"console": "early"})
	if out.String() != "" {
		t.Fatalf("the tap wrote %q before its head", out.String())
	}
	(&tapped{t: tap}).head([]byte(`{"version":{"qemu":{"major":11,"minor":1,"micro":3}}}`))
	got, err := qemutest.ReadRecording(strings.NewReader(out.String()))
	if err != nil || got.QEMU != "11.1.3" || got.Guest != "made up" || len(got.Steps) != 1 || got.Steps[0].Console != "early" {
		t.Errorf("the tap wrote %q: %+v, %v", out.String(), got, err)
	}
}
