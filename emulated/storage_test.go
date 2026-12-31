// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package emulated

import (
	"bytes"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/emulated/emutest"
)

func TestStorage(t *testing.T) {
	t.Run("T-EMUC-004", func(t *testing.T) {
		img := emutest.Image()
		t.Run("the pieces lie at their offsets and the rest is blank", func(t *testing.T) {
			r := newRig(t)
			r.svc.status.Store(503)
			c := r.open(recipe(time.Minute))
			r.start(c)
			want := bytes.Repeat([]byte{0xff}, 32*kib)
			copy(want[4*kib:], img)
			copy(want, img[:kib])
			copy(want[16*kib:], rawEnv(4*kib, "bootcmd=run x", "ethaddr="+macText))
			if got := readFile(t, filepath.Join(r.dir, "flash0.img")); !bytes.Equal(got, want) {
				t.Errorf("the boot flash differs from the pieces, the blank and the environment, at %d", firstDiff(got, want))
			}
			if got := readFile(t, filepath.Join(r.dir, "flash1.img")); !bytes.Equal(got, bytes.Repeat([]byte{0xff}, 8*kib)) {
				t.Errorf("the second flash is not blank 0xFF")
			}
			emmc := make([]byte, 1<<20)
			copy(emmc[512:], img[:kib])
			if got := readFile(t, filepath.Join(r.dir, "emmc0.img")); !bytes.Equal(got, emmc) {
				t.Errorf("the eMMC differs from its piece on blank 0x00, at %d", firstDiff(got, emmc))
			}
		})
		t.Run("the eMMC file is sparse", func(t *testing.T) {
			r := newRig(t)
			r.open(recipe(time.Minute))
			holesHere(t, r.dir)
			var st syscall.Stat_t
			if err := syscall.Stat(filepath.Join(r.dir, "emmc0.img"), &st); err != nil {
				t.Fatal(err)
			}
			if st.Blocks*512 >= st.Size/2 {
				t.Errorf("%d bytes of a file of %d are allocated", st.Blocks*512, st.Size)
			}
		})
		t.Run("an eMMC holds its piece byte for byte, its zeros as holes, and a flash its zeros as written", func(t *testing.T) {
			const block = 64 * kib
			// zeros but for the last byte of a block, a run after blocks of nothing, and the last byte of a short end
			large := make([]byte, 256*block+100)
			large[3*block-1] = 1
			copy(large[40*block+5:], "after a hole")
			large[len(large)-1] = 2
			dir := t.TempDir()
			image := filepath.Join(dir, "image")
			if err := os.WriteFile(image, large, 0o600); err != nil {
				t.Fatal(err)
			}
			rec := &platform.Recipe{Storage: []platform.RecipeStorage{
				{As: platform.StorageFlash, Size: platform.Size(len(large) + block), Pieces: []platform.RecipePiece{{At: 0}}},
				{As: platform.StorageEMMC, Size: 32 << 20, Pieces: []platform.RecipePiece{{At: 512}}},
			}}
			if err := build(dir, image, rec, nil); err != nil {
				t.Fatalf("build: %v", err)
			}
			flash := append(slices.Clone(large), bytes.Repeat([]byte{0xff}, block)...)
			if got := readFile(t, filepath.Join(dir, "flash0.img")); !bytes.Equal(got, flash) {
				t.Errorf("the flash differs from the image and the blank after it, at %d", firstDiff(got, flash))
			}
			emmc := make([]byte, 32<<20)
			copy(emmc[512:], large)
			if got := readFile(t, filepath.Join(dir, "emmc0.img")); !bytes.Equal(got, emmc) {
				t.Errorf("the eMMC differs from its piece on blank 0x00, at %d", firstDiff(got, emmc))
			}
			holesHere(t, dir)
			var st syscall.Stat_t
			if err := syscall.Stat(filepath.Join(dir, "emmc0.img"), &st); err != nil {
				t.Fatal(err)
			}
			// half, which a file system that allocates in units of 2 MiB keeps within, and a piece written in full does not
			if st.Blocks*512 > int64(len(large))/2 {
				t.Errorf("%d bytes are allocated for a piece of %d that is nearly all zeros", st.Blocks*512, len(large))
			}
		})
		t.Run("a piece from the middle of an image with holes is whole, whatever block its data lies in", func(t *testing.T) {
			const block, from, size = 64 * kib, 100, 40 * 64 * kib
			at := map[int64]string{10: "before", 5*block - 3: "across a block", 20 * block: "at a block", size - 2: "zz"}
			dir := t.TempDir()
			image := sparse(t, size, at)
			rec := &platform.Recipe{Storage: []platform.RecipeStorage{
				{As: platform.StorageFlash, Size: kib},
				{As: platform.StorageEMMC, Size: 2 * size, Pieces: []platform.RecipePiece{{At: 512, From: from}}},
			}}
			if err := build(dir, image, rec, nil); err != nil {
				t.Fatalf("build: %v", err)
			}
			want := make([]byte, 2*size)
			copy(want[512:], readFile(t, image)[from:])
			if got := readFile(t, filepath.Join(dir, "emmc0.img")); !bytes.Equal(got, want) {
				t.Errorf("the drive differs from the piece, at %d", firstDiff(got, want))
			}
		})
		t.Run("data off the grid of blocks counts by the blocks that it lies in", func(t *testing.T) {
			const block = 64 * kib
			image := sparse(t, 4*block, map[int64]string{60 * kib: strings.Repeat("d", block)}) // it lies in two
			rec := &platform.Recipe{Storage: []platform.RecipeStorage{
				{As: platform.StorageFlash, Size: kib},
				{As: platform.StorageEMMC, Size: 8 * block, Pieces: []platform.RecipePiece{{}}},
			}}
			if err := buildWithin(t.TempDir(), image, rec, nil, kib+2*block-1); !errors.Is(err, ErrWriteBound) {
				t.Errorf("a byte under two blocks: %v, want %v", err, ErrWriteBound)
			}
			if err := buildWithin(t.TempDir(), image, rec, nil, kib+2*block); err != nil {
				t.Errorf("two blocks: %v", err)
			}
		})
		t.Run("a whole image of 16 GiB, nearly all zeros, is built on an eMMC beside the boot flash", func(t *testing.T) {
			const size = 16 << 30
			dir := t.TempDir()
			image := sparse(t, size, map[int64]string{0: "first", size - 4: "last"})
			holesHere(t, image)
			rec := &platform.Recipe{Storage: []platform.RecipeStorage{
				{As: platform.StorageFlash, Size: kib},
				{As: platform.StorageEMMC, Size: size, Pieces: []platform.RecipePiece{{At: 0}}},
			}}
			if err := build(dir, image, rec, nil); err != nil {
				t.Fatalf("build: %v", err)
			}
			f, err := os.Open(filepath.Join(dir, "emmc0.img"))
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			for at, want := range map[int64]string{0: "first", size - 4: "last"} {
				got := make([]byte, len(want))
				if _, err := f.ReadAt(got, at); err != nil || string(got) != want {
					t.Errorf("at %d the drive holds %q, %v", at, got, err)
				}
			}
			var st syscall.Stat_t
			if err := syscall.Stat(f.Name(), &st); err != nil || st.Size != size || st.Blocks*512 > size/1024 {
				t.Errorf("a drive of %d bytes with %d allocated, %v", st.Size, st.Blocks*512, err)
			}
		})
		t.Run("flashes past the bound on what is written are refused before a drive is touched", func(t *testing.T) {
			dir := t.TempDir()
			// were the bound passed over, the build would stop here and not write the flash out
			if err := os.MkdirAll(filepath.Join(dir, "flash0.img.part", "x"), 0o700); err != nil {
				t.Fatal(err)
			}
			rec := &platform.Recipe{Storage: []platform.RecipeStorage{{As: platform.StorageFlash, Size: platform.MaxWritten + 1}}}
			if err := build(dir, sparse(t, kib, nil), rec, nil); !errors.Is(err, ErrWriteBound) {
				t.Errorf("build: %v", err)
			}
		})
		t.Run("what is written is each flash's size and each eMMC block that is not zero", func(t *testing.T) {
			const block = 64 * kib
			// the short block at the end is counted at its length
			image := sparse(t, 8*block+100, map[int64]string{0: "a", 5 * block: "b", 8*block + 50: "c"})
			// the flash comes last: its size is counted before any eMMC block is written
			rec := &platform.Recipe{Storage: []platform.RecipeStorage{
				{As: platform.StorageEMMC, Size: 1 << 20, Pieces: []platform.RecipePiece{{At: 0}}},
				{As: platform.StorageEMMC, Size: 1 << 20, Pieces: []platform.RecipePiece{{At: 512, Length: block}}},
				{As: platform.StorageFlash, Size: kib},
			}}
			const written = 3*block + 100 + kib
			const under = written - 1
			dir := t.TempDir()
			if err := buildWithin(dir, image, rec, nil, written); err != nil {
				t.Errorf("at the bound: %v", err)
			}
			dir = t.TempDir()
			if err := buildWithin(dir, image, rec, nil, under); !errors.Is(err, ErrWriteBound) {
				t.Errorf("a byte past the bound: %v", err)
			}
			noStorage(t, dir)
		})
		t.Run("a write longer than a block is taken a block at a time", func(t *testing.T) {
			const block = len(zeros)
			b := make([]byte, 2*block+100)
			b[block+7] = 1
			b[len(b)-1] = 2
			f, err := os.Create(filepath.Join(t.TempDir(), "drive"))
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			left := platform.Size(block + 100)
			if n, err := (holes{f, &left}).WriteAt(b, 0); n != len(b) || err != nil || left != 0 {
				t.Fatalf("wrote %d, %v, left %d", n, err, left)
			}
			if got := readFile(t, f.Name()); !bytes.Equal(got, b) {
				t.Errorf("the drive differs from what was written, at %d", firstDiff(got, b))
			}
		})
		t.Run("drives that are there are not held to the bound on what is written", func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "flash0.img"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			rec := &platform.Recipe{Storage: []platform.RecipeStorage{
				{As: platform.StorageFlash, Size: 8 * kib},
				{As: platform.StorageFlash, Size: kib},
			}}
			if err := buildWithin(dir, sparse(t, kib, nil), rec, nil, kib); err != nil {
				t.Errorf("build: %v", err)
			}
		})
		t.Run("the image file is left as it was", func(t *testing.T) {
			r := newRig(t)
			before, err := os.Stat(r.image)
			if err != nil {
				t.Fatal(err)
			}
			c := r.open(recipe(time.Minute))
			r.start(c)
			c.Close()
			after, err := os.Stat(r.image)
			if err != nil {
				t.Fatal(err)
			}
			unchanged := after.Mode() == before.Mode() && after.ModTime().Equal(before.ModTime())
			if !bytes.Equal(readFile(t, r.image), img) || !unchanged {
				t.Errorf("the image changed: mode %v to %v", before.Mode(), after.Mode())
			}
		})
		for _, c := range []struct {
			name  string
			shape func(*platform.Recipe)
		}{
			{"a piece that ends past its storage", func(r *platform.Recipe) { r.Storage[0].Pieces[0].At = 31 * kib }},
			{"a piece of a length past the image", func(r *platform.Recipe) { r.Storage[0].Pieces[0].Length = 4 * kib }},
			{"a piece of the whole image over another", func(r *platform.Recipe) {
				r.Storage[0].Pieces = append(r.Storage[0].Pieces, platform.RecipePiece{At: 6 * kib, Length: kib})
			}},
		} {
			t.Run(c.name+" is refused, and leaves no storage", func(t *testing.T) {
				r := newRig(t)
				rec := recipe(time.Minute)
				rec.Storage[0].Pieces = rec.Storage[0].Pieces[:1] // the image is three KiB
				c.shape(rec)
				if _, err := Open(r.config(rec)); !errors.Is(err, ErrImageSize) {
					t.Fatalf("Open: %v", err)
				}
				noStorage(t, r.dir)
			})
		}
		t.Run("pieces that abut are built", func(t *testing.T) {
			r := newRig(t)
			rec := recipe(time.Minute)
			rec.Storage[1].Pieces = []platform.RecipePiece{{At: 0}, {At: 3 * kib, Length: kib}}
			r.open(rec)
			want := slices.Concat(img, img[:kib], bytes.Repeat([]byte{0xff}, 4*kib))
			if got := readFile(t, filepath.Join(r.dir, "flash1.img")); !bytes.Equal(got, want) {
				t.Errorf("the second flash differs from the pieces side by side, at %d", firstDiff(got, want))
			}
		})
		t.Run("a piece that fills its storage exactly is built", func(t *testing.T) {
			r := newRig(t)
			rec := recipe(time.Minute)
			rec.Storage[1].Pieces = []platform.RecipePiece{{At: 5 * kib}} // 8 KiB, the image is three
			r.open(rec)
			want := append(bytes.Repeat([]byte{0xff}, 5*kib), img...)
			if got := readFile(t, filepath.Join(r.dir, "flash1.img")); !bytes.Equal(got, want) {
				t.Errorf("the second flash differs from the blank and the image at its end, at %d", firstDiff(got, want))
			}
		})
		t.Run("a storage file is the controller's alone", func(t *testing.T) {
			r := newRig(t)
			r.open(recipe(time.Minute))
			for _, name := range []string{"flash0.img", "flash1.img", "emmc0.img"} {
				if st, err := os.Stat(filepath.Join(r.dir, name)); err != nil || st.Mode() != 0o600 {
					t.Errorf("%s is %v, %v", name, st, err)
				}
			}
		})
		t.Run("a directory is no image", func(t *testing.T) {
			r := newRig(t)
			cfg := r.config(recipe(time.Minute))
			cfg.Image = t.TempDir()
			if _, err := Open(cfg); !errors.Is(err, ErrImage) {
				t.Errorf("Open: %v", err)
			}
			noStorage(t, r.dir)
		})
		t.Run("a build that fails at its second file leaves neither a part nor a file", func(t *testing.T) {
			r := newRig(t)
			planted := filepath.Join(r.dir, "flash1.img.part")
			if err := os.MkdirAll(filepath.Join(planted, "x"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := build(r.dir, r.image, recipe(time.Minute), nil); !errors.Is(err, ErrStorage) {
				t.Fatalf("build: %v", err)
			}
			left, _ := filepath.Glob(filepath.Join(r.dir, "*"))
			if !slices.Equal(left, []string{planted}) {
				t.Errorf("the directory holds %q after a failed build", left)
			}
		})
		t.Run("a file is on the disk whole before it is in its place, and one that cannot be put there is not built",
			func(t *testing.T) {
				was := syncFile
				t.Cleanup(func() { syncFile = was })
				var synced []string
				var failed error
				sizes := map[string]int64{"flash0.img.part": 32 * kib, "flash1.img.part": 8 * kib, "emmc0.img.part": 1 << 20}
				syncFile = func(f *os.File) error {
					name := filepath.Base(f.Name())
					if st, err := f.Stat(); err != nil || st.Size() != sizes[name] {
						t.Errorf("%s is synced as %v, %v, not whole", name, st, err)
					}
					if in, _ := filepath.Glob(filepath.Join(filepath.Dir(f.Name()), "*.img")); len(in) != 0 {
						t.Errorf("%s is synced once %q are in place", name, in)
					}
					synced = append(synced, name)
					return failed
				}
				r := newRig(t)
				testkit.Must(t, os.MkdirAll(r.dir, 0o700))
				failed = errors.New("no disk")
				if err := build(r.dir, r.image, recipe(time.Minute), nil); !errors.Is(err, ErrStorage) {
					t.Errorf("build with a file that cannot be synced: %v", err)
				}
				noStorage(t, r.dir)
				synced, failed = nil, nil
				testkit.Must(t, build(r.dir, r.image, recipe(time.Minute), nil))
				if want := slices.Sorted(maps.Keys(sizes)); !slices.Equal(slices.Sorted(slices.Values(synced)), want) {
					t.Errorf("the build synced %q, want %q", synced, want)
				}
			})
		t.Run("a part that an earlier build left is written over whole", func(t *testing.T) {
			r := newRig(t)
			if err := os.MkdirAll(r.dir, 0o700); err != nil {
				t.Fatal(err)
			}
			stale := bytes.Repeat([]byte{0x42}, 64*kib)
			if err := os.WriteFile(filepath.Join(r.dir, "flash0.img.part"), stale, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := build(r.dir, r.image, recipe(time.Minute), nil); err != nil {
				t.Fatal(err)
			}
			if st, err := os.Stat(filepath.Join(r.dir, "flash0.img")); err != nil || st.Size() != 32*kib {
				t.Errorf("the boot flash is %v, %v, not 32 KiB", st, err)
			}
		})
		t.Run("what a killed build or reset to factory left is swept at Open, and nothing else", func(t *testing.T) {
			// A directory's name is never read as a pattern: one that would be a pattern, or a malformed one, is swept too.
			for _, base := range []string{"bmc", "run[1]", "run[1"} {
				r := newRig(t)
				r.dir = filepath.Join(filepath.Dir(r.dir), base)
				if err := os.MkdirAll(filepath.Join(r.dir, "factory1.part"), 0o700); err != nil {
					t.Fatal(err)
				}
				for _, name := range []string{"stale.part", "keep.img", "factory1.part/flash0.img"} {
					if err := os.WriteFile(filepath.Join(r.dir, name), []byte("x"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				r.open(recipe(time.Minute))
				for _, name := range []string{"stale.part", "factory1.part"} {
					if _, err := os.Stat(filepath.Join(r.dir, name)); err == nil {
						t.Errorf("%s: %s is still there", base, name)
					}
				}
				if _, err := os.Stat(filepath.Join(r.dir, "keep.img")); err != nil {
					t.Errorf("%s: a file that is no part was removed: %v", base, err)
				}
			}
		})
		t.Run("a recipe with no environment starts and leaves the flash as built", func(t *testing.T) {
			r := newRig(t)
			rec := recipe(time.Minute)
			rec.Environment = nil
			c := r.open(rec)
			r.start(c)
			got := readFile(t, filepath.Join(r.dir, "flash0.img"))[16*kib : 20*kib]
			if !bytes.Equal(got, bytes.Repeat([]byte{0xff}, 4*kib)) {
				t.Error("the flash holds something where the environment would be")
			}
		})
		t.Run("an address of a port that has none is ErrSettings, and leaves no storage", func(t *testing.T) {
			r := newRig(t)
			rec := recipe(time.Minute)
			rec.Environment.Set[1].Value.MAC = "eth9" // the board's cards all have theirs
			if _, err := Open(r.config(rec)); !errors.Is(err, ErrSettings) {
				t.Errorf("Open: %v", err)
			}
			if _, err := os.Stat(r.dir); err == nil {
				noStorage(t, r.dir)
			}
		})
		t.Run("an image that cannot be read is ErrImage", func(t *testing.T) {
			r := newRig(t)
			cfg := r.config(recipe(time.Minute))
			cfg.Image = filepath.Join(filepath.Dir(r.image), "nothing")
			if _, err := Open(cfg); !errors.Is(err, ErrImage) {
				t.Errorf("Open: %v", err)
			}
		})
	})
}

// noStorage requires that dir holds no storage file and no part of one.
// sparse makes an image of size bytes, zeros but for the text at each place.
func sparse(t *testing.T, size int64, at map[int64]string) string {
	t.Helper()
	f, err := os.Create(filepath.Join(t.TempDir(), "image"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	for off, text := range at {
		if _, err := f.WriteAt([]byte(text), off); err != nil {
			t.Fatal(err)
		}
	}
	return f.Name()
}

// holesHere skips the test where the file at path is not sparse, or for a directory, a file the test makes so: there nothing
// tells a hole from a written zero, and a large drive would take its whole size of disk.
func holesHere(t *testing.T, path string) {
	t.Helper()
	if st, err := os.Stat(path); err == nil && st.IsDir() {
		path = sparse(t, 64<<20, map[int64]string{32 << 20: "x"})
	}
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil {
		t.Fatal(err)
	}
	if st.Blocks*512 > st.Size/8 {
		t.Skipf("the temporary directory keeps no holes: %d bytes of %d allocated", st.Blocks*512, st.Size)
	}
}

func noStorage(t *testing.T, dir string) {
	t.Helper()
	if left, _ := filepath.Glob(filepath.Join(dir, "*")); len(left) != 0 {
		t.Errorf("the directory holds %q", left)
	}
}

func firstDiff(a, b []byte) int {
	for i := range min(len(a), len(b)) {
		if a[i] != b[i] {
			return i
		}
	}
	return min(len(a), len(b))
}

// envRun opens a controller whose boot flash holds pre in the environment's place (as built where it is nil), starts it,
// and returns what the region holds then, the flash file's modification time before and after, and the log.
func envRun(t *testing.T, pre []byte) (got []byte, before, after time.Time, log string) {
	t.Helper()
	r := newRig(t)
	r.svc.status.Store(503)
	c := r.open(recipe(time.Minute))
	path := filepath.Join(r.dir, "flash0.img")
	if pre != nil {
		f, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.WriteAt(pre, 16*kib)
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
	}
	old := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	r.start(c)
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return readFile(t, path)[16*kib : 20*kib], old, st.ModTime(), r.log.String()
}

const unreadableLine = "the boot environment of the boot flash holds something unreadable, which was left as it was\n"

func TestEnvironmentAtStart(t *testing.T) {
	t.Run("T-EMUC-005", func(t *testing.T) {
		own := rawEnv(4*kib, "bootcmd=run x", "ethaddr="+macText)
		sentinel := bytes.Clone(own)
		sentinel[4*kib-1] = 0x5a // the padding, which a rewrite would clear
		reCRC(sentinel)
		cases := []struct {
			name string
			pre  []byte
			want []byte
		}{
			{"the flash holds none: the file's variables are written", nil, own},
			{"the firmware's own is left as it is, byte for byte", sentinel, sentinel},
			{"one the firmware wrote anew has the file's variables put back and keeps its others",
				rawEnv(4*kib, "fwvar=keep", "bootcmd=changed", "ethaddr="+macText),
				rawEnv(4*kib, "fwvar=keep", "bootcmd=run x", "ethaddr="+macText)},
			{"one with variables added has them put back and keeps the added",
				rawEnv(4*kib, "fwvar=keep", "bootcmd=run x"),
				rawEnv(4*kib, "fwvar=keep", "bootcmd=run x", "ethaddr="+macText)},
			{"a zeroed region holds none: the file's variables are written", make([]byte, 4*kib), own},
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				got, _, _, log := envRun(t, c.pre)
				if !bytes.Equal(got, c.want) {
					t.Errorf("the region differs from what it should hold, at %d", firstDiff(got, c.want))
				}
				if contains(log, unreadableLine) {
					t.Errorf("the log %q says the region is unreadable", log)
				}
			})
		}
		torn := bytes.Clone(own)
		torn[100] ^= 0x01 // a CRC that no longer holds
		for name, pre := range map[string][]byte{"a torn one": torn, "one of another layout": bytes.Repeat([]byte{0x41}, 4*kib)} {
			t.Run(name+" is left as it is, and the log says so", func(t *testing.T) {
				got, _, _, log := envRun(t, pre)
				if !bytes.Equal(got, pre) {
					t.Errorf("the region was written, at %d", firstDiff(got, pre))
				}
				if !contains(log, unreadableLine) {
					t.Errorf("the log %q does not say the region is unreadable", log)
				}
			})
		}
		t.Run("the file's own is not written at all", func(t *testing.T) {
			_, before, after, _ := envRun(t, sentinel)
			if !after.Equal(before) {
				t.Errorf("the flash file was modified: %v", after)
			}
		})
	})
}

func TestDirectory(t *testing.T) {
	t.Run("a directory keeps its flash for the next start", func(t *testing.T) {
		t.Run("two controllers on two directories have each their own storage", func(t *testing.T) {
			a, b := newRig(t), newRig(t)
			ca, cb := a.open(recipe(time.Minute)), b.open(recipe(time.Minute))
			if a.dir == b.dir {
				t.Fatal("the rigs share a directory")
			}
			f, err := os.OpenFile(filepath.Join(a.dir, "flash1.img"), os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			_, err = f.WriteAt([]byte{0x42}, 7)
			f.Close()
			if err != nil {
				t.Fatal(err)
			}
			if readFile(t, filepath.Join(b.dir, "flash1.img"))[7] != 0xff {
				t.Error("a write to one controller's flash is in the other's")
			}
			fa, fb := a.start(ca), b.start(cb)
			if !hasArg(fa.Args, "file="+filepath.Join(a.dir, "flash0.img")+",if=mtd,format=raw,index=0") ||
				!hasArg(fb.Args, "file="+filepath.Join(b.dir, "flash0.img")+",if=mtd,format=raw,index=0") {
				t.Error("a process was not given its own controller's flash")
			}
		})
		t.Run("a second open of a directory in use is ErrInUse", func(t *testing.T) {
			r := newRig(t)
			r.open(recipe(time.Minute))
			if _, err := Open(r.config(recipe(time.Minute))); !errors.Is(err, ErrInUse) {
				t.Errorf("Open: %v", err)
			}
		})
		t.Run("a second open after Close finds its own flash and does not rebuild it", func(t *testing.T) {
			r := newRig(t)
			c := r.open(recipe(time.Minute))
			path := filepath.Join(r.dir, "flash0.img")
			f, err := os.OpenFile(path, os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			_, err = f.WriteAt([]byte{0x42}, 100*1) // the firmware wrote a byte of the flash
			f.Close()
			if err != nil {
				t.Fatal(err)
			}
			c.Close()
			r.openWith(r.config(recipe(time.Minute)))
			if got := readFile(t, path); got[100] != 0x42 {
				t.Errorf("the flash was rebuilt: byte 100 is %#x", got[100])
			}
		})
	})
}

func hasArg(args []string, want string) bool {
	for _, a := range args {
		if a == want {
			return true
		}
	}
	return false
}

func TestUnlisted(t *testing.T) {
	for _, c := range []struct {
		name   string
		images []string
		want   bool
	}{
		{"the image is listed", []string{sum(emutest.Image())}, false},
		{"another is", []string{sum([]byte("other"))}, true},
		{"none is listed", nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			rec := recipe(time.Minute)
			for _, s := range c.images {
				rec.Images = append(rec.Images, platformImage(s))
			}
			if got := r.open(rec).Unlisted(); got != c.want {
				t.Errorf("Unlisted = %v", got)
			}
		})
	}
}

func TestFill(t *testing.T) {
	flash := platform.RecipeStorage{As: platform.StorageFlash, Size: 16 * kib, Pieces: []platform.RecipePiece{{At: 0}}}
	open := func(t *testing.T, flag int) *os.File {
		t.Helper()
		f, err := os.OpenFile(sparse(t, kib, nil), flag, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		return f
	}
	t.Run("an image that cannot be read is ErrImage", func(t *testing.T) {
		left := platform.MaxWritten
		err := fill(filepath.Join(t.TempDir(), "flash0.img"), flash, open(t, os.O_WRONLY), kib, "", &left)
		if !errors.Is(err, ErrImage) {
			t.Errorf("fill: %v", err)
		}
	})
	t.Run("a file that cannot be made is ErrStorage, and no directory's error", func(t *testing.T) {
		left := platform.MaxWritten
		err := fill(filepath.Join(t.TempDir(), "none", "flash0.img"), flash, open(t, os.O_RDONLY), kib, "", &left)
		if !errors.Is(err, ErrStorage) || errors.Is(err, ErrDirectory) {
			t.Errorf("fill: %v", err)
		}
	})
	t.Run("a part's flash of a size no image fits is ErrSettings", func(t *testing.T) {
		left := platform.MaxWritten
		held := platform.RecipeStorage{As: platform.StorageFlash, Size: 16*kib + 1, Holds: &platform.RecipeHolds{}}
		err := fill(filepath.Join(t.TempDir(), "flash0.img"), held, open(t, os.O_RDONLY), kib, "1.0", &left)
		if !errors.Is(err, ErrSettings) {
			t.Errorf("fill: %v", err)
		}
	})
}
