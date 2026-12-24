// SPDX-License-Identifier: BSD-3-Clause

package capdir

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/marker"
)

// Writer writes a capture directory, every file under an os.Root that follows no symlink to a file. It
// holds no file open between calls.
type Writer struct {
	dir        string
	last       int   // the last sequence number written
	pending    *Body // the body Body last wrote, for Add to take
	pendingSeq int
	bodies     int64 // the bytes of the bodies the directory holds, its earlier runs' included
	most       int64 // the most they may total, if not zero
}

// MaxBodies is the most bytes the capture tool's bodies total, so its directory stays under DefaultTotal:
// requests.jsonl, links.jsonl and volatile.json take at most about one and a half GiB beside them.
const MaxBodies = 2 << 30

// ErrBodies is a body refused because the directory's bodies would pass MaxBodies with it.
var ErrBodies = errors.New("capdir: the bodies would pass their bound")

func begin(dir string, c Capture, mark func() error) (w *Writer, err error) {
	c.Format = Format
	if err := checkCapture(c); err != nil {
		return nil, fmt.Errorf("capdir: capture.json: %w", err)
	}
	capture, err := jsonLine(c)
	if err != nil {
		return nil, fmt.Errorf("capdir: capture.json: %w", err)
	}
	if err := mark(); err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, empty(dir))
		}
	}()
	w = &Writer{dir: dir, last: math.MinInt}
	err = w.in(func(root *os.Root) error {
		if err := create(root, "capture.json", capture); err != nil {
			return err
		}
		if err := root.Mkdir("bodies", 0o700); err != nil {
			return err
		}
		for _, name := range []string{"requests.jsonl", "links.jsonl", "probes.jsonl"} {
			if err := create(root, name, nil); err != nil {
				return err
			}
		}
		return create(root, "volatile.json", []byte(noneRefetched))
	})
	if err != nil {
		return nil, err
	}
	return w, nil
}

// in runs f on the directory opened as a root, so nothing f opens is reached through a symlink out of it.
func (w *Writer) in(f func(*os.Root) error) error {
	root, err := os.OpenRoot(w.dir)
	if err != nil {
		return err
	}
	return errors.Join(f(root), root.Close())
}

// create writes data to a new file name under root, readable by its owner alone, never over one there.
func create(root *os.Root, name string, data []byte) error {
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Close())
}

