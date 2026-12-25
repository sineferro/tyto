// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package emulated

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/emulated/emutest"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
)

const againLine = "the boot environment lost the file's variables again after a start over"

// overwrite writes b into the boot flash of the controller, at at, as the firmware's writes reach it.
func (r *rig) overwrite(at int, b []byte) {
	r.t.Helper()
	f, err := os.OpenFile(filepath.Join(r.dir, "flash0.img"), os.O_WRONLY, 0)
	if err != nil {
		r.t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteAt(b, int64(at)); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) envRegion() []byte {
	r.t.Helper()
	return readFile(r.t, filepath.Join(r.dir, "flash0.img"))[16*kib : 20*kib]
}

var (
	ofFile  = []string{"bootcmd=run x", "ethaddr=" + macText}
	torn    = bytes.Repeat([]byte{0x5a}, 4*kib)
	erased  = bytes.Repeat([]byte{0xff}, 4*kib)
	added   = append(slices.Clone(ofFile), "fw=its own")
	lacking = []string{"bootcmd=run x", "fw=its own"}
)

func TestRestartOnAWipedEnvironment(t *testing.T) {
	for _, c := range []struct {
		name    string
		region  []byte
		replace bool
		want    []byte // the region as the process is started again on, nil where it is not
	}{
		{"a region wiped by an update", erased, false, rawEnv(4*kib, ofFile...)},
		{"an environment that lacks one of the file's variables", rawEnv(4*kib, lacking...), false,
			rawEnv(4*kib, "bootcmd=run x", "fw=its own", "ethaddr="+macText)},
		{"a variable of the file's changed", rawEnv(4*kib, "bootcmd=other", "ethaddr="+macText), false, rawEnv(4*kib, ofFile...)},
		{"a torn region that is to be replaced", torn, true, rawEnv(4*kib, ofFile...)},
		{"an environment that holds them among the firmware's own", rawEnv(4*kib, added...), false, nil},
		{"a torn region that is to be left", torn, false, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec := clocked(time.Minute)
			rec.Environment.Replace = c.replace
			d := newDated(t, rec)
			f := d.ready()
			d.overwrite(16*kib, c.region)
			f.FirmwareReset()
			if c.want == nil {
				d.written() // the reset has been dealt with
				d.c.Close()
				if len(d.prog.Procs) > 0 || !bytes.Equal(d.envRegion(), c.region) {
					t.Error("the process was started again, or the region written")
				}
				return
			}
			select {
			case <-f.Gone:
			case <-time.After(failsafe):
				t.Fatal("the process was not ended")
			}
			if saw := f.Sync(); !slices.Contains(saw, "stop") {
				t.Errorf("the process was ended without stopping it first: %q", saw)
			}
			again := d.prog.Next()
			again.Await("cont")
			if !bytes.Equal(d.envRegion(), c.want) {
				t.Error("the region is not the file's variables")
			}
			d.noWord() // no loss
		})
	}
	t.Run("the start's words follow, with the firmware's restarts counted", func(t *testing.T) {
		const within = 10 * time.Second
		r := newRig(t)
		c := r.open(recipe(within))
		run := c.Start()
		f := r.prog.Next()
		f.Await("cont")
		f.Sync()
		r.settle()
		r.overwrite(16*kib, erased)
		f.FirmwareReset()
		r.prog.Next().Await("cont")
		r.clk.AwaitArms(t, pollEvery, 2)
		r.clk.Advance(within)
		if w := r.word(); w.Kind != NotReady || w.Run != run || w.Restarts != 1 {
			t.Errorf("told %+v, want not ready of run %d after one restart", w.Word, run)
		}
		if n := c.Restarts(); n != 1 {
			t.Errorf("the controller counts %d restarts, not the one the run before the start over made", n)
		}
	})
	t.Run("a level power line is not told as first read after a start over", func(t *testing.T) {
		r := newRig(t)
		rec, lines := recipe(time.Minute), withLines("power-out")
		l := lines.Lines["power-out"]
		l.Mode = platform.LineLevel
		rec.Lines = map[string]platform.Line{"power-out": l}
		c := r.open(rec)
		c.Start()
		f := r.prog.Next()
		f.Await("cont")
		r.armed()
		r.tick()
		if w := r.word(); w.Kind != PowerDropped {
			t.Fatalf("told %+v at power, want the level dropped", w.Word)
		}
		r.overwrite(16*kib, erased)
		n := r.clk.Armed(linesEvery)
		f.FirmwareReset()
		again := r.prog.Next()
		again.Await("cont")
		r.clk.AwaitArms(t, linesEvery, n+1)
		r.tick()
		r.noWord()
		again.SetPin("gpioG0", false)
		r.tick()
		if w := r.word(); w.Kind != PowerRaised {
			t.Errorf("told %+v after the start over, want only the move", w.Word)
		}
	})
	t.Run("one start over a run: a firmware that wipes it again boots as it is, said once", func(t *testing.T) {
		d := newDated(t, clocked(time.Minute))
		f := d.ready()
		d.overwrite(16*kib, erased)
		f.FirmwareReset()
		<-f.Gone
		again := d.prog.Next()
		again.Await("cont")
		d.written()
		for range 2 {
			d.overwrite(16*kib, erased)
			again.FirmwareReset()
			d.written()
		}
		d.c.Close()
		if len(d.prog.Procs) > 0 {
			t.Error("the process was started over twice in one run")
		}
		if n := countLines(d.log.String(), againLine); n != 1 {
			t.Errorf("the log says %d times that the firmware wiped it again", n)
		}
	})
	t.Run("a start over whose environment cannot be written is told, and nothing is started", func(t *testing.T) {
		r := newRig(t)
		c := r.open(recipe(time.Minute))
		run := c.Start()
		f := r.prog.Next()
		f.Await("cont")
		r.overwrite(16*kib, erased)
		if err := os.Chmod(filepath.Join(r.dir, "flash0.img"), 0o400); err != nil {
			t.Fatal(err)
		}
		f.FirmwareReset()
		if w := r.word(); w.Kind != Unstarted || w.Run != run {
			t.Errorf("told %+v, want run %d unstarted", w.Word, run)
		}
		r.quiet(c)
		if len(r.prog.Procs) > 0 {
			t.Error("a process was started on an environment that was not written")
		}
	})
	t.Run("an AC loss while the start over stops the process starts nothing", func(t *testing.T) {
		r := newRig(t)
		c := r.open(recipe(time.Minute))
		r.prog.Configure(r.prog.Path, qemutest.Conf{Hang: "stop"})
		f := r.start(c)
		r.overwrite(16*kib, erased)
		f.FirmwareReset()
		f.Await("stop")
		c.Stop()
		<-f.Gone
		c.Close()
		if len(r.prog.Procs) > 0 || !bytes.Equal(r.envRegion(), erased) {
			t.Error("a process was started, or the flash written, after the AC loss")
		}
	})
}

