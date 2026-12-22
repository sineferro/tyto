// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"bytes"
	"cmp"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/sineferro/tyto/emulated/ffs"
	"github.com/sineferro/tyto/emulated/ubootenv"
	"github.com/sineferro/tyto/platform"
)

const partSuffix = ".part"

// blank is the byte a flash reads where nothing was written.
const blank = 0xff

// build makes the storage files that are not there yet, from the image, and none of them half: each is written beside under
// another name, and every one is put in place only once all are written. A file that is there is the controller's own state
// and is never touched. A flash that holds a part's firmware is built to hold version of it, and left out where version is nil.
func build(dir, image string, r *platform.Recipe, version func(component, firmware string) string) error {
	img, err := os.Open(image)
	if err != nil {
		return ErrImage
	}
	defer img.Close()
	st, err := img.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return ErrImage
	}
	names := storageNames(r)
	var todo []int
	for i, n := range names {
		if r.Storage[i].Holds != nil && version == nil {
			continue
		}
		if _, err := os.Lstat(filepath.Join(dir, n)); errors.Is(err, fs.ErrNotExist) {
			todo = append(todo, i)
		} else if err != nil {
			return ErrDirectory
		}
	}
	for _, i := range todo {
		if !fits(r.Storage[i], st.Size()) {
			return ErrImageSize
		}
		if h := r.Storage[i].Holds; h != nil && !ffs.Holds(version(h.Component, h.Firmware)) {
			return ErrVersion
		}
	}
	var made []string
	fail := func(err error) error {
		for _, f := range made {
			os.Remove(f)
		}
		return err
	}
	for _, i := range todo {
		part := filepath.Join(dir, names[i]+partSuffix)
		made = append(made, part)
		held := ""
		if h := r.Storage[i].Holds; h != nil {
			if err := forgetKept(filepath.Join(dir, names[i])); err != nil {
				return fail(err)
			}
			held = version(h.Component, h.Firmware)
		}
		if err := fill(part, r.Storage[i], img, st.Size(), held); err != nil {
			return fail(ErrDirectory)
		}
	}
	for n, i := range todo {
		if err := os.Rename(made[n], filepath.Join(dir, names[i])); err != nil {
			for _, j := range todo[:n] {
				os.Remove(filepath.Join(dir, names[j]))
			}
			return fail(ErrDirectory)
		}
	}
	return nil
}

// fits says that the pieces of s, of an image of the size given, lie within it, each within the image and none over another:
// a piece of the whole image is only known by its length here.
func fits(s platform.RecipeStorage, image int64) bool {
	type span struct{ from, to int64 }
	var spans []span
	for _, p := range s.Pieces {
		n := pieceLength(p, image)
		if int64(p.At)+n > int64(s.Size) || n <= 0 || int64(p.From)+n > image {
			return false
		}
		spans = append(spans, span{int64(p.At), int64(p.At) + n})
	}
	slices.SortFunc(spans, func(a, b span) int { return cmp.Compare(a.from, b.from) })
	for i := 1; i < len(spans); i++ {
		if spans[i].from < spans[i-1].to {
			return false
		}
	}
	return true
}

func pieceLength(p platform.RecipePiece, image int64) int64 {
	if p.Length > 0 {
		return int64(p.Length)
	}
	return image - int64(p.From)
}

// fill writes one storage file: blank, then each piece of the image at its place, or for a part's flash an image that
// holds version.
func fill(path string, s platform.RecipeStorage, img *os.File, imageSize int64, version string) (err error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	if s.As == platform.StorageEMMC {
		err = f.Truncate(int64(s.Size)) // zeros, and no blocks of their own
	} else {
		chunk := bytes.Repeat([]byte{blank}, 64<<10)
		for left := int64(s.Size); left > 0 && err == nil; left -= int64(len(chunk)) {
			_, err = f.Write(chunk[:min(left, int64(len(chunk)))])
		}
	}
	for _, p := range s.Pieces {
		if err != nil {
			break
		}
		_, err = io.Copy(io.NewOffsetWriter(f, int64(p.At)), io.NewSectionReader(img, int64(p.From), pieceLength(p, imageSize)))
	}
	if err == nil && s.Holds != nil {
		err = ffs.Write(f, int64(s.Size), version)
	}
	return err
}

// sweep removes what a run that was killed while it built left.
func sweep(dir string) error {
	parts, err := filepath.Glob(filepath.Join(dir, "*"+partSuffix))
	if err != nil {
		return err
	}
	for _, p := range parts {
		if err := os.RemoveAll(p); err != nil {
			return err
		}
	}
	return nil
}

