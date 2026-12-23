// SPDX-License-Identifier: BSD-3-Clause

package atrest

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"syscall"
)

var (
	// ErrLimit is the refusal of a file, or of what a reader holds, past the bound it was read under.
	ErrLimit = errors.New("a read is past its bound")
	// ErrNotRegular is the refusal of a name that is not a regular file, or in a directory is not the one such file
	// the name leads to.
	ErrNotRegular = errors.New("not a regular file")
)

// OpenRegular opens name under root, for reading or as flag says, with errors that never name the file, refusing
// anything but a regular file with one link that the entry named is: os.Root follows a symlink that stays inside it,
// so the file opened is held to the entry by name, and a hard link would reach a file elsewhere. It never waits on a
// FIFO.
func OpenRegular(root *os.Root, name string, flag int) (*os.File, error) {
	f, err := root.OpenFile(name, flag|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, bare(err)
	}
	opened, err := f.Stat()
	if err == nil {
		var entry os.FileInfo
		if entry, err = root.Lstat(name); err == nil && (!opened.Mode().IsRegular() || !os.SameFile(opened, entry) ||
			Linked(opened)) {
			err = ErrNotRegular
		}
	}
	if err != nil {
		return nil, errors.Join(bare(err), f.Close())
	}
	return f, nil
}

// bare is err without the name of the file it is about, which a directory's own files may take from a hostile
// capture; the cause stays for errors.Is.
func bare(err error) error {
	if pe, ok := errors.AsType[*fs.PathError](err); ok {
		return pe.Err
	}
	return err
}

// Linked says whether the file info describes has another name besides.
func Linked(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return !ok || st.Nlink > 1
}

// ReadRegular reads name under root as OpenRegular opens it, refusing with ErrLimit more than most bytes, and a file
// its size already shows to be longer unread. No error names the file.
func ReadRegular(root *os.Root, name string, most int64) ([]byte, error) {
	f, err := OpenRegular(root, name, os.O_RDONLY)
	if err != nil {
		return nil, err
	}
	return readMost(f, most)
}

// ReadFile reads the file an operator named by path, which may be a symlink to one, refusing a file that is not
// regular, without waiting on a FIFO, and with ErrLimit more than most bytes. No error names the file. It is for a
// path the operator gave, where ReadRegular is for a name in a directory the tool holds.
func ReadFile(path string, most int64) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, bare(err)
	}
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return nil, errors.Join(ErrNotRegular, bare(err), bare(f.Close()))
	}
	return readMost(f, most)
}

// readMost reads f, which it closes, to its end of at most most bytes.
func readMost(f *os.File, most int64) ([]byte, error) {
	info, err := f.Stat()
	if err == nil && info.Size() > most {
		err = ErrLimit
	}
	if err != nil {
		return nil, errors.Join(bare(err), bare(f.Close()))
	}
	data, err := io.ReadAll(io.LimitReader(f, most+1))
	if err = errors.Join(bare(err), bare(f.Close())); err != nil {
		return nil, err
	}
	if int64(len(data)) > most {
		return nil, ErrLimit
	}
	return data, nil
}