func TestFactory(t *testing.T) {
	fresh := func() []byte {
		img := emutest.Image()
		b := bytes.Repeat([]byte{0xff}, 32*kib)
		copy(b[4*kib:], img)
		copy(b, img[:kib])
		copy(b[16*kib:], rawEnv(4*kib, ofFile...))
		return b
	}
	flash := func(r *rig) []byte { return readFile(r.t, filepath.Join(r.dir, "flash0.img")) }
	opened := func(t *testing.T, within time.Duration) (*rig, *Controller, chan struct{}) {
		r := newRig(t)
		rebuilt := make(chan struct{}, 4)
		cfg := r.config(recipe(within))
		cfg.onRebuilt = func() { rebuilt <- struct{}{} }
		return r, r.openWith(cfg), rebuilt
	}
	await := func(t *testing.T, rebuilt chan struct{}) {
		t.Helper()
		select {
		case <-rebuilt:
		case <-time.After(failsafe):
			t.Fatal("the storage was not built again")
		}
	}
	t.Run("a reset to factory", func(t *testing.T) {
		t.Run("the storage is the image's again, and the emulator runs on it where it ran", func(t *testing.T) {
			const within = 10 * time.Second
			r, c, rebuilt := opened(t, within)
			f := r.start(c)
			r.settle()
			r.overwrite(24*kib, []byte("the firmware's own"))
			second := filepath.Join(r.dir, "flash1.img")
			if err := os.WriteFile(second, []byte("the firmware's own"), 0o600); err != nil {
				t.Fatal(err)
			}
			run := c.Factory()
			select {
			case <-f.Gone:
			case <-time.After(failsafe):
				t.Fatal("the process was not ended")
			}
			r.prog.Next().Await("cont")
			await(t, rebuilt)
			if !bytes.Equal(flash(r), fresh()) {
				t.Error("the boot flash is not the image's with the environment")
			}
			if !bytes.Equal(readFile(t, second), bytes.Repeat([]byte{0xff}, 8*kib)) {
				t.Error("the second flash is not as first made")
			}
			if left, err := filepath.Glob(filepath.Join(r.dir, "*.part")); err != nil || len(left) > 0 {
				t.Errorf("the build left %v, %v", left, err)
			}
			r.clk.AwaitArms(t, pollEvery, 2)
			r.clk.Advance(within)
			if w := r.word(); w.Kind != NotReady || w.Run != run || run != 2 {
				t.Errorf("told %+v, want a word of run %d, the second", w.Word, run)
			}
		})
		t.Run("an image with something unreadable where the environment is kept is built all the same", func(t *testing.T) {
			r := newRig(t)
			rebuilt := make(chan struct{}, 4)
			rec := recipe(time.Minute)
			rec.Environment.At = 4 * kib // the image's own bytes, which are no environment
			cfg := r.config(rec)
			cfg.onRebuilt = func() { rebuilt <- struct{}{} }
			c := r.openWith(cfg)
			f := r.start(c)
			c.Factory()
			await(t, rebuilt)
			<-f.Gone
			r.prog.Next().Await("cont")
			r.noWord()
		})
		t.Run("a controller that does not run is built again and not started", func(t *testing.T) {
			r, c, rebuilt := opened(t, time.Minute)
			f := r.start(c)
			c.Stop()
			<-f.Gone
			r.overwrite(24*kib, []byte("the firmware's own"))
			c.Factory()
			await(t, rebuilt)
			if len(r.prog.Procs) > 0 || !bytes.Equal(flash(r), fresh()) {
				t.Error("the emulator was started, or the flash not built again")
			}
		})
		for name, change := range map[string]func(path string) error{
			"an image that is gone": os.Remove,
			"an image that is another of the same size": func(path string) error {
				img := emutest.Image()
				img[len(img)-1] ^= 1
				return os.WriteFile(path, img, 0o600)
			},
		} {
			t.Run(name+" is told, keeps the storage, and starts nothing", func(t *testing.T) {
				r, c, rebuilt := opened(t, time.Minute)
				f := r.start(c)
				r.overwrite(24*kib, []byte("the firmware's own"))
				before := flash(r)
				if err := change(r.image); err != nil {
					t.Fatal(err)
				}
				run := c.Factory()
				await(t, rebuilt)
				<-f.Gone
				if w := r.word(); w.Kind != Unbuilt || w.Run != run || !c.Lost() {
					t.Errorf("told %+v, lost %t; want the storage not built, of run %d, and the controller lost",
						w.Word, c.Lost(), run)
				}
				if len(r.prog.Procs) > 0 || !bytes.Equal(flash(r), before) {
					t.Error("an emulator was started, or the storage changed")
				}
			})
		}
		t.Run("a reset to factory while a start over stops the process is carried out", func(t *testing.T) {
			r, c, rebuilt := opened(t, time.Minute)
			r.prog.Configure(r.prog.Path, qemutest.Conf{Hang: "stop"})
			f := r.start(c)
			r.overwrite(24*kib, []byte("the firmware's own"))
			r.overwrite(16*kib, erased)
			f.FirmwareReset()
			f.Await("stop")
			c.Factory()
			<-f.Gone
			r.prog.Next().Await("cont")
			await(t, rebuilt)
			c.Close()
			if len(r.prog.Procs) > 0 || !bytes.Equal(flash(r), fresh()) {
				t.Error("a second process was started, or the storage not built again")
			}
		})
	})
}

