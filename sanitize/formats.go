// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"syscall"

	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/format/capdir"
)

// form is the shape an input has.
type form int

const (
	formCapture form = iota + 1
	formIPMI
)

// ipmiNames are the files of an IPMI dump, in the order the output lists them.
var ipmiNames = []string{"fru", "sdr", "sel", "lan-print", "mc-info", "mc-guid"}

const (
	// maxInput bounds the bytes a run decodes from coded bodies in all.
	maxInput = 1 << 30
	// maxIPMIFile bounds one IPMI dump file.
	maxIPMIFile = 16 << 20
)

// limits are the operator's ceilings on a capture directory: the bytes its files and bodies total, and one body's.
type limits struct{ total, body int64 }

// openDir opens the capture directory at dir through one root, under the bounds its capture.json and lim give, as at
// names the open; done releases both.
func openDir(dir string, lim limits, at string) (d *capdir.Dir, done func(), err error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, nil, err
	}
	if d, err = openIn(root, dir, lim, at); err != nil {
		return nil, nil, errors.Join(err, root.Close())
	}
	return d, func() { d.Close(); root.Close() }, nil
}

// openIn is openDir through root, which stays open.
func openIn(root *os.Root, dir string, lim limits, at string) (*capdir.Dir, error) {
	c, err := capdir.ReadCapture(root)
	if err != nil {
		return nil, err
	}
	return capdir.OpenRoot(root, bounded(at, dir, capdir.CaptureBounds(c, lim.total)))
}

// ceilings reads the operator's ceilings, which may raise the defaults but not lower them, nor pass what one body may
// be.
func ceilings(total, body string) (limits, error) {
	t, err := strconv.ParseInt(total, 10, 64)
	if err != nil || t < capdir.DefaultTotal {
		return limits{}, exit.Usagef("--max-input is a count of bytes no lower than 4294967296")
	}
	b, err := strconv.ParseInt(body, 10, 64)
	if err != nil || b < capdir.DefaultBody || b > capdir.MaxBody {
		return limits{}, exit.Usagef("--max-body is a count of bytes from 67108864 to 1073741824")
	}
	return limits{t, b}, nil
}

// detect says which form the directory at path, with its links resolved, is, by the files that mark a form. An input
// that is no directory, or of no form or two, is refused.
func detect(path string) (form, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() {
		return 0, errInput
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return 0, errInput
	}
	defer root.Close()
	var found []form
	has := func(name string) bool {
		_, err := root.Lstat(name)
		return err == nil
	}
	if has("capture.json") {
		found = append(found, formCapture)
	}
	if slices.ContainsFunc(ipmiNames, has) {
		found = append(found, formIPMI)
	}
	if len(found) != 1 {
		return 0, errInput
	}
	return found[0], nil
}

// readRegular reads a file of the root, a regular file of at most most bytes.
func readRegular(root *os.Root, name string, most int64) ([]byte, error) {
	// A root follows a link inside it, so the entry itself is looked at first.
	if info, err := root.Lstat(name); err != nil || !info.Mode().IsRegular() {
		return nil, errInput
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, errInput
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() || info.Size() > most {
		return nil, errInput
	}
	data, err := io.ReadAll(io.LimitReader(f, most+1))
	if err != nil || int64(len(data)) > most {
		return nil, errInput
	}
	return data, nil
}

// ipmiFile is one dump of an IPMI directory.
type ipmiFile struct{ name, text string }

// readIPMI reads the IPMI dumps the directory at path holds, which are text: a file that is linked, holds a NUL
// byte or passes maxIPMIFile is refused. It counts the entries it leaves out.
func readIPMI(path string) (files []ipmiFile, ignored int, err error) {
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, 0, errInput
	}
	defer root.Close()
	for _, name := range ipmiNames {
		if _, err := root.Lstat(name); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		data, err := readRegular(root, name, maxIPMIFile)
		if err != nil || bytes.IndexByte(data, 0) >= 0 {
			return nil, 0, errInput
		}
		files = append(files, ipmiFile{name, string(data)})
	}
	dir, err := root.Open(".")
	if err != nil {
		return nil, 0, errInput
	}
	defer dir.Close()
	for {
		entries, err := dir.ReadDir(256)
		for _, e := range entries {
			if !slices.Contains(ipmiNames, e.Name()) {
				ignored++
			}
		}
		if errors.Is(err, io.EOF) {
			return files, ignored, nil
		}
		if err != nil {
			return nil, 0, errInput
		}
	}
}
