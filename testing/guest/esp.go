// SPDX-License-Identifier: BSD-3-Clause

package guest

import (
	"encoding/binary"
	"errors"
)

// A firmware boots a disk that holds a FAT volume without a partition table, which is what writeESP makes: one file,
// EFI/BOOT/BOOTX64.EFI, in a FAT16 volume, written whole and in order so that its chain is a run of clusters. Written
// here since the tools that do it are a package of their own, and the layout takes less than they cost to install.
const (
	sector      = 512
	rootEntries = 512
	minClusters = 4085  // fewer is FAT12 to every reader
	maxClusters = 65524 // more is FAT32
	// The date of every entry: 2000-01-01, so that the same file gives the same volume.
	fatDate = 20<<9 | 1<<5 | 1
)

// errTooBig is a file that FAT16 cannot hold.
var errTooBig = errors.New("guest: boot file too large for the volume")

// clusterSectors is the smallest cluster, in sectors, that holds a file of n bytes and the two directories in no
// more clusters than FAT16 counts.
func clusterSectors(n int) (int, bool) {
	for spc := 1; spc <= 64; spc *= 2 {
		if (n+spc*sector-1)/(spc*sector)+2 <= maxClusters {
			return spc, true
		}
	}
	return 0, false
}

// writeESP returns the volume.
func writeESP(efi []byte) ([]byte, error) {
	spc, ok := clusterSectors(len(efi))
	if !ok {
		return nil, errTooBig
	}
	csize := spc * sector
	fileClusters := (len(efi) + csize - 1) / csize
	clusters := max(fileClusters+2, minClusters)
	fatSectors := ((clusters+2)*2 + sector - 1) / sector
	rootSectors := rootEntries * 32 / sector
	data := 1 + 2*fatSectors + rootSectors // first sector of cluster 2
	total := data + clusters*spc
	img := make([]byte, total*sector)

	le := binary.LittleEndian
	bs := img[:sector]
	copy(bs, []byte{0xEB, 0x3C, 0x90})
	copy(bs[3:], "TYTO    ")
	le.PutUint16(bs[11:], sector)
	bs[13] = byte(spc)
	le.PutUint16(bs[14:], 1) // reserved sectors
	bs[16] = 2               // FATs
	le.PutUint16(bs[17:], rootEntries)
	bs[21] = 0xF8
	le.PutUint16(bs[22:], uint16(fatSectors))
	le.PutUint16(bs[24:], 32) // geometry, unused
	le.PutUint16(bs[26:], 64)
	le.PutUint32(bs[32:], uint32(total))
	bs[36] = 0x80
	bs[38] = 0x29
	le.PutUint32(bs[39:], 0x5459544f) // volume id
	copy(bs[43:], "NO NAME    ")
	copy(bs[54:], "FAT16   ")
	bs[510], bs[511] = 0x55, 0xAA

	fat := img[sector : sector+fatSectors*sector]
	set := func(c, v int) { le.PutUint16(fat[2*c:], uint16(v)) }
	set(0, 0xFFF8)
	set(1, 0xFFFF)
	set(2, 0xFFFF) // EFI
	set(3, 0xFFFF) // BOOT
	for c := 4; c < 4+fileClusters; c++ {
		if c == 3+fileClusters {
			set(c, 0xFFFF)
		} else {
			set(c, c+1)
		}
	}
	copy(img[sector+fatSectors*sector:], fat)

	dirent := func(at []byte, name string, attr byte, cluster, size int) {
		copy(at, name)
		at[11] = attr
		le.PutUint16(at[16:], fatDate)
		le.PutUint16(at[18:], fatDate)
		le.PutUint16(at[24:], fatDate)
		le.PutUint16(at[26:], uint16(cluster))
		le.PutUint32(at[28:], uint32(size))
	}
	const dir = 0x10
	cluster := func(c int) []byte { return img[(data+(c-2)*spc)*sector:][:csize] }
	root := img[(1+2*fatSectors)*sector:]
	dirent(root, "EFI        ", dir, 2, 0)
	dirent(cluster(2), ".          ", dir, 2, 0)
	dirent(cluster(2)[32:], "..         ", dir, 0, 0)
	dirent(cluster(2)[64:], "BOOT       ", dir, 3, 0)
	dirent(cluster(3), ".          ", dir, 3, 0)
	dirent(cluster(3)[32:], "..         ", dir, 2, 0)
	first := 4
	if len(efi) == 0 {
		first = 0 // an empty file has no chain
	}
	dirent(cluster(3)[64:], "BOOTX64 EFI", 0x20, first, len(efi))
	copy(img[(data+2*spc)*sector:], efi)
	return img, nil
}
