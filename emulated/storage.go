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
	"strings"

	"github.com/sineferro/libhootl/files/wholefile"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/emulated/ffs"
	"github.com/sineferro/tyto/emulated/ubootenv"
)

const partSuffix = ".part"

// syncFile is how the bytes of a storage file are put on the disk, which a test may watch: a file that is there is never built
// again, so one that a loss of power emptied after its rename would stay so.
var syncFile = (*os.File).Sync

// blank is the byte a flash reads where nothing was written.
const blank = 0xff

// build makes the storage files that are not there yet, from the image, and none of them half: each is written beside under
// another name, and every one is put in place only once all are written. A file that is there is the controller's own state
// and is never touched. A flash that holds a part's firmware is built to hold version of it, and left out where version is nil.
// A build that would write more than platform.MaxWritten is refused with ErrWriteBound.
func build(dir, image string, r *platform.Recipe, version func(component, firmware string) string) error {
	return buildWithin(dir, image, r, version, platform.MaxWritten)
}

// buildWithin is build, writing at most left: the size of each flash it builds, and each block of an eMMC's pieces that
// is not all zeros, at its length.
func buildWithin(dir, image string, r *platform.Recipe, version func(component, firmware string) string,
	left platform.Size) error {
	img, err := os.Open(image)
	if err != nil {
		return ErrImage
	}
	defer img.Close()
	st, err := img.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return ErrImage
	}
	all := files(r)
	var todo []int
	for i, f := range all {
		if f.Holds != nil && version == nil {
			continue
		}
		if _, err := os.Lstat(filepath.Join(dir, f.name)); errors.Is(err, fs.ErrNotExist) {
			todo = append(todo, i)
		} else if err != nil {
			return ErrDirectory
		}
	}
	for _, i := range todo {
		if !fits(all[i].RecipeStorage, st.Size()) {
			return ErrImageSize
		}
		if h := all[i].Holds; h != nil && !ffs.Holds(version(h.Component, h.Firmware)) {
			return ErrVersion
		}
	}
	// The flashes' sizes are taken off before anything is written; the eMMCs' blocks as they are written.
	for _, i := range todo {
		if s := all[i]; s.As == platform.StorageFlash {
			left -= s.Size
		}
	}
	if left < 0 {
		return ErrWriteBound
	}
	var made []string
	fail := func(err error) error {
		for _, f := range made {
			os.Remove(f)
		}
		return err
	}
	for _, i := range todo {
		part := filepath.Join(dir, all[i].name+partSuffix)
		made = append(made, part)
		held := ""
		if h := all[i].Holds; h != nil {
			if err := forgetKept(filepath.Join(dir, all[i].name)); err != nil {
				return fail(err)
			}
			held = version(h.Component, h.Firmware)
		}
		if err := fill(part, all[i].RecipeStorage, img, st.Size(), held, &left); err != nil {
			return fail(err)
		}
	}
	for n, i := range todo {
		if err := os.Rename(made[n], filepath.Join(dir, all[i].name)); err != nil {
			for _, j := range todo[:n] {
				os.Remove(filepath.Join(dir, all[j].name))
			}
			return fail(ErrDirectory)
		}
	}
	_ = wholefile.SyncDir(dir) // the files stand whatever this says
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
// holds version. What it writes of an eMMC's pieces is taken off left. It fails with ErrImage where the image cannot be
// read, ErrWriteBound, ErrSettings for a part's flash that no image fits, and ErrStorage where the file cannot be written.
func fill(path string, s platform.RecipeStorage, img *os.File, imageSize int64, version string, left *platform.Size) error {
	err := write(path, s, img, imageSize, version, left)
	switch {
	case err == nil, errors.Is(err, ErrImage), errors.Is(err, ErrWriteBound):
		return err
	case errors.Is(err, ffs.ErrSize):
		return ErrSettings
	}
	return ErrStorage
}

