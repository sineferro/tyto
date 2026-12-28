// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package emulated

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/emulated/emutest"
)

// renewing is moving with a value on gone each time the storage of the controller before is gone.
func renewing(t *testing.T) (r *rig, c *Controller, next func(), gone chan struct{}) {
	t.Helper()
	r = newRig(t)
	gone = make(chan struct{}, 4)
	macs := make(chan [6]byte, 1)
	macs <- macOne
	cfg := r.config(recipe(time.Minute))
	cfg.onRebuilt = func() { gone <- struct{}{} }
	cfg.MACs = func() map[string][6]byte {
		mac := <-macs
		macs <- mac
		return map[string][6]byte{"eth0": mac}
	}
	return r, r.openWith(cfg), func() {
		mac := <-macs
		mac[5] = 1
		macs <- mac
	}, gone
}

func awaitGone(t *testing.T, gone <-chan struct{}) {
	t.Helper()
	select {
	case <-gone:
	case <-time.After(failsafe):
		t.Fatal("the storage was not renewed")
	}
}

func imageFlash(mac string) []byte {
	img := emutest.Image()
	b := bytes.Repeat([]byte{0xff}, 32*kib)
	copy(b[4*kib:], img)
	copy(b, img[:kib])
	copy(b[16*kib:], rawEnv(4*kib, "bootcmd=run x", "ethaddr="+mac))
	return b
}

func storageLeft(t *testing.T, dir string) []string {
	t.Helper()
	var left []string
	for _, pattern := range []string{"flash*.img", "*" + partSuffix} {
		found, err := filepath.Glob(filepath.Join(dir, pattern))
		if err != nil {
			t.Fatal(err)
		}
		left = append(left, found...)
	}
	return left
}

// Another controller in the place of one has nothing of what that one stored, and the numbers of its own.
func TestRenew(t *testing.T) {
	flash := func(r *rig) []byte { return readFile(r.t, filepath.Join(r.dir, "flash0.img")) }
	t.Run("the old one's process and files are gone at once, and the next start builds from the image", func(t *testing.T) {
		r, c, next, gone := renewing(t)
		f := r.running(c)
		r.overwrite(24*kib, []byte("the firmware's own"))
		next()
		c.Stop()
		c.Renew()
		awaitGone(t, gone)
		<-f.Gone
		if left := storageLeft(t, r.dir); len(left) > 0 || len(r.prog.Procs) > 0 {
			t.Fatalf("before the start there are %q and %d processes", left, len(r.prog.Procs))
		}
		run := c.Seat()
		again := r.prog.Next()
		again.Await("cont")
		if got := cardOf(again); got != macNext || !bytes.Equal(flash(r), imageFlash(macNext)) {
			t.Errorf("the new one has the card %q, or a boot flash that is not the image's", got)
		}
		if run != 2 || c.Lost() || len(c.Waiting()) != 0 {
			t.Errorf("run %d, lost %t, %q wait", run, c.Lost(), c.Waiting())
		}
		r.overwrite(24*kib, []byte("the new one's own"))
		kept := flash(r)
		c.Stop()
		c.Seat()
		r.prog.Next().Await("cont")
		if !bytes.Equal(flash(r), kept) {
			t.Error("the start after it built the storage again")
		}
	})
	t.Run("one opened again before its first start is built from the image too", func(t *testing.T) {
		r, c, _, gone := renewing(t)
		r.running(c)
		r.overwrite(24*kib, []byte("the firmware's own"))
		c.Renew()
		awaitGone(t, gone)
		c.Close()
		r.running(r.open(recipe(time.Minute)))
		if !bytes.Equal(flash(r), imageFlash(macText)) {
			t.Error("the boot flash is not the image's")
		}
	})
	t.Run("without the image nothing starts, as often as it is tried, and with it again it does", func(t *testing.T) {
		r, c, _, gone := renewing(t)
		r.running(c)
		img := readFile(t, r.image)
		if err := os.Remove(r.image); err != nil {
			t.Fatal(err)
		}
		c.Stop()
		c.Renew()
		awaitGone(t, gone)
		for range 2 {
			run := c.Seat()
			if w := r.word(); w.Kind != Unbuilt || w.Run != run || !c.Lost() {
				t.Errorf("told %+v, lost %t; want the storage of run %d not built", w.Word, c.Lost(), run)
			}
		}
		if left := storageLeft(t, r.dir); len(left) > 0 || len(r.prog.Procs) > 0 {
			t.Errorf("there are %q and %d processes", left, len(r.prog.Procs))
		}
		if err := os.WriteFile(r.image, img, 0o600); err != nil {
			t.Fatal(err)
		}
		c.Seat()
		r.prog.Next().Await("cont")
		if c.Lost() || !bytes.Equal(flash(r), imageFlash(macText)) {
			t.Error("the start with the image again did not build from it")
		}
	})
}

// A flash that a part of the machine holds is that part's, which stays.
func TestRenewLeavesHeldFlash(t *testing.T) {
	r := newRig(t)
	gone := make(chan struct{}, 4)
	cfg := r.config(heldRecipe())
	cfg.onRebuilt = func() { gone <- struct{}{} }
	cfg.Version = func(string, string) string { return "2.4.1" }
	c := r.openWith(cfg)
	held := filepath.Join(r.dir, "flash2.img")
	writeImage(t, held, "3.0.0")
	was := readFile(t, held)
	c.Renew()
	awaitGone(t, gone)
	if !bytes.Equal(readFile(t, held), was) {
		t.Error("the part's flash changed")
	}
	if _, err := os.Stat(filepath.Join(r.dir, "flash0.img")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the controller's own flash: %v, want it gone", err)
	}
}

// A controller seated beside a computer that ran on orders nothing by the level at which it finds its power line, and what it
// does with the line later is told.
func TestSeatOrdersNothing(t *testing.T) {
	r := newRig(t)
	rec, lines := recipe(time.Minute), withLines("power-out")
	l := lines.Lines["power-out"]
	l.Mode = platform.LineLevel
	rec.Lines = map[string]platform.Line{"power-out": l}
	c := r.open(rec)
	run := c.Seat()
	f := r.prog.Next()
	f.Await("cont")
	r.armed()
	r.tick()
	r.noWord()
	f.SetPin("gpioG0", false)
	r.tick()
	if w := r.word(); w.Kind != PowerRaised || w.Run != run {
		t.Errorf("told %+v, want the move, of run %d", w.Word, run)
	}
}
