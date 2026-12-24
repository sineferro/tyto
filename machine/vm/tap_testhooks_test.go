// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package vm

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/machine/backend"
)

// play opens a VM whose program plays the recording, and gives the VM the start.
func play(t *testing.T, r *rig, recording string, tap *Tap) (*VM, *fake) {
	t.Helper()
	path := filepath.Join(r.root, "recording")
	if err := os.WriteFile(path, []byte(recording), 0o600); err != nil {
		t.Fatal(err)
	}
	r.configure(fakeConf{Recording: path})
	c := r.config()
	c.Tap = tap
	v := r.openWith(c)
	v.Do(order(backend.Start, 1))
	return v, r.next()
}

// A recording played through the VM is what the tap records.
func TestTapRecordsWhatWasPlayed(t *testing.T) {
	r := newRig(t)
	var out bytes.Buffer
	console := newSaid(t)
	v, f := play(t, r, qemutest.MadeUp, &Tap{Out: &out, Guest: "made up", Console: console.write})
	r.wantTold(v, off(1))
	console.until("bye\r\n") // the console is played apart from the monitor, so it may come after the word
	v.Close()
	if f.Mismatch() != "" {
		t.Fatalf("the VM sent what was not recorded: %s", f.Mismatch())
	}
	want, err := qemutest.ReadRecording(strings.NewReader(qemutest.MadeUp))
	if err != nil {
		t.Fatal(err)
	}
	got, err := qemutest.ReadRecording(&out)
	if err != nil {
		t.Fatalf("what the tap wrote: %v\n%s", err, out.String())
	}
	if got.QEMU != want.QEMU || got.Guest != want.Guest {
		t.Errorf("head %q %q, want %q %q", got.QEMU, got.Guest, want.QEMU, want.Guest)
	}
	// The console and the monitor are two streams, so only each one's order is kept.
	split := func(steps []qemutest.Step) (messages []qemutest.Step, text string) {
		for _, s := range steps {
			if s.Console != "" {
				text += s.Console
			} else {
				messages = append(messages, s)
			}
		}
		return
	}
	gotMsgs, gotText := split(got.Steps)
	wantMsgs, wantText := split(want.Steps)
	if len(gotMsgs) != len(wantMsgs) {
		t.Fatalf("recorded %d messages, want %d", len(gotMsgs), len(wantMsgs))
	}
	for i := range wantMsgs {
		if !bytes.Equal(gotMsgs[i].To, wantMsgs[i].To) || !bytes.Equal(gotMsgs[i].From, wantMsgs[i].From) {
			t.Errorf("message %d: %s %s, want %s %s", i, gotMsgs[i].To, gotMsgs[i].From, wantMsgs[i].To, wantMsgs[i].From)
		}
	}
	if gotText != wantText || console.all() != wantText {
		t.Errorf("console text %q, and given to the tap's reader %q, want %q", gotText, console.all(), wantText)
	}
}

// The process that proves the settings is not part of a recording, and a VM with no tap records nothing.
func TestTapSkipsTheProof(t *testing.T) {
	r := newRig(t)
	var out bytes.Buffer
	c := r.config()
	c.Tap = &Tap{Out: &out}
	r.openWith(c)
	if out.Len() != 0 {
		t.Errorf("the tap holds %q", out.String())
	}
}

// What the scripted program does not find next in the recording, it says, and it goes.
func TestScriptedProgramRequiresTheRecording(t *testing.T) {
	r := newRig(t)
	running := qemutest.MadeUp[:strings.LastIndex(strings.TrimSpace(qemutest.MadeUp), "\n")+1]
	v, f := play(t, r, running, nil)
	f.Sync()
	v.Do(order(backend.Press, 1))
	<-f.Gone
	if f.Mismatch() == "" {
		t.Error("the program did not say what it found")
	}
	r.wantTold(v, lost(1))
}

func TestTypingAtTheConsole(t *testing.T) {
	r := newRig(t)
	v := r.open()
	f := r.start(v, 1)
	if err := v.Type("hello"); err != nil {
		t.Fatal(err)
	}
	if got := f.Typed(5); got != "hello" {
		t.Errorf("typed %q", got)
	}
	v.Do(order(backend.Kill, 1))
	if v.Type("x") == nil {
		t.Error("typed at a console that is gone")
	}
}