func write(path string, s platform.RecipeStorage, img *os.File, imageSize int64, version string,
	left *platform.Size) (err error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	if s.As == platform.StorageEMMC {
		err = f.Truncate(int64(s.Size)) // zeros, and no blocks of their own
	} else {
		chunk := bytes.Repeat([]byte{blank}, 64<<10)
		for rest := int64(s.Size); rest > 0 && err == nil; rest -= int64(len(chunk)) {
			_, err = f.Write(chunk[:min(rest, int64(len(chunk)))])
		}
	}
	buf := make([]byte, len(zeros))
	for _, p := range s.Pieces {
		if err != nil {
			break
		}
		if s.As == platform.StorageEMMC {
			err = copyData(holes{f, left}, img, p, pieceLength(p, imageSize), buf)
			continue
		}
		_, err = io.CopyBuffer(io.NewOffsetWriter(f, int64(p.At)),
			imageReader{io.NewSectionReader(img, int64(p.From), pieceLength(p, imageSize))}, buf)
	}
	if err == nil && s.Holds != nil {
		err = ffs.Write(f, int64(s.Size), version)
	}
	if err == nil {
		err = syncFile(f)
	}
	return err
}

// copyData copies the piece p of img, of length bytes, to its place in to, and passes over the holes of img unread. It cuts
// the piece into the blocks that a copy of the whole would, so that as many are written.
func copyData(to holes, img *os.File, p platform.RecipePiece, length int64, buf []byte) error {
	const block = int64(len(zeros))
	from := int64(p.From)
	for at := int64(0); at < length; {
		start, end := extent(img, from+at, from+length)
		start = (start - from) / block * block
		end = min((end-from+block-1)/block*block, length)
		if _, err := io.CopyBuffer(io.NewOffsetWriter(to, int64(p.At)+start),
			imageReader{io.NewSectionReader(img, from+start, end-start)}, buf); err != nil {
			return err
		}
		at = end
	}
	return nil
}

// imageReader tells the image's own read errors from the storage file's write errors.
type imageReader struct{ r io.Reader }

func (r imageReader) Read(b []byte) (int, error) {
	n, err := r.r.Read(b)
	if err != nil && !errors.Is(err, io.EOF) {
		return n, ErrImage
	}
	return n, err
}

var zeros [64 << 10]byte

// holes writes to a file that reads zeros wherever it was not written, a block of zeros' length at a time, so that a block
// of nothing but zeros is left out and takes no disk. What is written is taken off left, and a write past it is refused.
type holes struct {
	f    *os.File
	left *platform.Size
}

func (h holes) WriteAt(b []byte, at int64) (int, error) {
	done := 0
	for done < len(b) {
		c := b[done:min(len(b), done+len(zeros))]
		if !bytes.Equal(c, zeros[:len(c)]) {
			if platform.Size(len(c)) > *h.left {
				return done, ErrWriteBound
			}
			*h.left -= platform.Size(len(c))
			if n, err := h.f.WriteAt(c, at+int64(done)); err != nil {
				return done + n, err
			}
		}
		done += len(c)
	}
	return done, nil
}

// sweep removes what a run that was killed while it built left, and first puts back the old files of a swap that it was
// killed in the middle of.
func sweep(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), partSuffix) {
			continue
		}
		part := filepath.Join(dir, e.Name())
		if e.IsDir() {
			if err := putBack(filepath.Join(part, asideDir), dir); err != nil {
				return err
			}
		}
		if err := os.RemoveAll(part); err != nil {
			return err
		}
	}
	return nil
}

// putBack moves every file of aside, if it is there, to dir.
func putBack(aside, dir string) error {
	old, err := os.ReadDir(aside)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	for _, f := range old {
		if err == nil {
			err = os.Rename(filepath.Join(aside, f.Name()), filepath.Join(dir, f.Name()))
		}
	}
	return err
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
	if err := syncFile(f); err != nil {
		return ErrDirectory
	}
	return nil
}

// blankRegion says that b is all 0xFF, as a flash that was never written reads, or all 0x00, as one zeroed.
func blankRegion(b []byte) bool {
	return len(bytes.TrimLeft(b, "\xff")) == 0 || len(bytes.TrimLeft(b, "\x00")) == 0
}