// environment is the variables the recipe sets, MACs rendered from macs.
func environment(r *platform.Recipe, macs map[string][6]byte) ([]ubootenv.Var, error) {
	var out []ubootenv.Var
	if r.Environment == nil {
		return nil, nil
	}
	for _, v := range r.Environment.Set {
		value := v.Value.Text
		if v.Value.MAC != "" {
			mac, ok := macs[v.Value.MAC]
			if !ok {
				return nil, ErrSettings
			}
			value = macString(mac)
		}
		out = append(out, ubootenv.Var{Name: v.Name, Value: value})
	}
	return out, nil
}

// errUnreadable is a boot environment's region that is neither blank nor an environment that can be read: one torn, or of a
// layout this does not read, which is the firmware's own and is left as it is.
var errUnreadable = errors.New("emulated: the boot environment is unreadable")

// readDefaults is the image's built-in variables where r names them, none where it does not, and where the boot flash holds
// them through its pieces.
func readDefaults(image string, r *platform.Recipe) (ubootenv.Vars, int64, error) {
	if r.Environment == nil || r.Environment.Defaults == nil {
		return nil, 0, nil
	}
	d := r.Environment.Defaults
	f, err := os.Open(image)
	if err != nil {
		return nil, 0, ErrImage
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return nil, 0, ErrImage
	}
	if int64(d.At)+int64(d.Size) > st.Size() {
		return nil, 0, ErrImageSize
	}
	b := make([]byte, int(d.Size))
	if _, err := f.ReadAt(b, int64(d.At)); err != nil {
		return nil, 0, ErrImage
	}
	vars, ok := ubootenv.List(b)
	if !ok {
		return nil, 0, ErrDefaults
	}
	for _, p := range r.Storage[0].Pieces {
		if d.At >= p.From && int64(d.At)+int64(d.Size) <= int64(p.From)+pieceLength(p, st.Size()) {
			return vars, int64(p.At) + int64(d.At-p.From), nil
		}
	}
	return nil, 0, ErrDefaults
}

// flashDefaults is the built-in variables of the boot loader that the flash holds now, which an update may have replaced:
// at, where the image's lay. A list that cannot be read there is a boot loader this does not know, and its region is left.
func flashDefaults(flash *os.File, r *platform.Recipe, at int64) (ubootenv.Vars, error) {
	d := r.Environment.Defaults
	if d == nil {
		return nil, nil
	}
	b := make([]byte, int(d.Size))
	if _, err := flash.ReadAt(b, at); err != nil {
		return nil, ErrDirectory
	}
	vars, ok := ubootenv.List(b)
	if !ok {
		return nil, errUnreadable
	}
	return vars, nil
}

// pending is what the boot environment's region of flash is to be written with, nil where it is as it should be. The
// recipe's variables are put over the flash's defaults, which lie at defaultsAt, where the region is blank, or unreadable and
// to be replaced, and back among the firmware's own where it holds an environment. A region that holds anything else is
// left: errUnreadable.
func pending(flash *os.File, r *platform.Recipe, macs map[string][6]byte, defaultsAt int64) ([]byte, error) {
	want, err := environment(r, macs)
	if err != nil {
		return nil, err
	}
	region := make([]byte, int(r.Environment.Size))
	if _, err := flash.ReadAt(region, int64(r.Environment.At)); err != nil {
		return nil, ErrDirectory
	}
	var out ubootenv.Vars
	switch have, ok := ubootenv.Read(region); {
	case ok:
		if out = ubootenv.Merge(have, want); slices.Equal(out, have) {
			return nil, nil
		}
	case !blankRegion(region) && !r.Environment.Replace:
		return nil, errUnreadable
	default:
		defaults, err := flashDefaults(flash, r, defaultsAt)
		if err != nil {
			return nil, err
		}
		out = ubootenv.Merge(defaults, want)
	}
	b, err := ubootenv.Write(out, len(region))
	if err != nil {
		return nil, ErrSettings
	}
	return b, nil
}

// reconcile writes what is pending of the boot environment of the boot flash.
func reconcile(dir string, r *platform.Recipe, macs map[string][6]byte, defaultsAt int64) error {
	if r.Environment == nil {
		return nil
	}
	f, err := os.OpenFile(filepath.Join(dir, storageNames(r)[0]), os.O_RDWR, 0)
	if err != nil {
		return ErrDirectory
	}
	defer f.Close()
	b, err := pending(f, r, macs, defaultsAt)
	if err != nil || b == nil {
		return err
	}
	if _, err := f.WriteAt(b, int64(r.Environment.At)); err != nil {
		return ErrDirectory
	}
	return nil
}

// blankRegion says that b is all 0xFF, as a flash that was never written reads, or all 0x00, as one zeroed.
func blankRegion(b []byte) bool {
	return len(bytes.TrimLeft(b, "\xff")) == 0 || len(bytes.TrimLeft(b, "\x00")) == 0
}