func TestPieceFrom(t *testing.T) {
	img := emutest.Image()
	t.Run("T-EMUC-007", func(t *testing.T) {
		t.Run("a piece takes its bytes from its offset in the image", func(t *testing.T) {
			r := newRig(t)
			rec := recipe(time.Minute)
			rec.Storage[1].Pieces = []platform.RecipePiece{{At: kib, From: kib, Length: kib}, {At: 4 * kib, From: 2 * kib}}
			r.open(rec)
			want := bytes.Repeat([]byte{0xff}, 8*kib)
			copy(want[kib:], img[kib:2*kib])
			copy(want[4*kib:], img[2*kib:])
			if got := readFile(t, filepath.Join(r.dir, "flash1.img")); !bytes.Equal(got, want) {
				t.Errorf("the second flash differs from the pieces of the image, at %d", firstDiff(got, want))
			}
		})
		for name, p := range map[string]platform.RecipePiece{
			"an offset and length past the image's end": {From: 2 * kib, Length: 2 * kib},
			"an offset at the image's end":              {From: 3 * kib},
		} {
			t.Run(name+" is refused by size, and leaves no storage", func(t *testing.T) {
				r := newRig(t)
				rec := recipe(time.Minute)
				rec.Storage[1].Pieces = []platform.RecipePiece{p}
				if _, err := Open(r.config(rec)); !errors.Is(err, ErrImageSize) {
					t.Fatalf("Open: %v", err)
				}
				noStorage(t, r.dir)
			})
		}
	})
}

