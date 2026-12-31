// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/sineferro/libhootl/files/wholefile"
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
	b, err := pending(f, c.cfg.Recipe, c.given(), c.defaultsAt)
	return err == nil && b != nil
}

// startOver asks for r's process to be ended and started again on the same storage: the emulator holds the flash in memory,
// and would not see the environment written to its file, and gives a port its address only as it starts. wiped says that the
// environment had lost the file's variables.
func (c *Controller) startOver(r *run, wiped bool) {
	c.mu.Lock()
	c.over, c.overWiped = r, wiped
	c.mu.Unlock()
	c.order(again)
}

// restart carries out startOver, unless the run has since ended or is to.
func (c *Controller) restart() {
	c.mu.Lock()
	r := c.over
	over := c.overWiped
	c.over = nil
	stale := r == nil || r != c.cur || r.ours
	c.mu.Unlock()
	if !stale {
		c.relaunch(r, r.over || over)
	}
}

// relaunch ends r and starts the emulator again on the same storage, unless the run has ended or is to, which is judged once the
// emulator has stopped, as one step with taking the run off the controller. The emulator is stopped first, so that it completes
// what it was writing to the flash. The new run is of the same start, and keeps its count of the firmware's restarts.
func (c *Controller) relaunch(r *run, over bool) {
	_ = r.client.Run(r.ctx, "stop", nil)
	c.mu.Lock()
	took := r == c.cur && !r.ours
	if took {
		c.cur, r.ours = nil, true
	}
	restarts := r.restarts
	c.mu.Unlock()
	if took {
		c.finish(r)
		c.tell(Word{Kind: StartedOver, Run: r.number}) // ahead of all that the new one has to tell
		c.launch(r.number, restarts, over, false)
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
	if c.rebuilt(number) && running {
		c.launch(number, 0, false, false)
	}
}

// rebuilt builds the storage anew for the start of the number, and says whether it could, which it tells where not.
func (c *Controller) rebuilt(number uint64) bool {
	if err := c.fresh(); err != nil {
		c.logLine("the storage of the emulator could not be built again from the image")
		c.fail(Unbuilt, number)
		return false
	}
	c.renewed = false
	return true
}

// Renew makes the controller another one of its kind, which has never run: it kills the emulator and removes the storage, and
// the next start builds it from the image, or launches nothing where it cannot. It returns at once.
func (c *Controller) Renew() {
	c.interrupt()
	c.order(renew)
}

// renew carries out Renew. The old files go now, so that no other run of the program finds them; one that would not go is
// replaced by the build.
func (c *Controller) renew() {
	defer c.hookRebuilt()
	c.mu.Lock()
	last := c.last
	c.mu.Unlock()
	c.end()
	if last != nil {
		last.gs.Wait()
	}
	c.renewed = true
	dir, err := os.MkdirTemp(c.cfg.Directory, "replaced*"+partSuffix)
	if err != nil {
		return
	}
	defer os.RemoveAll(dir)
	_ = swap(dir, c.cfg.Directory, c.ownStorage(), nil)
}

// ownStorage is the names of the storage files that are the controller's: a part's flash is the part's own.
func (c *Controller) ownStorage() []string {
	var names []string
	for i, n := range storageNames(c.cfg.Recipe) {
		if c.cfg.Recipe.Storage[i].Holds == nil {
			names = append(names, n)
		}
	}
	return names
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
	if err := build(dir, c.cfg.Image, c.cfg.Recipe, nil); err != nil {
		return err
	}
	if err := reconcile(dir, c.cfg.Recipe, c.cfg.MACs(), c.defaultsAt); err != nil && !errors.Is(err, errUnreadable) {
		return err
	}
	names := c.ownStorage()
	if err := swap(dir, c.cfg.Directory, names, names); err != nil {
		return ErrDirectory
	}
	return nil
}

// asideDir is where swap keeps the old files, in the directory it takes the new ones from, until every new one is in place.
const asideDir = "aside"

// swapSteps is the renames that put the files of fresh in from in their places in to, in order: each file of old aside, each new
// one in its place, and last the aside directory renamed, until when a swap that was killed is taken back.
func swapSteps(from, to string, old, fresh []string) [][2]string {
	aside := filepath.Join(from, asideDir)
	var steps [][2]string
	for _, n := range old {
		steps = append(steps, [2]string{filepath.Join(to, n), filepath.Join(aside, n)})
	}
	for _, n := range fresh {
		steps = append(steps, [2]string{filepath.Join(from, n), filepath.Join(to, n)})
	}
	return append(steps, [2]string{aside, filepath.Join(from, "replaced")})
}

// swap puts the files of fresh in from, a directory of to's that sweep takes, in to, in the place of those of old. On a failure
// every step is taken back, and after a kill the next sweep puts the old files back, so that the storage is never part new and
// part old; only a failure of a rename back, in the same directory as the one that worked, leaves it mixed.
func swap(from, to string, old, fresh []string) error {
	if err := os.Mkdir(filepath.Join(from, asideDir), 0o700); err != nil {
		return err
	}
	var made [][2]string
	for _, s := range swapSteps(from, to, old, fresh) {
		err := os.Rename(s[0], s[1])
		switch {
		case err == nil:
			made = append(made, s)
		case errors.Is(err, fs.ErrNotExist) && filepath.Dir(s[0]) == to: // there is no old file
		default:
			for _, m := range slices.Backward(made) {
				err = errors.Join(err, os.Rename(m[1], m[0]))
			}
			return err
		}
	}
	_ = wholefile.SyncDir(to) // the files stand whatever this says
	return nil
}
