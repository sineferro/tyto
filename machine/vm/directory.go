// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"syscall"

	"github.com/sineferro/tyto/internal/dirlock"
	"github.com/sineferro/tyto/internal/dirsync"
	"github.com/sineferro/tyto/machine/vm/efivars"
)

// The files of a VM's directory.
const (
	varsFile = "vars.fd"
	diskFmt  = "disk%d.raw"
)

// partInfix marks a file that replace or makeSparse writes before it takes the place of another. A user may keep their own
// copies in the directory, so the mark is one no person would pick.
const partInfix = ".tyto-part-"

// prepare makes the directory if it is not there, locks it, and sees that what the VM needs of it is there and can be read
// and written: the variables, copied from the template the first time, and each disk, made the first time.
func (v *VM) prepare() error {
	dir := v.cfg.Directory
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return ErrDirectory
	}
	lock, err := dirlock.Lock(v.cfg.Clock, dir, true)
	switch {
	case errors.Is(err, syscall.EWOULDBLOCK):
		return ErrInUse
	case err != nil:
		return ErrDirectory
	}
	if err := v.fill(dir); err != nil {
		lock.Close()
		if errors.Is(err, ErrVariables) {
			return ErrVariables
		}
		return ErrDirectory
	}
	v.lock = lock
	return nil
}

// halfWritten is the name of a file that replace or makeSparse writes before it takes the place of another.
var halfWritten = regexp.MustCompile(`^(` + regexp.QuoteMeta(varsFile) + `|` + regexp.QuoteMeta(noneFile) +
	`|disk[0-9]+\.raw)` + regexp.QuoteMeta(partInfix) + `[0-9]+$`)

// sweep removes the files of dir that a VM which was killed left behind, by the form of their names.
func sweep(dir string, names *regexp.Regexp) error {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range ents {
		if e.Type().IsRegular() && names.MatchString(e.Name()) {
			if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

func (v *VM) fill(dir string) error {
	if err := sweep(dir, halfWritten); err != nil {
		return err
	}
	if err := sweep(dir, leftover); err != nil {
		return err
	}
	v.vars = filepath.Join(dir, varsFile)
	if _, err := os.Lstat(v.vars); errors.Is(err, fs.ErrNotExist) {
		if err := usable(v.set.Vars); err != nil {
			return err
		}
		if err := copyNew(v.set.Vars, v.vars); err != nil {
			return err
		}
	}
	if !opens(v.vars, os.O_RDWR) {
		return fs.ErrPermission
	}
	if err := usable(v.vars); err != nil {
		return err
	}
	serials := diskSerials(v.cfg.Disks)
	for i, serial := range serials {
		disk := filepath.Join(dir, fmt.Sprintf(diskFmt, i))
		switch _, err := os.Lstat(disk); {
		case errors.Is(err, fs.ErrNotExist):
			if err := makeSparse(disk, int64(v.set.Disk)<<20); err != nil {
				return err
			}
		case err != nil:
			return err
		}
		if !opens(disk, os.O_RDWR) {
			return fs.ErrPermission
		}
		v.disks = append(v.disks, drive{disk, serial})
	}
	return nil
}

// usable says whether a file holds a variable store, with or without a write of the firmware's pending.
func usable(path string) error {
	if _, err := load(path); err != nil && !errors.Is(err, efivars.ErrPending) {
		return ErrVariables
	}
	return nil
}

// drive is a disk of the guest: its file and the serial of its controller.
type drive struct{ path, serial string }

// makeSparse makes the file at path of size bytes of holes, which appears whole or not at all.
func makeSparse(path string, size int64) error {
	return replace(path, func(f *os.File) error { return f.Truncate(size) })
}

// copyNew writes a copy of from to the path to, which appears whole or not at all.
func copyNew(from, to string) error {
	src, err := os.Open(from)
	if err != nil {
		return err
	}
	defer src.Close()
	return replace(to, func(f *os.File) error { return copySparse(f, src) })
}

// copySparse writes what src has to the empty file f, with holes for its zeros: a flash of 64 MiB may hold a store of one.
func copySparse(f *os.File, src io.Reader) error {
	b := make([]byte, 64<<10)
	for at := int64(0); ; {
		n, err := io.ReadFull(src, b)
		if slices.ContainsFunc(b[:n], func(c byte) bool { return c != 0 }) {
			if _, err := f.WriteAt(b[:n], at); err != nil {
				return err
			}
		}
		at += int64(n)
		switch {
		case err == io.EOF || errors.Is(err, io.ErrUnexpectedEOF):
			return f.Truncate(at)
		case err != nil:
			return err
		}
	}
}

// replace has the file at path hold what fill writes to it, whole or not at all: it is written beside and renamed over.
func replace(path string, fill func(*os.File) error) error {
	dst, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+partInfix+"*")
	if err != nil {
		return err
	}
	defer os.Remove(dst.Name())
	err = fill(dst)
	if err == nil {
		err = dst.Sync()
	}
	if cerr := dst.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(dst.Name(), path); err != nil {
		return err
	}
	_ = dirsync.Sync(filepath.Dir(path)) // the new file stands whatever this says
	return nil
}