func TestReplaceAndDefaults(t *testing.T) {
	const at, list = 2 * kib, "bootcmd=built in\x00bootdelay=2\x00\x00"
	// defaulted is a rig whose image holds the list, and a recipe that names size bytes of it.
	defaulted := func(t *testing.T, size platform.Size) (*rig, *platform.Recipe) {
		r := newRig(t)
		img := emutest.Image()
		copy(img[at:], list)
		if err := os.WriteFile(r.image, img, 0o600); err != nil {
			t.Fatal(err)
		}
		rec := recipe(time.Minute)
		rec.Environment.Defaults = &platform.RecipeDefaults{At: at, Size: size}
		return r, rec
	}
	over := rawEnv(4*kib, "bootcmd=run x", "bootdelay=2", "ethaddr="+macText)
	// restarted is the region after a stop, the region b, and a start.
	restarted := func(t *testing.T, r *rig, c *Controller, b []byte) []byte {
		f := r.start(c)
		c.Stop()
		<-f.Gone
		r.overwrite(16*kib, b)
		r.start(c)
		return r.envRegion()
	}
	t.Run("T-EMUC-008", func(t *testing.T) {
		t.Run("a region of other bytes declared replaced is written with the file's variables", func(t *testing.T) {
			r := newRig(t)
			rec := recipe(time.Minute)
			rec.Environment.Replace = true
			if got := restarted(t, r, r.open(rec), torn); !bytes.Equal(got, rawEnv(4*kib, ofFile...)) {
				t.Error("the region is not the file's variables")
			}
		})
		t.Run("and left alone and logged where it is not", func(t *testing.T) {
			r := newRig(t)
			if got := restarted(t, r, r.open(recipe(time.Minute)), torn); !bytes.Equal(got, torn) {
				t.Error("the region was written")
			}
			if !contains(r.log.String(), "something unreadable") {
				t.Errorf("the log %q does not say so", r.log.String())
			}
		})
	})
	t.Run("T-EMUC-009", func(t *testing.T) {
		t.Run("a blank region takes the image's defaults with the file's variables over them", func(t *testing.T) {
			r, rec := defaulted(t, platform.Size(len(list)))
			r.start(r.open(rec))
			if !bytes.Equal(r.envRegion(), over) {
				t.Errorf("the region holds %q", bytes.TrimRight(r.envRegion()[4:], "\x00"))
			}
		})
		t.Run("so does a region that is replaced", func(t *testing.T) {
			r, rec := defaulted(t, 64)
			rec.Environment.Replace = true
			if got := restarted(t, r, r.open(rec), torn); !bytes.Equal(got, over) {
				t.Errorf("the region holds %q", bytes.TrimRight(got[4:], "\x00"))
			}
		})
		t.Run("the defaults are those of the boot loader in the flash, where the image's pieces put them", func(t *testing.T) {
			r, rec := defaulted(t, 64)
			c := r.open(rec)
			f := r.start(c)
			c.Stop()
			<-f.Gone
			r.overwrite(4*kib+at, []byte("bootcmd=new list\x00bootdelay=5\x00\x00")) // an update's boot loader
			r.overwrite(16*kib, erased)
			r.start(c)
			if got := r.envRegion(); !bytes.Equal(got, rawEnv(4*kib, "bootcmd=run x", "bootdelay=5", "ethaddr="+macText)) {
				t.Errorf("the region holds %q", bytes.TrimRight(got[4:], "\x00"))
			}
		})
		t.Run("a list the flash no longer holds leaves a blank region as it is, said in the log", func(t *testing.T) {
			r, rec := defaulted(t, 64)
			c := r.open(rec)
			f := r.start(c)
			c.Stop()
			<-f.Gone
			r.overwrite(4*kib+at, bytes.Repeat([]byte{0x5a}, 64))
			r.overwrite(16*kib, erased)
			r.start(c)
			if !bytes.Equal(r.envRegion(), erased) || !contains(r.log.String(), "something unreadable") {
				t.Errorf("the region was written, or the log %q does not say it was left", r.log.String())
			}
		})
		t.Run("a list is found through a piece from inside the image, up to the end of both", func(t *testing.T) {
			r := newRig(t)
			img := emutest.Image()
			start := len(img) - len(list)
			copy(img[start:], list)
			if err := os.WriteFile(r.image, img, 0o600); err != nil {
				t.Fatal(err)
			}
			rec := recipe(time.Minute)
			rec.Environment.Defaults = &platform.RecipeDefaults{At: platform.Size(start), Size: platform.Size(len(list))}
			rec.Storage[0].Pieces = []platform.RecipePiece{{At: kib, From: platform.Size(start)}}
			r.start(r.open(rec))
			if !bytes.Equal(r.envRegion(), over) {
				t.Errorf("the region holds %q", bytes.TrimRight(r.envRegion()[4:], "\x00"))
			}
		})
		t.Run("the firmware's own environment takes none of them", func(t *testing.T) {
			r, rec := defaulted(t, 64)
			got := restarted(t, r, r.open(rec), rawEnv(4*kib, lacking...))
			if !bytes.Equal(got, rawEnv(4*kib, "bootcmd=run x", "fw=its own", "ethaddr="+macText)) {
				t.Errorf("the region holds %q", bytes.TrimRight(got[4:], "\x00"))
			}
		})
		for name, c := range map[string]struct {
			shape func(*platform.Recipe)
			is    error
		}{
			"a list larger than its size": {func(r *platform.Recipe) {
				r.Environment.Defaults.Size = platform.Size(len(list) - 1)
			},
				ErrDefaults},
			"a list that starts inside an entry": {func(r *platform.Recipe) { r.Environment.Defaults.At = at + 7 },
				ErrDefaults},
			"a list that no piece of the boot flash holds": {func(r *platform.Recipe) {
				r.Storage[0].Pieces = []platform.RecipePiece{{At: 4 * kib, Length: kib}}
			}, ErrDefaults},
			"a list that starts before its piece does": {func(r *platform.Recipe) {
				r.Storage[0].Pieces = []platform.RecipePiece{{At: 4 * kib, From: at + 8, Length: kib / 2}}
			}, ErrDefaults},
			"a list past the image's end": {func(r *platform.Recipe) { r.Environment.Defaults.At = 3*kib - 8 }, ErrImageSize},
			"defaults and variables that do not fit the environment": {func(r *platform.Recipe) {
				r.Environment.Size = 56
			}, ErrSettings},
		} {
			t.Run(name+" is refused, and the start not made", func(t *testing.T) {
				r, rec := defaulted(t, 64)
				c.shape(rec)
				if _, err := Open(r.config(rec)); !errors.Is(err, c.is) {
					t.Fatalf("Open: %v, want %v", err, c.is)
				}
				noStorage(t, r.dir)
			})
		}
	})
}

