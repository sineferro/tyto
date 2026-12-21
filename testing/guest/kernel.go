// SPDX-License-Identifier: BSD-3-Clause

package guest

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

var errNotKernel = errors.New("guest: not an x86 kernel image")

// kernelVersion reads the release a kernel image names of itself, from the setup header of an x86 boot image: the
// word "HdrS" at 0x202, and at 0x20e the offset, from 0x200, of a string that begins with the release. The version
// to ask modprobe for is thereby the kernel's own, never the running one's.
func kernelVersion(img []byte) (string, error) {
	if len(img) < 0x210 || string(img[0x202:0x206]) != "HdrS" {
		return "", errNotKernel
	}
	at := 0x200 + int(binary.LittleEndian.Uint16(img[0x20e:]))
	if at >= len(img) {
		return "", errNotKernel
	}
	s := img[at:min(at+256, len(img))]
	if i := bytes.IndexByte(s, 0); i >= 0 {
		s = s[:i]
	}
	if f := strings.Fields(string(s)); len(f) > 0 {
		return f[0], nil
	}
	return "", errNotKernel
}

// kernel is an image and the release it names.
type kernel struct {
	path, version string
	image         []byte
}

// readKernel loads the image at path.
func readKernel(path string) (*kernel, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrMissing, path)
	}
	v, err := kernelVersion(b)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", err, path)
	}
	return &kernel{path, v, b}, nil
}

// newestKernel is the readable image of the highest release that the system's packages leave in the places they
// use, or the first one that cannot be read.
func newestKernel() (*kernel, error) {
	var found []string
	for _, pat := range []string{"/usr/lib/modules/*/vmlinuz", "/boot/vmlinuz-*"} {
		m, _ := filepath.Glob(pat)
		found = append(found, m...)
	}
	var best *kernel
	var first error
	for _, p := range found {
		k, err := readKernel(p)
		if err != nil {
			first = cmpOr(first, err)
			continue
		}
		if best == nil || versionLess(best.version, k.version) {
			best = k
		}
	}
	switch {
	case best != nil:
		return best, nil
	case first != nil:
		return nil, first
	}
	return nil, fmt.Errorf("%w: a kernel image under /usr/lib/modules or /boot", ErrMissing)
}

func cmpOr(a, b error) error {
	if a != nil {
		return a
	}
	return b
}

// versionLess orders releases by their numbers where they have them: 7.10.0 follows 7.9.0.
func versionLess(a, b string) bool {
	for a != "" && b != "" {
		ca, cb := chunk(a), chunk(b)
		a, b = a[len(ca):], b[len(cb):]
		if ca == cb {
			continue
		}
		if unicode.IsDigit(rune(ca[0])) && unicode.IsDigit(rune(cb[0])) {
			ca, cb = strings.TrimLeft(ca, "0"), strings.TrimLeft(cb, "0")
			if ca == cb {
				continue
			}
			if len(ca) != len(cb) {
				return len(ca) < len(cb)
			}
		}
		return ca < cb
	}
	return len(a) < len(b)
}

// chunk is the leading run of s of digits, or of anything else.
func chunk(s string) string {
	d := unicode.IsDigit(rune(s[0]))
	for i := range len(s) {
		if unicode.IsDigit(rune(s[i])) != d {
			return s[:i]
		}
	}
	return s
}
