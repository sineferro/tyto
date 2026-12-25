// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/sineferro/tyto/machine/backend"
)

func TestDiskSerials(t *testing.T) {
	t.Run("serials are made fit for a drive", func(t *testing.T) {
		long := "ABCDEFGHIJ0123456789klmnopqrst"
		for _, c := range []struct {
			name string
			in   []string
			want []string
		}{
			{"a serial that fits is the disk's", []string{"S-1", "S-2"}, []string{"S-1", "S-2"}},
			{"one of the most the controller holds is kept", []string{"01234567890123456789"}, []string{"01234567890123456789"}},
			{"a longer one is cut to its last characters, which tell drives apart", []string{long}, []string{long[10:]}},
			{"a missing one is the disk's place", []string{"S-1", "", ""}, []string{"S-1", "disk1", "disk2"}},
			{"a repeat is the disk's place, the first keeping its own", []string{"S-1", "S-1", "S-1"},
				[]string{"S-1", "disk1", "disk2"}},
			{"two longer ones that end alike are two disks", []string{"A" + long, "B" + long}, []string{long[10:], "disk1"}},
			{"a place that another disk has taken is not taken twice", []string{"disk1", "", "x"},
				[]string{"disk1", "disk1x", "x"}},
			{"a serial that is not printable ASCII is missing", []string{"caf\u00e9", "ta\tb"}, []string{"disk0", "disk1"}},
			{"the spaces around one are not part of it", []string{" S-1 "}, []string{"S-1"}},
		} {
			t.Run(c.name, func(t *testing.T) {
				if got := diskSerials(c.in); !slices.Equal(got, c.want) {
					t.Errorf("got %q, want %q", got, c.want)
				}
			})
		}
	})
}

// disked is the rig's config with disks of these serials.
func (r *rig) disked(serials ...string) Config {
	c := r.config()
	c.Disks = serials
	return c
}

func (r *rig) diskPath(i int) string { return filepath.Join(r.dir, "disk"+string(rune('0'+i))+".raw") }