func TestRestartedWord(t *testing.T) {
	t.Run("a reset of the firmware's own is told with its run, and one that was asked for is not", func(t *testing.T) {
		r := newRig(t)
		cfg := r.config(recipe(time.Hour))
		words, resets := make(chan Word, 8), make(chan struct{}, 8)
		cfg.Tell = func(w Word) { words <- w }
		cfg.onReset = func() { resets <- struct{}{} }
		c := r.openWith(cfg)
		f := r.running(c)
		c.Reset()
		await(t, resets, "the reset that was asked for")
		f.FirmwareReset()
		await(t, resets, "the firmware's own")
		select {
		case w := <-words:
			if w != (Word{Kind: Restarted, Run: 1}) {
				t.Errorf("told %+v", w)
			}
		case <-time.After(failsafe):
			t.Fatal("the firmware's reset was not told")
		}
		c.Close()
		if len(words) != 0 {
			t.Errorf("told %+v as well", <-words)
		}
	})
	t.Run("the firmware's resets that wait for Tell with no other word between them are told as one", func(t *testing.T) {
		const within = 10 * time.Second
		r := newRig(t)
		cfg := r.config(recipe(within))
		words, resets, held := make(chan Word, 256), make(chan struct{}, 256), make(chan struct{})
		cfg.Tell = func(w Word) {
			words <- w
			<-held
		}
		cfg.onReset = func() { resets <- struct{}{} }
		release := sync.OnceFunc(func() { close(held) })
		c := r.openWith(cfg)
		t.Cleanup(release)
		f := r.running(c)
		reset := func(n int) {
			for range n {
				f.FirmwareReset()
				await(t, resets, "a reset")
			}
		}
		reset(1)
		<-words
		reset(100)
		r.clk.Advance(within)
		r.awaitQueued(1)
		reset(100)
		f.Die()
		r.awaitQueued(2)
		release()
		want := []Kind{Restarted, NotReady, Restarted, Lost}
		for i, k := range want {
			select {
			case w := <-words:
				if w.Kind != k {
					t.Fatalf("word %d is %+v, want the kinds %v", i+2, w, want)
				}
			case <-time.After(failsafe):
				t.Fatalf("word %d was not told", i+2)
			}
		}
	})
}
