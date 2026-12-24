// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"testing"

	"github.com/sineferro/roost/testing/testkit"
)

const (
	fitAt     = 0x160000  // where the SDK image's kernel FIT starts
	rwfsAt    = 0x2e00000 // where the SDK image's read-write file system starts, which its running firmware writes
	eraseSize = 0x10000   // the size of a block of the SDK image's flash, which is erased whole
	oldModel  = "AST2600 EVB\x00"
	newModel  = "AST2600 NEW\x00"
)

// relabelled is image with the board model of its kernel's device tree changed, and that tree's digest in the FIT with it, so
// that a firmware written from it says so at its boot.
func relabelled(image []byte) ([]byte, error) {
	out := bytes.Clone(image)
	magic := []byte{0xd0, 0x0d, 0xfe, 0xed}
	for at := fitAt + 1; at < len(out); at++ {
		i := bytes.Index(out[at:], magic)
		if i < 0 {
			break
		}
		at += i
		if at+8 > len(out) {
			break
		}
		size := int(binary.BigEndian.Uint32(out[at+4:]))
		if size < 8 || size > len(out)-at || !bytes.Contains(out[at:at+size], []byte(oldModel)) {
			continue
		}
		tree := out[at : at+size]
		old := sha256.Sum256(tree)
		copy(tree, bytes.Replace(tree, []byte(oldModel), []byte(newModel), 1))
		now := sha256.Sum256(tree)
		d := bytes.Index(out, old[:])
		if d < 0 {
			return nil, errors.New("the device tree's digest is not in the image")
		}
		copy(out[d:], now[:])
		return out, nil
	}
	return nil, errors.New("no device tree of the board is in the image")
}

// updateOf is the update file the firmware takes for image.
func updateOf(t *testing.T, image []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, f := range []struct {
		name string
		body []byte
	}{{"MANIFEST", []byte("purpose=xyz.openbmc_project.Software.Version.VersionPurpose.BMC\nversion=relabelled-1\n" +
		"MachineName=ast2600-default\n")}, {"image-bmc", image}} {
		testkit.Must(t, w.WriteHeader(&tar.Header{Name: f.name, Mode: 0o644, Size: int64(len(f.body))}))
		_, err := w.Write(f.body)
		testkit.Must(t, err)
	}
	testkit.Must(t, w.Close())
	return b.Bytes()
}

func TestUpdateFile(t *testing.T) {
	tree := append(binary.BigEndian.AppendUint32([]byte{0xd0, 0x0d, 0xfe, 0xed}, 64), make([]byte, 56)...)
	copy(tree[20:], oldModel)
	image := make([]byte, fitAt+4096)
	copy(image[fitAt:], "\xd0\x0d\xfe\xed") // the FIT itself, which holds the tree and is not to be taken for it
	binary.BigEndian.PutUint32(image[fitAt+4:], 2048)
	copy(image[fitAt+512:], tree)
	sum := sha256.Sum256(tree)
	copy(image[fitAt+1024:], sum[:])

	got, err := relabelled(image)
	testkit.Must(t, err)
	now := sha256.Sum256(got[fitAt+512 : fitAt+512+64])
	if !bytes.Contains(got[fitAt+512:fitAt+576], []byte(newModel)) || !bytes.Equal(got[fitAt+1024:fitAt+1056], now[:]) {
		t.Error("the model and its tree's digest are not both changed")
	}
	if _, err := relabelled(make([]byte, fitAt+64)); err == nil {
		t.Error("an image with no tree of the board was taken")
	}
	r := tar.NewReader(bytes.NewReader(updateOf(t, got)))
	var names []string
	for {
		h, err := r.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		testkit.Must(t, err)
		names = append(names, h.Name)
	}
	if len(names) != 2 || names[0] != "MANIFEST" || names[1] != "image-bmc" {
		t.Errorf("the update file holds %v", names)
	}
}
