// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"crypto/sha256"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/sineferro/tyto/emulated/ffs"
	"github.com/sineferro/tyto/platform"
)

// HeldImage is what one flash that holds a part's firmware was read to hold.
type HeldImage struct {
	Component, Firmware string
	Version             string // of the image there, where it is valid
	Valid               bool
	Rewritten           bool  // the flash holds other bytes than when it was last read, or was first made
	Err                 error // set where the flash could not be read, which says nothing of its image
}

// ReadHeld reads the flashes that hold the firmware of the parts whose component of accepts, as each part would take its
// image from them now, leaving out one that holds what DiscardHeld found there. It reads a bounded part of each, and
// nothing guards it against the firmware writing: a flash written in part is what the part would read.
func (c *Controller) ReadHeld(of func(component string) bool) []HeldImage {
	var out []HeldImage
	names := storageNames(c.cfg.Recipe)
	for i, s := range c.cfg.Recipe.Storage {
		if h := s.Holds; h != nil && of(h.Component) {
			got := HeldImage{Component: h.Component, Firmware: h.Firmware}
			path := filepath.Join(c.cfg.Directory, names[i])
			sum, sumErr := digest(path, int64(s.Size)) // before the read, so that a write during it is seen the next time
			if was, ok := c.discarded[i]; ok && sumErr == nil {
				if was == sum {
					continue
				}
				delete(c.discarded, i)
			}
			version, err := readHeld(path, s)
			switch {
			case sumErr != nil:
				got.Err = sumErr
			case err == nil:
				got.Version, got.Valid = version, true
			case errors.Is(err, ErrDirectory), errors.Is(err, ffs.ErrRead):
				got.Err = err
			}
			if got.Err == nil {
				was, known := c.read[i]
				got.Rewritten = known && was != sum
				c.keepRead(i, path, sum)
			}
			out = append(out, got)
		}
	}
	return out
}

// DiscardHeld takes what each held flash holds now as read, and as no image for a part to take: a flash written before
// then does not take force, until it is written again. It must not run beside ReadHeld.
func (c *Controller) DiscardHeld() {
	c.discarded = map[int][sha256.Size]byte{}
	for i, n := range storageNames(c.cfg.Recipe) {
		s := c.cfg.Recipe.Storage[i]
		if s.Holds == nil {
			continue
		}
		path := filepath.Join(c.cfg.Directory, n)
		if sum, err := digest(path, int64(s.Size)); err == nil {
			c.keepRead(i, path, sum)
			c.discarded[i] = sum
		}
	}
}

// sumSuffix names the file beside a held flash that keeps the digest of the flash as it was last read, so that a write
// made while the controller was closed is told at the next read.
const sumSuffix = ".sum"

// noteHeld takes the kept digest of each held flash, or where there is none the flash as it is.
func (c *Controller) noteHeld() {
	c.read = map[int][sha256.Size]byte{}
	for i, n := range storageNames(c.cfg.Recipe) {
		s := c.cfg.Recipe.Storage[i]
		if s.Holds == nil {
			continue
		}
		path := filepath.Join(c.cfg.Directory, n)
		if sum, ok := kept(path + sumSuffix); ok {
			c.read[i] = sum
		} else if sum, err := digest(path, int64(s.Size)); err == nil {
			c.keepRead(i, path, sum)
		}
	}
}

// keepRead remembers sum as the flash at path was last read. A file that cannot be written is left: the next opening then
// compares with an older reading, which at worst tells a write twice.
func (c *Controller) keepRead(i int, path string, sum [sha256.Size]byte) {
	if was, ok := c.read[i]; ok && was == sum {
		return
	}
	c.read[i] = sum
	part := path + sumSuffix + partSuffix
	if os.WriteFile(part, sum[:], 0o600) == nil {
		_ = os.Rename(part, path+sumSuffix)
	}
}

func kept(path string) (sum [sha256.Size]byte, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return sum, false
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, sha256.Size+1))
	if err != nil || len(b) != sha256.Size {
		return sum, false
	}
	return [sha256.Size]byte(b), true
}

// forgetKept drops the digest kept of the flash at path, which is being made anew.
func forgetKept(path string) error {
	if err := os.Remove(path + sumSuffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return ErrDirectory
	}
	return nil
}

// digest is the SHA-256 of the first size bytes of the flash at path, streamed.
func digest(path string, size int64) (sum [sha256.Size]byte, err error) {
	f, _, err := openHeld(path)
	if err != nil {
		return sum, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, io.LimitReader(f, size)); err != nil {
		return sum, ErrDirectory
	}
	h.Sum(sum[:0])
	return sum, nil
}

func openHeld(path string) (*os.File, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, ErrDirectory
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		f.Close()
		return nil, 0, ErrDirectory
	}
	return f, st.Size(), nil
}

func readHeld(path string, s platform.RecipeStorage) (string, error) {
	f, size, err := openHeld(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	return ffs.Read(f, min(size, int64(s.Size)))
}
