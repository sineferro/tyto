// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// wiped says whether the boot environment no longer holds the file's variables, so that a start would write it. One that is
// unreadable and to be left is not: starting again would change nothing.
func (c *Controller) wiped() bool {
	if c.cfg.Recipe.Environment == nil {
		return false
	}
	f, err := os.Open(filepath.Join(c.cfg.Directory, storageNames(c.cfg.Recipe)[0]))
	if err != nil {
		return false
	}
	defer f.Close()
	b, err := pending(f, c.cfg.Recipe, c.cfg.MACs, c.defaultsAt)
	return err == nil && b != nil
}

// startOver asks for r's process to be ended and started again on the same storage: the emulator holds the flash in memory,
// and would not see the environment written to its file.
func (c *Controller) startOver(r *run) {
	c.mu.Lock()
	c.over = r
	c.mu.Unlock()
	c.order(again)
}

// restart carries out startOver, unless the run has since ended or is to, which is judged again once the emulator has
// stopped, as one step with taking the run off the controller. The emulator is stopped first, so that it completes what it
// was writing to the flash. The new run is of the same start, and keeps its count of the firmware's restarts.
func (c *Controller) restart() {
	c.mu.Lock()
	r := c.over
	c.over = nil
	stale := r == nil || r != c.cur || r.ours
	c.mu.Unlock()
	if stale {
		return
	}
	_ = r.client.Execute("stop")
	c.mu.Lock()
	took := r == c.cur && !r.ours
	if took {
		c.cur, r.ours = nil, true
	}
	restarts := r.restarts
	c.mu.Unlock()
	if took {
		r.finish()
		c.launch(r.number, restarts, true, false)
	}
}

// Factory stops the emulator, builds the storage anew from the image and starts it again where it ran. It returns at once,
// with the number of the run it launches where it launches one.
func (c *Controller) Factory() uint64 {
	c.interrupt()
	return c.order(factory)
}

// rebuild carries out Factory, as the run of the start number.
func (c *Controller) rebuild(number uint64) {
	defer c.hookRebuilt()
	c.mu.Lock()
	running, last := c.cur != nil, c.last
	c.mu.Unlock()
	c.end()
	if last != nil {
		last.gs.Wait()
	}
	if err := c.fresh(); err != nil {
		c.logLine("the storage of the emulator could not be built again from the image")
		c.tell(Word{Kind: Unbuilt, Run: number})
		return
	}
	if running {
		c.launch(number, 0, false, false)
	}
}

// fresh builds the storage as at the first start, with the boot environment written, beside the old, and puts it in its
// place: only from the image the controller was opened with.
func (c *Controller) fresh() error {
	if sum, err := imageSum(c.cfg.Image); err != nil || sum != c.sum {
		return ErrImage
	}
	dir, err := os.MkdirTemp(c.cfg.Directory, "factory*"+partSuffix)
	if err != nil {
		return ErrDirectory
	}
	defer os.RemoveAll(dir)
	// A part's flash is the part's own: it is not built again.
	if err := build(dir, c.cfg.Image, c.cfg.Recipe, nil); err != nil {
		return err
	}
	if err := reconcile(dir, c.cfg.Recipe, c.cfg.MACs, c.defaultsAt); err != nil && !errors.Is(err, errUnreadable) {
		return err
	}
	var names []string
	for i, n := range storageNames(c.cfg.Recipe) {
		if c.cfg.Recipe.Storage[i].Holds == nil {
			names = append(names, n)
		}
	}
	if err := swap(dir, c.cfg.Directory, names); err != nil {
		return ErrDirectory
	}
	return nil
}

// swap puts the files of names in from in their places in to. The old files are moved aside into from first, and on a
// failure every one is put back, so that the storage is never part new and part old; only a failure of a rename back,
// in the same directory as the one that worked, leaves it mixed.
func swap(from, to string, names []string) error {
	var aside, placed []string
	undo := func(err error) error {
		for _, n := range placed {
			err = errors.Join(err, os.Rename(filepath.Join(to, n), filepath.Join(from, n)))
		}
		for _, n := range aside {
			err = errors.Join(err, os.Rename(filepath.Join(from, n+".old"), filepath.Join(to, n)))
		}
		return err
	}
	for _, n := range names {
		err := os.Rename(filepath.Join(to, n), filepath.Join(from, n+".old"))
		switch {
		case err == nil:
			aside = append(aside, n)
		case !errors.Is(err, fs.ErrNotExist):
			return undo(err)
		}
	}
	for _, n := range names {
		if err := os.Rename(filepath.Join(from, n), filepath.Join(to, n)); err != nil {
			return undo(err)
		}
		placed = append(placed, n)
	}
	return nil
}
