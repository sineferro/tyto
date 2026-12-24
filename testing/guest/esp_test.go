// SPDX-License-Identifier: BSD-3-Clause

package guest

import (
	"bytes"
	"encoding/binary"
	"testing"
)

// volume reads back what writeESP wrote, by the rules of a FAT16 reader that knows nothing of the writer.
type volume struct {
	t    *testing.T
	img  []byte
	spc  int
	fat  []byte
	root []byte
	data []byte
	n    int // clusters
}

func openVolume(t *testing.T, img []byte) *volume {
	t.Helper()
	le := binary.LittleEndian
	if img[510] != 0x55 || img[511] != 0xAA || string(img[54:62]) != "FAT16   " {
		t.Fatal("not a FAT16 boot sector")
	}
	if le.Uint16(img[11:]) != 512 || img[16] != 2 || le.Uint16(img[14:]) != 1 || le.Uint16(img[17:]) != 512 {
		t.Fatal("unexpected geometry")
	}
	v := &volume{t: t, img: img, spc: int(img[13])}
	fatSectors := int(le.Uint16(img[22:]))
	total := int(le.Uint32(img[32:]))
	if total*512 != len(img) || le.Uint16(img[19:]) != 0 {
		t.Fatalf("total %d sectors does not match %d bytes", total, len(img))
	}
	v.fat = img[512 : 512+fatSectors*512]
	if !bytes.Equal(v.fat, img[512+fatSectors*512:][:len(v.fat)]) {
		t.Fatal("the two FATs differ")
	}
	v.root = img[(1+2*fatSectors)*512:][:512*32]
	v.data = img[(1+2*fatSectors+32)*512:]
	v.n = len(v.data) / (v.spc * 512)
	if v.n < 4085 || v.n > 65524 {
		t.Fatalf("%d clusters is not FAT16", v.n)
	}
	if fatSectors*256 < v.n+2 {
		t.Fatal("FAT too short for its clusters")
	}
	return v
}

func (v *volume) chain(first int) []byte {
	var out []byte
	for c := first; ; {
		out = append(out, v.data[(c-2)*v.spc*512:][:v.spc*512]...)
		next := int(binary.LittleEndian.Uint16(v.fat[2*c:]))
		if next >= 0xFFF8 {
			return out
		}
		if next < 2 || next > v.n+1 || len(out) > len(v.data) {
			v.t.Fatalf("bad chain at %d", c)
		}
		c = next
	}
}

// find looks a short name up in a directory's bytes.
func (v *volume) find(dir []byte, name string) (cluster, size int) {
	for i := 0; i+32 <= len(dir) && dir[i] != 0; i += 32 {
		if string(dir[i:i+11]) == name {
			return int(binary.LittleEndian.Uint16(dir[i+26:])), int(binary.LittleEndian.Uint32(dir[i+28:]))
		}
	}
	v.t.Fatalf("no %q", name)
	return 0, 0
}

func TestESP(t *testing.T) {
	for _, c := range []struct {
		name string
		size int
	}{
		{"a small file leaves the volume at FAT16's floor", 1000},
		{"a file of several clusters", 300 << 10},
		{"a file that forces larger clusters", 40 << 20},
	} {
		t.Run(c.name, func(t *testing.T) {
			efi := bytes.Repeat([]byte("0123456789abcdef"), c.size/16+1)[:c.size]
			img, err := writeESP(efi)
			if err != nil {
				t.Fatal(err)
			}
			v := openVolume(t, img)
			efiDir, _ := v.find(v.root, "EFI        ")
			bootDir, _ := v.find(v.chain(efiDir), "BOOT       ")
			file, size := v.find(v.chain(bootDir), "BOOTX64 EFI")
			if size != len(efi) || !bytes.Equal(v.chain(file)[:size], efi) {
				t.Fatalf("file of %d bytes did not read back (size %d)", len(efi), size)
			}
			// the dot entries point where a checker follows them; the root is cluster 0
			if d, _ := v.find(v.chain(bootDir), "..         "); d != efiDir {
				t.Fatalf("BOOT's parent is %d, want %d", d, efiDir)
			}
			if d, _ := v.find(v.chain(efiDir), "..         "); d != 0 {
				t.Fatalf("EFI's parent is %d, want the root, 0", d)
			}
			again, _ := writeESP(efi)
			if !bytes.Equal(img, again) {
				t.Fatal("the same file gave another volume")
			}
		})
	}
}

// A file with no cluster has an entry that names none, and no chain: a checker takes any other for one of the wrong size.
func TestESPOfNoFile(t *testing.T) {
	img, err := writeESP(nil)
	if err != nil {
		t.Fatal(err)
	}
	v := openVolume(t, img)
	efiDir, _ := v.find(v.root, "EFI        ")
	bootDir, _ := v.find(v.chain(efiDir), "BOOT       ")
	if first, size := v.find(v.chain(bootDir), "BOOTX64 EFI"); first != 0 || size != 0 {
		t.Errorf("the entry of an empty file names cluster %d and %d bytes, want neither", first, size)
	}
	if used := v.fat[2*4:]; !bytes.Equal(used, make([]byte, len(used))) {
		t.Error("a cluster past the directories is in use")
	}
}

func TestClusterSectors(t *testing.T) {
	const max64 = 65522 * 64 * 512
	for _, c := range []struct {
		n   int
		spc int
		ok  bool
	}{
		{0, 1, true},
		{65522 * 512, 1, true},
		{65522*512 + 1, 2, true},
		{max64, 64, true},
		{max64 + 1, 0, false},
	} {
		if spc, ok := clusterSectors(c.n); spc != c.spc || ok != c.ok {
			t.Errorf("clusterSectors(%d) = %d %v, want %d %v", c.n, spc, ok, c.spc, c.ok)
		}
	}
}
