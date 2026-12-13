// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/rules"
)

var errInput = errors.New("an input is missing, unreadable or not as required")

// resolve is p as the kernel would reach it: the part that exists with its links followed, the rest joined on.
func resolve(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	rest := ""
	for cur := abs; ; {
		r, err := filepath.EvalSymlinks(cur)
		if err == nil {
			return filepath.Join(r, rest), nil
		}
		if _, lerr := os.Lstat(cur); lerr == nil {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", err
		}
		rest, cur = filepath.Join(filepath.Base(cur), rest), parent
	}
}

func inside(child, parent string) bool {
	rel, err := filepath.Rel(parent, child)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// readKey reads the key file: a regular file, not a link, private to its owner, of exactly 32 bytes, outside any
// git work tree.
func readKey(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 || info.Size() != 32 {
		return nil, errInput
	}
	real, err := resolve(path)
	if err != nil || atrest.WorkTree(filepath.Dir(real)) != "" {
		return nil, errInput
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, errInput
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(opened, info) {
		return nil, errInput
	}
	key, err := io.ReadAll(io.LimitReader(f, 33))
	if err != nil || len(key) != 32 {
		return nil, errInput
	}
	return key, nil
}

// input is the input a run names, read: where it is, what form it is in, the options that shape the run, and the
// identity map it carries in.
type input struct {
	options
	abs, resolved string
	form          form
	carried       []mapLine
}

// options are the key, the rule set and the lists a run reads before anything else of its own.
type options struct {
	key     []byte
	set     *rules.Set
	deny    []string
	waivers []Waiver
}

// newKey is the key of a run given none: fresh, never written, so its pseudonyms agree within the run and cannot be
// matched, or confirmed against guessed originals, afterwards.
func newKey() []byte {
	key := make([]byte, 32)
	_, _ = rand.Read(key) // crypto/rand.Read never returns an error
	drewKey(key)
	return key
}

func readOptions(s *settings) (*options, error) {
	var key []byte
	if s.key == "" {
		key = newKey()
	} else {
		var err error
		if key, err = readKey(s.key); err != nil {
			return nil, exit.Usagef("the key is not as required")
		}
	}
	set, err := ruleSet(s.rules, s.roost)
	if err != nil {
		return nil, err
	}
	deny, waivers, err := lists(s.denylist, s.waivers)
	if err != nil {
		return nil, err
	}
	return &options{key: key, set: set, deny: deny, waivers: waivers}, nil
}

// readCarried reads the identity map --map-in names, if any, made with the key.
func readCarried(s *settings, key []byte) ([]mapLine, error) {
	if s.mapIn == "" {
		return nil, nil
	}
	carried, err := readMap(s.mapIn, key)
	if err != nil {
		return nil, exit.Usagef("the identity map is not usable or was made with another key")
	}
	return carried, nil
}

// readInput resolves --in, detects its form and reads the options, unless the caller has them, and the identity map.
func readInput(s *settings, o *options) (*input, error) {
	abs, err := filepath.Abs(s.in)
	if err != nil {
		return nil, exit.Usagef("--in is not usable")
	}
	inR, err := resolve(s.in)
	if err != nil {
		return nil, exit.Usagef("--in is not usable")
	}
	if o == nil {
		if o, err = readOptions(s); err != nil {
			return nil, err
		}
	}
	frm, err := detect(inR)
	if err != nil {
		return nil, exit.Usagef("--in is no capture directory or IPMI directory")
	}
	carried, err := readCarried(s, o.key)
	if err != nil {
		return nil, err
	}
	return &input{options: *o, abs: abs, resolved: inR, form: frm, carried: carried}, nil
}

// readCapped reads a regular file of at most most bytes.
func readCapped(path string, most int) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, errInput
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return nil, errInput
	}
	data, err := io.ReadAll(io.LimitReader(f, int64(most)+1))
	if err != nil || len(data) > most {
		return nil, errInput
	}
	return data, nil
}

var formatNames = map[string]bool{"UNSANITIZED": true, "capture.json": true, "requests.jsonl": true, "links.jsonl": true,
	"probes.jsonl": true, "volatile.json": true, "bodies": true}

// countIgnored counts the entries of the input the output will not carry: those outside the format, and body
// files no request names.
func countIgnored(root *os.Root, d *capdir.Dir) (int, error) {
	named := map[string]bool{}
	for _, r := range d.Requests {
		if r.Body != nil {
			named[r.Body.File] = true
		}
	}
	n := 0
	count := func(sub string, ok func(string) bool) error {
		f, err := root.Open(sub)
		if err != nil {
			return err
		}
		defer f.Close()
		for {
			entries, err := f.ReadDir(256)
			for _, e := range entries {
				if !ok(e.Name()) {
					n++
				}
			}
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return err
			}
		}
	}
	if err := count(".", func(name string) bool { return formatNames[name] }); err != nil {
		return 0, errInput
	}
	if err := count("bodies", func(name string) bool { return named["bodies/"+name] }); err != nil {
		return 0, errInput
	}
	return n, nil
}
