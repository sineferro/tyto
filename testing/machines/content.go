// SPDX-License-Identifier: BSD-3-Clause

package machines

import (
	"crypto/sha256"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"

	"github.com/sineferro/tyto/internal/clone"
)

// byContent holds what one reading gave of each roost read so far, by the content of its files: a reading depends on
// that alone, and the cases copy tyto's own roost many times over, mostly with the same few changes. Each caller gets a
// copy of its own. A reading that fails is not kept.
type byContent[T any] struct {
	read func(dir string) (T, error)
	m    sync.Map // content -> *readOnce[T]
}

type readOnce[T any] struct {
	once sync.Once
	v    T
	err  error
}

// of is the reading of the roost at dir, kept by the content of its directory sub, or of the whole roost where sub is
// empty. Tyto's own test roost is read-only, so it is kept by its name.
func (c *byContent[T]) of(dir, sub string) (T, error) {
	key, err := "own", error(nil)
	if own, ownErr := OwnDir(); ownErr != nil || filepath.Clean(dir) != own {
		key, err = contentOf(filepath.Join(dir, sub))
	}
	if err != nil {
		return c.read(dir)
	}
	v, _ := c.m.LoadOrStore(key, &readOnce[T]{})
	e := v.(*readOnce[T])
	e.once.Do(func() { e.v, e.err = c.read(dir) })
	if e.err != nil {
		c.m.CompareAndDelete(key, e)
		return c.read(dir)
	}
	return clone.Of(e.v), nil
}

// contentOf is a digest of every name, kind, permission and content under dir, in lexical order.
func contentOf(dir string) (string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	h := sha256.New()
	err = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		h.Write([]byte(p + "\x00" + info.Mode().String() + "\x00"))
		switch {
		case info.Mode().IsRegular():
			data, err := root.ReadFile(p)
			if err != nil {
				return err
			}
			h.Write([]byte(strconv.Itoa(len(data)) + "\x00"))
			h.Write(data)
		case info.Mode()&fs.ModeSymlink != 0:
			to, err := root.Readlink(p)
			if err != nil {
				return err
			}
			h.Write([]byte(to + "\x00"))
		}
		return nil
	})
	return string(h.Sum(nil)), err
}

// builds holds the files of each directory built so far, by what it was built of.
var builds sync.Map // key -> *built

type built struct {
	once  sync.Once
	files map[string]file // by path under the directory, the directory itself as "."
	err   error
}

type file struct {
	mode fs.FileMode
	data []byte
}

// builtOnce writes to out, which must not exist yet, what build writes there: built once for each key, which names
// everything the build is made of, and copied after.
func builtOnce(key, out string, build func(out string) error) error {
	for {
		v, _ := builds.LoadOrStore(key, &built{})
		b := v.(*built)
		first := false
		b.once.Do(func() {
			first = true
			// A build that never returns, as one whose test fails it does, leaves this: it is dropped, not kept done.
			b.err = errUnfinished
			err := build(out)
			if err == nil {
				b.files, err = filesUnder(out)
			}
			b.err = err
		})
		if b.err != nil {
			builds.CompareAndDelete(key, b)
		}
		if b.err == errUnfinished {
			continue
		}
		if first || b.err != nil {
			return b.err
		}
		return writeFiles(out, b.files)
	}
}

var errUnfinished = errors.New("machines: a build never finished")

func filesUnder(dir string) (map[string]file, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	out := map[string]file{}
	err = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		f := file{mode: info.Mode()}
		switch {
		case info.Mode().IsRegular():
			if f.data, err = root.ReadFile(p); err != nil {
				return err
			}
		case !info.IsDir():
			return fs.ErrInvalid
		}
		out[p] = f
		return nil
	})
	return out, err
}

// writeFiles writes files under dir, each directory before what it holds and given its mode once it is full.
func writeFiles(dir string, files map[string]file) error {
	names := slices.Sorted(maps.Keys(files))
	for _, rel := range names {
		p, f := filepath.Join(dir, rel), files[rel]
		var err error
		if f.mode.IsDir() {
			err = os.MkdirAll(p, 0o700)
		} else {
			err = os.WriteFile(p, f.data, f.mode.Perm())
		}
		if err != nil {
			return err
		}
	}
	slices.Reverse(names)
	for _, rel := range names {
		if f := files[rel]; f.mode.IsDir() {
			if err := os.Chmod(filepath.Join(dir, rel), f.mode.Perm()); err != nil {
				return err
			}
		}
	}
	return nil
}