func TestDisks(t *testing.T) {
	t.Run("a disk is made for each serial", func(t *testing.T) {
		t.Run("a disk is made for each serial when the VM opens, sparse and of the size the settings give", func(t *testing.T) {
			r := newRig(t)
			s := r.settings()
			s.Disk = 8
			v, err := Open(s, r.disked("S-1", "S-2"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(v.Close)
			for i := range 2 {
				fi, err := os.Stat(r.diskPath(i))
				if err != nil || fi.Size() != 8<<20 || fi.Mode().Perm() != 0o600 {
					t.Fatalf("disk %d: %v, %v", i, fi, err)
				}
				if st := fi.Sys().(*syscall.Stat_t); st.Blocks*512 > fi.Size()/2 {
					t.Errorf("disk %d holds %d bytes of its %d", i, st.Blocks*512, fi.Size())
				}
			}
			if ents, _ := os.ReadDir(r.dir); len(ents) != 3 {
				t.Errorf("the directory holds %v", ents)
			}
		})
		t.Run("the size is 1 GiB where the settings give none", func(t *testing.T) {
			r := newRig(t)
			r.openWith(r.disked("S-1"))
			if fi, err := os.Stat(r.diskPath(0)); err != nil || fi.Size() != 1<<30 {
				t.Errorf("%v, %v", fi, err)
			}
		})
		t.Run("each is attached as a drive of the controller, in order, with its serial", func(t *testing.T) {
			r := newRig(t)
			f := r.start(r.openWith(r.disked("S-1", "")), 1)
			for i, want := range []string{"nvme,drive=disk0,serial=S-1,addr=0x11.0,multifunction=on",
				"nvme,drive=disk1,serial=disk1,addr=0x11.1,multifunction=on"} {
				if !slices.Contains(f.Args, want) {
					t.Errorf("disk %d: no %q in %q", i, want, f.Args)
				}
			}
			if !slices.Contains(f.Args, "if=none,id=disk1,format=raw,discard=unmap,detect-zeroes=unmap,file="+r.diskPath(1)) {
				t.Errorf("args %q", f.Args)
			}
		})
		t.Run("none given is none attached and none made, and a disk.raw of an earlier run is left alone", func(t *testing.T) {
			r := newRig(t)
			os.MkdirAll(r.dir, 0o700)
			old := filepath.Join(r.dir, "disk.raw")
			os.WriteFile(old, []byte("somebody's"), 0o600)
			f := r.start(r.open(), 1)
			if slices.ContainsFunc(f.Args, func(a string) bool { return strings.HasPrefix(a, "nvme") }) {
				t.Errorf("args %q", f.Args)
			}
			if b, err := os.ReadFile(old); err != nil || string(b) != "somebody's" {
				t.Errorf("disk.raw is %q, %v", b, err)
			}
			if ents, _ := os.ReadDir(r.dir); len(ents) != 2 {
				t.Errorf("the directory holds %v", ents)
			}
		})
		t.Run("more than the bus holds is refused, with nothing made", func(t *testing.T) {
			r := newRig(t)
			if _, err := Open(r.settings(), r.disked(make([]string, MaxDisks+1)...)); !errors.Is(err, ErrDisks) {
				t.Fatalf("Open: %v", err)
			}
			if _, err := os.Stat(r.dir); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the directory: %v", err)
			}
			r.openWith(r.disked(make([]string, MaxDisks)...))
		})
		t.Run("a size that is negative or beyond the most is refused", func(t *testing.T) {
			r := newRig(t)
			for _, mib := range []int{-1, maxDiskMiB + 1} {
				s := r.settings()
				s.Disk = mib
				if _, err := Open(s, r.disked("S-1")); !errors.Is(err, ErrSettings) {
					t.Errorf("%d MiB: %v", mib, err)
				}
			}
			s := r.settings()
			s.Disk = maxDiskMiB
			v, err := Open(s, r.disked("S-1"))
			if err != nil {
				t.Fatal(err)
			}
			v.Close()
		})
	})
	t.Run("T-HOST-062", func(t *testing.T) {
		t.Run("a file that is there is the disk as it is, and a new tyto finds it again", func(t *testing.T) {
			r := newRig(t)
			os.MkdirAll(r.dir, 0o700)
			os.WriteFile(r.diskPath(0), []byte("an image of ours"), 0o600)
			s := r.settings()
			s.Disk = 1
			v, err := Open(s, r.disked("S-1", "S-2"))
			if err != nil {
				t.Fatal(err)
			}
			os.WriteFile(r.diskPath(1), []byte("written by a guest"), 0o600)
			v.Close()
			for range 2 {
				v, err := Open(s, r.disked("S-1", "S-2"))
				if err != nil {
					t.Fatal(err)
				}
				v.Close()
			}
			for i, want := range []string{"an image of ours", "written by a guest"} {
				if b, err := os.ReadFile(r.diskPath(i)); err != nil || string(b) != want {
					t.Errorf("disk %d holds %q, %v", i, b, err)
				}
			}
		})
		t.Run("what a guest wrote to a disk is there for the next start after a kill, in the same file", func(t *testing.T) {
			r := newRig(t)
			v := r.openWith(r.disked("S-1"))
			f := r.start(v, 1)
			was, err := os.Stat(r.diskPath(0))
			must(t, err)
			disk, err := os.OpenFile(r.diskPath(0), os.O_WRONLY, 0)
			must(t, err)
			_, err = disk.WriteAt([]byte("written by a guest"), 4096)
			must(t, errors.Join(err, disk.Close()))
			v.Do(order(backend.Kill, 1))
			<-f.Gone
			g := r.start(v, 2)
			if !slices.Contains(g.Args, "if=none,id=disk0,format=raw,discard=unmap,detect-zeroes=unmap,file="+r.diskPath(0)) {
				t.Errorf("the next start was given %q", g.Args)
			}
			is, err := os.Stat(r.diskPath(0))
			must(t, err)
			got := make([]byte, len("written by a guest"))
			disk, err = os.Open(r.diskPath(0))
			must(t, err)
			_, err = disk.ReadAt(got, 4096)
			must(t, errors.Join(err, disk.Close()))
			if !os.SameFile(was, is) || is.Size() != was.Size() || string(got) != "written by a guest" {
				t.Errorf("the disk is the same file %v, of %d bytes and was %d, and holds %q", os.SameFile(was, is), is.Size(),
					was.Size(), got)
			}
		})
		t.Run("a disk the settings now make larger is not grown, nor one made smaller shrunk", func(t *testing.T) {
			r := newRig(t)
			s := r.settings()
			s.Disk = 4
			v, err := Open(s, r.disked("S-1"))
			if err != nil {
				t.Fatal(err)
			}
			v.Close()
			for _, mib := range []int{2, 16} {
				s.Disk = mib
				v, err := Open(s, r.disked("S-1"))
				if err != nil {
					t.Fatal(err)
				}
				v.Close()
				if fi, err := os.Stat(r.diskPath(0)); err != nil || fi.Size() != 4<<20 {
					t.Errorf("with %d MiB: %v, %v", mib, fi, err)
				}
			}
		})
		t.Run("one that is no file is refused, naming the directory", func(t *testing.T) {
			r := newRig(t)
			os.MkdirAll(r.diskPath(0), 0o700)
			if _, err := Open(r.settings(), r.disked("S-1")); !errors.Is(err, ErrDirectory) {
				t.Errorf("a directory in its place: %v", err)
			}
		})
	})
}
