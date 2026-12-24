// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package emulated

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/emulated/ffs"
)

const heldSize = 16 * kib

// heldRecipe is recipe with a third flash, a part's own.
func heldRecipe() *platform.Recipe {
	r := recipe(time.Minute)
	// Before the eMMC, so that what follows it is built again too.
	r.Storage = slices.Insert(r.Storage, 2, platform.RecipeStorage{As: "flash", Index: indexed(3), Size: heldSize,
		Holds: &platform.RecipeHolds{Component: "bios", Firmware: "fw", Format: platform.FormatFFS}})
	return r
}

func every(string) bool { return true }

// redated dates the flash at path at the hour of a day long after any it has had, whatever was written to it.
func redated(t *testing.T, path string, hour int) {
	t.Helper()
	at := time.Date(2100, 1, 1, hour, 0, 0, 0, time.UTC)
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

// backdated has write change the flash at path and gives the file back the time it had.
func backdated(t *testing.T, path string, write func()) {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	write()
	if err := os.Chtimes(path, st.ModTime(), st.ModTime()); err != nil {
		t.Fatal(err)
	}
}

// clearBlock zeroes a block of the chip that no partition has, which changes its bytes and not its version.
func clearBlock(t *testing.T, path string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteAt(make([]byte, 4096), 2*4096); err != nil {
		t.Fatal(err)
	}
}

// writeImage overwrites the held flash at path, as the firmware would, with an image of version.
func writeImage(t *testing.T, path, version string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(bytes.Repeat([]byte{0xff}, heldSize)); err != nil {
		t.Fatal(err)
	}
	if err := ffs.Write(f, heldSize, version); err != nil {
		t.Fatal(err)
	}
}

func TestHeldFlash(t *testing.T) {
	opened := func(t *testing.T, version string) (*rig, *Controller, chan struct{}, string) {
		t.Helper()
		r := newRig(t)
		rebuilt := make(chan struct{}, 4)
		cfg := r.config(heldRecipe())
		cfg.onRebuilt = func() { rebuilt <- struct{}{} }
		cfg.Version = func(component, firmware string) string {
			if component != "bios" || firmware != "fw" {
				return ""
			}
			return version
		}
		return r, r.openWith(cfg), rebuilt, filepath.Join(r.dir, "flash2.img")
	}
	read := func(t *testing.T, c *Controller, want string, valid, rewritten bool) {
		t.Helper()
		got := c.ReadHeld(every)
		if len(got) != 1 || got[0] != (HeldImage{Component: "bios", Firmware: "fw", Version: want, Valid: valid,
			Rewritten: rewritten}) {
			t.Errorf("ReadHeld = %+v, want %q, valid %v, rewritten %v", got, want, valid, rewritten)
		}
	}
	t.Run("T-EMUC-105", func(t *testing.T) {
		t.Run("it is built to hold the machine's version, on a chip otherwise blank", func(t *testing.T) {
			_, c, _, path := opened(t, "2.4.1")
			read(t, c, "2.4.1", true, false)
			got := readFile(t, path)
			if len(got) != heldSize || !bytes.Equal(got[2*4096:3*4096], bytes.Repeat([]byte{0xff}, 4096)) {
				t.Errorf("the held flash is %d bytes, or not blank between its partitions", len(got))
			}
		})
		t.Run("a version the format cannot hold refuses the start, and leaves no storage", func(t *testing.T) {
			for _, v := range []string{"", "two\nlines"} {
				r := newRig(t)
				cfg := r.config(heldRecipe())
				cfg.Version = func(string, string) string { return v }
				if c, err := Open(cfg); !errors.Is(err, ErrVersion) {
					t.Errorf("Open with the version %q = %v", v, err)
					if c != nil {
						c.Close()
					}
				}
				noStorage(t, r.dir)
			}
		})
		t.Run("what the firmware wrote is what is read", func(t *testing.T) {
			_, c, _, path := opened(t, "2.4.1")
			backdated(t, path, func() { writeImage(t, path, "3.0") })
			read(t, c, "3.0", true, true)
			read(t, c, "3.0", true, false)
			if err := os.WriteFile(path, bytes.Repeat([]byte{0xff}, heldSize), 0o600); err != nil {
				t.Fatal(err)
			}
			read(t, c, "", false, true)
		})
		t.Run("the bytes it had are no reflash, whenever the file is dated", func(t *testing.T) {
			_, c, _, path := opened(t, "2.4.1")
			writeImage(t, path, "2.4.1")
			redated(t, path, 1)
			read(t, c, "2.4.1", true, false)
		})
		t.Run("other bytes with the version and the time it had are a reflash, told once", func(t *testing.T) {
			_, c, _, path := opened(t, "2.4.1")
			backdated(t, path, func() { clearBlock(t, path) })
			read(t, c, "2.4.1", true, true)
			read(t, c, "2.4.1", true, false)
		})
		t.Run("a reflash while the controller was closed is seen at the next read", func(t *testing.T) {
			r, c, _, path := opened(t, "2.4.1")
			read(t, c, "2.4.1", true, false)
			cfg := c.cfg
			c.Close()
			backdated(t, path, func() { writeImage(t, path, "3.0") })
			read(t, r.openWith(cfg), "3.0", true, true)
		})
		t.Run("a flash that was gone and is built again is no reflash", func(t *testing.T) {
			r, c, _, path := opened(t, "2.4.1")
			cfg := c.cfg
			c.Close()
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			cfg.Version = func(string, string) string { return "5.0" }
			read(t, r.openWith(cfg), "5.0", true, false)
		})
		t.Run("only the flashes of the parts asked for are read", func(t *testing.T) {
			_, c, _, _ := opened(t, "2.4.1")
			var asked []string
			got := c.ReadHeld(func(part string) bool { asked = append(asked, part); return false })
			if got != nil || !slices.Equal(asked, []string{"bios"}) {
				t.Errorf("ReadHeld = %+v after asking of %v", got, asked)
			}
		})
		t.Run("a flash that is gone says nothing of its image", func(t *testing.T) {
			_, c, _, path := opened(t, "2.4.1")
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if got := c.ReadHeld(every); len(got) != 1 || got[0].Err == nil || got[0].Valid {
				t.Errorf("ReadHeld = %+v, want an error", got)
			}
		})
		t.Run("a recipe with none reads nothing", func(t *testing.T) {
			r := newRig(t)
			if got := r.open(recipe(time.Minute)).ReadHeld(every); got != nil {
				t.Errorf("ReadHeld = %+v", got)
			}
		})
	})
	t.Run("T-EMUC-108", func(t *testing.T) {
		r, c, rebuilt, path := opened(t, "2.4.1")
		writeImage(t, path, "3.0")
		before := readFile(t, path)
		own := filepath.Join(r.dir, "flash1.img")
		if err := os.WriteFile(own, []byte("the firmware's own"), 0o600); err != nil {
			t.Fatal(err)
		}
		later := filepath.Join(r.dir, "emmc0.img")
		made := readFile(t, later)
		if err := os.WriteFile(later, []byte("the firmware's own"), 0o600); err != nil {
			t.Fatal(err)
		}
		c.Factory()
		select {
		case <-rebuilt:
		case <-time.After(failsafe):
			t.Fatal("the storage was not built again")
		}
		if !bytes.Equal(readFile(t, own), bytes.Repeat([]byte{0xff}, 8*kib)) {
			t.Error("the controller's flash was not built again")
		}
		if !bytes.Equal(readFile(t, later), made) {
			t.Error("the drive after the part's flash was not built again")
		}
		if !bytes.Equal(readFile(t, path), before) {
			t.Error("the factory default changed the part's flash")
		}
	})
}