// Unbegun says whether dir holds only what a run stopped before its first journal leaves, some of what Create writes or
// nothing: such a run sent nothing.
func Unbegun(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			return false
		}
		switch name := e.Name(); name {
		case marker.Name, "capture.json", "volatile.json", tempName("journal"):
			if !info.Mode().IsRegular() {
				return false
			}
		case "requests.jsonl", "links.jsonl", "probes.jsonl":
			if !info.Mode().IsRegular() || info.Size() != 0 {
				return false
			}
		case "bodies":
			if held, err := os.ReadDir(filepath.Join(dir, name)); err != nil || len(held) != 0 {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// Clear empties dir of what a run that is Unbegun left in it, for another to start there.
func Clear(dir string) error {
	if !Unbegun(dir) {
		return fmt.Errorf("capdir: %s holds more than the start of a capture", dir)
	}
	return empty(dir)
}

// empty removes everything Create wrote into dir.
func empty(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		errs = append(errs, os.RemoveAll(filepath.Join(dir, e.Name())))
	}
	return errors.Join(errs...)
}

// appendLine adds line to the file name in one write, cutting back one that fails part way, so the file
// never holds part of a line. It refuses a line that would take the file past most bytes with ErrFull.
func (w *Writer) appendLine(name string, line []byte, most int64) error {
	return w.in(func(root *os.Root) error {
		f, err := atrest.OpenRegular(root, name, os.O_WRONLY|os.O_APPEND)
		if err != nil {
			return err
		}
		info, err := f.Stat()
		if err == nil && info.Size()+int64(len(line)) > most {
			err = ErrFull
		}
		if err == nil {
			if _, err = f.Write(line); err != nil {
				err = errors.Join(err, f.Truncate(info.Size()))
			}
		}
		return errors.Join(err, f.Close())
	})
}

// jsonLine is v as one line. Nil lists and maps are written empty, so no line holds a null, but for
// a field marked omitzero, which is left out.
func jsonLine(v any) ([]byte, error) {
	b, err := json.Marshal(v, json.Deterministic(true))
	return append(b, '\n'), err
}

// Body streams body into request seq's body file, named by the sequence number and an extension
// from the first Content-Type of headers, hashing it on the way, and returns the file's record for
// that request's line. It refuses a sequence number not above the last request's; a body it cannot
// read to its end or write whole leaves no file.
func (w *Writer) Body(seq int, headers [][2]string, body io.Reader) (*Body, error) {
	if seq <= w.last {
		return nil, fmt.Errorf("capdir: the body of request %d after request %d", seq, w.last)
	}
	file := "bodies/" + strconv.Itoa(seq) + extension(headers)
	hash := sha256.New()
	var n int64
	left := int64(math.MaxInt64 - 1)
	if w.most > 0 {
		left = w.most - w.bodies
	}
	body = io.LimitReader(body, left+1)
	err := w.in(func(root *os.Root) error {
		f, err := root.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		n, err = io.Copy(io.MultiWriter(f, hash), body)
		if err == nil && n > left {
			err = ErrBodies
		}
		if err = errors.Join(err, f.Close()); err != nil {
			return errors.Join(err, root.Remove(file))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	w.pending, w.pendingSeq = &Body{File: file, Len: int(n), SHA256: hex.EncodeToString(hash.Sum(nil))}, seq
	b := *w.pending
	return &b, nil
}

// Rescrub replaces the body Body last wrote for request seq, on no line yet, with it read through again: written
// beside it and renamed over it, so a kill leaves one or the other, never part. It refuses a body that would pass the
// bodies' bound with ErrBodies. When it fails, the body is removed: no file stands that again did not read.
func (w *Writer) Rescrub(seq int, again func(io.Reader) io.Reader) (*Body, error) {
	if w.pending == nil || w.pendingSeq != seq {
		return nil, fmt.Errorf("capdir: request %d has no body to read again", seq)
	}
	file := w.pending.File
	left := int64(math.MaxInt64 - 1)
	if w.most > 0 {
		left = w.most - w.bodies
	}
	hash := sha256.New()
	var n int64
	var err error
	err = w.in(func(root *os.Root) error {
		temp := rescrubName(file)
		err := rescrub(root, file, temp, func(dst io.Writer, src io.Reader) error {
			n, err = io.Copy(io.MultiWriter(dst, hash), io.LimitReader(again(src), left+1))
			if err == nil && n > left {
				err = ErrBodies
			}
			return err
		})
		if err != nil {
			return errors.Join(err, gone(root.Remove(temp)), gone(root.Remove(file)))
		}
		return nil
	})
	if err != nil {
		w.pending = nil
		return nil, err
	}
	w.pending.Len, w.pending.SHA256 = int(n), hex.EncodeToString(hash.Sum(nil))
	b := *w.pending
	return &b, nil
}

// rescrub copies file into temp through copy, then renames temp over file.
func rescrub(root *os.Root, file, temp string, copy func(io.Writer, io.Reader) error) error {
	src, err := root.Open(file)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if err := errors.Join(copy(dst, src), dst.Close()); err != nil {
		return err
	}
	return root.Rename(temp, file)
}

// gone is err unless it says the file was not there.
func gone(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// rescrubName is the file Rescrub writes before renaming it over the body file; a kill can leave it.
func rescrubName(file string) string { return path.Dir(file) + "/." + path.Base(file) + ".tmp" }

// ReadBody reads back the body file b records, as Body wrote it, refusing one whose length or hash differs.
func (w *Writer) ReadBody(b Body) (data []byte, err error) {
	err = w.in(func(root *os.Root) error {
		data, err = readBody(root, b)
		return err
	})
	return data, err
}

// Add writes r's line. A body on r must be the record Body returned for r's sequence number. It
// refuses, writing nothing, a sequence number not above the last one's, a string that is not valid
// UTF-8, a header longer than a capture's reader takes (ErrHeader), a line over MaxLine bytes or one that would take
// requests.jsonl past MaxLines (ErrFull), and whatever a reader refuses in a request. When it refuses or fails it
// removes the body file Body wrote, so a request is on disk whole or not at all.
func (w *Writer) Add(r Request) (err error) {
	pending, pendingSeq := w.pending, w.pendingSeq
	w.pending = nil
	defer func() {
		if err != nil && pending != nil {
			err = errors.Join(err, w.in(func(root *os.Root) error { return root.Remove(pending.File) }))
		}
	}()
	switch {
	case r.Seq <= w.last:
		return fmt.Errorf("capdir: request %d after request %d", r.Seq, w.last)
	case r.Body != nil && (pending == nil || pendingSeq != r.Seq || uncoded(*r.Body) != *pending):
		return fmt.Errorf("capdir: request %d: its body is not the one Body wrote for it", r.Seq)
	}
	for _, headers := range [][][2]string{r.ReqHeaders, r.RespHeaders} {
		for _, h := range headers {
			if !utf8.ValidString(h[0]) || !utf8.ValidString(h[1]) {
				return fmt.Errorf("capdir: request %d: a header that is not UTF-8", r.Seq)
			}
			if len(h[0])+len(h[1]) > maxHeader {
				return fmt.Errorf("capdir: request %d: %w", r.Seq, ErrHeader)
			}
		}
	}
	if err := checkRequest(r); err != nil {
		return fmt.Errorf("capdir: request %d: %w", r.Seq, err)
	}
	line, err := jsonLine(r)
	if err != nil {
		return fmt.Errorf("capdir: request %d: %w", r.Seq, err)
	}
	if len(line) > MaxLine {
		return fmt.Errorf("capdir: request %d: %w", r.Seq, ErrLong)
	}
	if err := w.appendLine("requests.jsonl", line, MaxLines); err != nil {
		return err
	}
	w.last = r.Seq
	if r.Body != nil {
		w.bodies += int64(r.Body.Len)
	}
	return nil
}

// LimitBodies bounds the bytes of the bodies the directory holds, those already written included: Body refuses one
// that would pass most with ErrBodies.
func (w *Writer) LimitBodies(most int64) { w.most = most }

// extension follows the first Content-Type, parameters ignored.
func extension(headers [][2]string) string {
	i := slices.IndexFunc(headers, func(h [2]string) bool { return strings.EqualFold(h[0], "Content-Type") })
	if i < 0 {
		return ".bin"
	}
	media, _, _ := strings.Cut(headers[i][1], ";")
	switch media = strings.ToLower(strings.TrimSpace(media)); {
	case media == "application/json" || strings.HasSuffix(media, "+json"):
		return ".json"
	case media == "application/xml" || media == "text/xml" || strings.HasSuffix(media, "+xml"):
		return ".xml"
	case media == "text/html":
		return ".html"
	case media == "text/plain":
		return ".txt"
	}
	return ".bin"
}

// AddLink writes one line of links.jsonl, refusing, writing nothing, an action Open refuses.
func (w *Writer) AddLink(l Link) error {
	if err := checkLink(l); err != nil {
		return fmt.Errorf("capdir: link: %w", err)
	}
	line, err := jsonLine(l)
	if err != nil {
		return fmt.Errorf("capdir: link: %w", err)
	}
	return w.appendLine("links.jsonl", line, math.MaxInt64)
}

// AddProbe writes one line of probes.jsonl. A line Open would refuse, or one holding a string that is
// not UTF-8, is refused, and nothing is written.
func (w *Writer) AddProbe(p Probe) error {
	if err := checkProbe(p); err != nil {
		return fmt.Errorf("capdir: probe: %w", err)
	}
	line, err := jsonLine(p)
	if err != nil {
		return fmt.Errorf("capdir: probe: %w", err)
	}
	return w.appendLine("probes.jsonl", line, math.MaxInt64)
}

// Volatile replaces volatile.json with v, renaming a new file over it. It refuses, writing nothing,
// what Open would refuse.
func (w *Writer) Volatile(v Volatile) error {
	if err := checkVolatile(v); err != nil {
		return fmt.Errorf("capdir: volatile.json: %w", err)
	}
	line, err := jsonLine(v)
	if err != nil {
		return fmt.Errorf("capdir: volatile.json: %w", err)
	}
	return w.replace("volatile.json", line)
}

// Close replaces capture.json with the final c, renaming a new file over it so that a reader, or
// a crash, never meets it part-written. It refuses, writing nothing, a time that is not in UTC.
func (w *Writer) Close(c Capture) error {
	c.Format = Format
	if err := checkCapture(c); err != nil {
		return fmt.Errorf("capdir: capture.json: %w", err)
	}
	line, err := jsonLine(c)
	if err != nil {
		return fmt.Errorf("capdir: capture.json: %w", err)
	}
	return w.replace("capture.json", line)
}

// replace writes data to a new file and renames it over name.
func (w *Writer) replace(name string, data []byte) error {
	return w.in(func(root *os.Root) error { return replaceIn(root, name, data) })
}

func replaceIn(root *os.Root, name string, data []byte) error {
	temp := tempName(name)
	f, err := root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err == nil {
		err = root.Rename(temp, name)
	}
	if err != nil {
		return errors.Join(err, root.Remove(temp))
	}
	return nil
}

// ErrIncomplete is the refusal to change the capture.json of a capture that stopped before it was complete, and
// ErrUntaggable that of a directory whose capture.json cannot be read or would not hold the tags.
var (
	ErrIncomplete = errors.New("capdir: the capture is not complete")
	ErrUntaggable = errors.New("capdir: no capture.json that can be read and hold the tags")
)

// SetTags records states as the named states the capture directory dir shows, in place of any it recorded, unit as its
// unit and family as its family, and changes nothing else of it: capture.json is replaced whole, as the writer replaces it.
// Nil states leave the states it records as they are, an empty unit its unit and an empty family its family. A capture
// that is not complete is refused, and so is a family that is not a family's name (ValidFamily). The caller holds dir's
// lock, so a temporary file found there is one a killed SetTags left.
func SetTags(dir string, states []string, unit, family string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrUntaggable, err)
	}
	defer root.Close()
	c, err := ReadCapture(root)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrUntaggable, err)
	}
	if c.Stop != StopComplete {
		return ErrIncomplete
	}
	if states != nil {
		c.States = slices.Clone(states)
	}
	if unit != "" {
		c.Unit = unit
	}
	if family != "" {
		if !ValidFamily(family) {
			return fmt.Errorf("%w: the family is no family's name", ErrUntaggable)
		}
		c.Family = family
	}
	if err := checkCapture(c); err != nil {
		return fmt.Errorf("%w: %w", ErrUntaggable, err)
	}
	line, err := jsonLine(c)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrUntaggable, err)
	}
	if err := root.Remove(tempName("capture.json")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return replaceIn(root, "capture.json", line)
}

// tempName is the file replace writes before renaming it over name; a kill can leave it.
func tempName(name string) string { return "." + name + ".tmp" }

// uncoded is b without its coding, which the line gives and Body does not know.
func uncoded(b Body) Body {
	b.Coding = ""
	return b
}
