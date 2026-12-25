// SPDX-License-Identifier: BSD-3-Clause

package update

import (
	"bytes"
	"crypto/sha256"
	"slices"
	"testing"
)

// of says whether d is the digest of image read for sizes: of the whole, and of its first bytes at each size it reaches.
func (d Digest) of(image []byte, sizes []int64) bool {
	want := Digest{Whole: sha256.Sum256(image)}
	for _, s := range sizes {
		if s <= int64(len(image)) {
			want.firsts = append(want.firsts, first{s, sha256.Sum256(image[:s])})
		}
	}
	return d.Whole == want.Whole && slices.Equal(d.firsts, want.firsts)
}

// An image is read in pieces, and a size may fall anywhere in one.
func TestDigestAtSizes(t *testing.T) {
	const piece = 32 << 10
	image := bytes.Repeat([]byte("firmware"), 3*piece/8)
	for name, sizes := range map[string][]int64{
		"none":                               nil,
		"the first byte":                     {1},
		"the end of a piece":                 {piece},
		"on both sides of the end of one":    {piece - 1, piece + 1},
		"several in one piece":               {piece + 1, piece + 2, piece + 100},
		"past a whole piece":                 {2*piece + 7},
		"the whole image":                    {3 * piece},
		"one that it reaches and one beyond": {7, 3*piece + 1},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := Pushed(bytes.NewReader(image), 1<<20, sizes)
			if err != nil || !got.of(image, sizes) {
				t.Errorf("read for %d = %x, %v", sizes, got, err)
			}
		})
	}
}

// Each size is watched once, however many entries state it, and in the order that an image reaches them.
func TestConfigSizes(t *testing.T) {
	c := Config{Catalogue: map[[32]byte]Image{}}
	for i, size := range []int64{0, 900, 30, 5, 900, 4 << 30, 6, 0, 30} {
		c.Catalogue[[32]byte{byte(i)}] = Image{Size: size}
	}
	if got, want := c.Sizes(), []int64{5, 6, 30, 900, 4 << 30}; !slices.Equal(got, want) {
		t.Errorf("the sizes watched are %d, want %d", got, want)
	}
}
