// SPDX-License-Identifier: BSD-3-Clause

package capdir

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/marker"
)

// MaxJournal is the most bytes a journal holds.
const MaxJournal = 64 << 10

// MaxSessions is the most undeleted session paths a journal holds, named and hidden.
const MaxSessions = 4

// MaxSecrets is the most tokens a journal holds the digests of; maxForms the most digests it holds of one, and
// MaxLengths the most lengths among all of them, which a resume's scrub pays for each byte.
const (
	MaxSecrets = 8
	maxForms   = 64
	MaxLengths = 64
	MaxDigest  = 32 << 10 // the longest value digested: a token's every form is shorter
)

// MaxLine is the most bytes of one line of requests.jsonl, its newline included.
const MaxLine = 1 << 20

// MaxLines is the most bytes of requests.jsonl Check reads, so the lines a resume holds stay bounded
// whatever their count.
const MaxLines = 256 << 20

// maxTop is the most entries Check lists in the directory itself.
const maxTop = 64

// Journal is the state a capture that can still be resumed keeps beside its lines: what no line can
// rebuild. It never holds a credential.
type Journal struct {
	Seq         int               `json:"seq"` // the last line written
	Written     time.Time         `json:"written"`
	Settings    map[string]string `json:"settings"` // the first run's, by journal key, as text
	Requests    int               `json:"requests"` // counted toward the request cap
	RuntimeMS   int64             `json:"runtime_ms"`
	UnhealthyMS int64             `json:"unhealthy_ms"`
	Backoff     int               `json:"backoffCount"` // failures in a row, which double the next wait
	ErrorRun    int               `json:"errorRun"`
	Guards      Guards            `json:"guards"`
	Sessions    []string          `json:"sessions"` // not yet deleted, the current one first
	// SessionsDropped counts the sessions dropped from Sessions to bound it whose DELETE has not yet come
	// back ok or gone.
	SessionsDropped int `json:"sessionsDropped"`
	// ScrubSalt is the capture's salt, in hex, that a resume draws the key to the earlier runs' secrets from.
	ScrubSalt string `json:"scrubSalt,omitzero"`
	// Secrets are, for each token the runs issued, oldest first, the digests of its forms. SecretsDropped counts
	// the tokens dropped from it to bound it.
	Secrets        [][]Digest `json:"secrets,omitzero"`
	SecretsDropped int        `json:"secretsDropped,omitzero"`
	// HiddenSessions are the digests of the undeleted sessions whose paths hold a secret, which Sessions cannot name.
	HiddenSessions []Digest    `json:"hiddenSessions,omitzero"`
	LeafSHA256     string      `json:"leafSha256"`
	TLS            *TLSFacts   `json:"tls,omitzero"`
	Skew           *Skew       `json:"skew,omitzero"`
	Probes         []SentProbe `json:"probes"`
	Pass2          bool        `json:"pass2"` // a pass2 line was written
	Stop           Stop        `json:"stop"`  // empty while a run is running
	Runs           []Run       `json:"runs"`
}

// Digest is a value as a key knows it: its length and a MAC in hex, so a run can know the value again, met whole,
// without holding it. It holds nothing else: a value derived from the key alone would let a guess at the password
// be tested.
type Digest struct {
	Len int    `json:"len"`
	MAC string `json:"mac"`
}

// SentProbe is a probe about to be sent, or sent: its line once written, 0 until then.
type SentProbe struct {
	ID  ProbeID `json:"id"`
	Seq int     `json:"seq"`
}

// Run is one run of a capture: when it started, the time since the run before it last wrote its
// journal, and how it ended, killed for one that never did. A resume lists how each DELETE of an
// earlier run's session went.
type Run struct {
	Start       time.Time `json:"start"`
	GapMS       int64     `json:"gap_ms"`
	ClockBack   bool      `json:"clockBack,omitzero"`
	Stop        Stop      `json:"stop"`
	StaleLogout []string  `json:"staleLogout,omitzero"`
}

// staleOutcomes are how a DELETE of an earlier run's session can go: gone is a 404, the session no longer there.
var staleOutcomes = []string{"ok", "failed", "timeout", "gone"}

// ErrLong is a line refused because it is over MaxLine bytes.
var ErrLong = fmt.Errorf("its line is over %d bytes", MaxLine)

// ErrHeader is a header the writer refuses because it is longer than a reader of a capture directory takes.
var ErrHeader = fmt.Errorf("a header is over %d bytes", maxHeader)

// ErrLimit is the refusal of a file, a line or a body past its bound, or of a read past its byte budget.
var ErrLimit = atrest.ErrLimit

// errBodyRecord is the refusal of a body file whose length or hash differs from the record of it.
var errBodyRecord = errors.New("capdir: a body differs from its record")

// ErrFormat is the refusal of a capture.json that does not name Format as its format.
var ErrFormat = errors.New("capdir: another format")

// ErrFull is a line refused because requests.jsonl would pass MaxLines with it.
var ErrFull = errors.New("capdir: requests.jsonl would pass its bound")

// journalKeys are the settings a journal records, by journal key: the flag name of the build that wrote it.
var journalKeys = []string{"target", "platform", "role", "note", "auth", "family", "no-probes", "pass2", "interval",
	"timeout", "max-body", "backoff-base", "backoff-cap", "retries", "error-run", "max-requests", "max-runtime",
	"relogin-window", "latency-factor", "health-fails", "max-unhealthy", "probe-timeout", "log-pages", "log-entries",
	"max-members", "max-links", "max-link-bytes", "pass2-delay", "pass2-changes", "state", "unit"}

// ReadJournal reads the journal of the capture directory at dir, refusing one over MaxJournal bytes, one
// that is a symlink or not a regular file, and anything the format does not allow.
func ReadJournal(dir string) (Journal, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return Journal{}, err
	}
	defer root.Close()
	data, err := atrest.ReadRegular(root, "journal", MaxJournal)
	if err != nil {
		return Journal{}, err
	}
	var j Journal
	if err := decode(data, &j); err != nil {
		return Journal{}, fmt.Errorf("capdir: journal: %w", err)
	}
	if err := checkJournal(j); err != nil {
		return Journal{}, fmt.Errorf("capdir: journal: %w", err)
	}
	return j, nil
}

func readCapture(root *os.Root) (Capture, error) {
	var c Capture
	data, err := atrest.ReadRegular(root, "capture.json", MaxLine)
	if err != nil {
		return c, err
	}
	if err := decode(data, &c); err != nil {
		return c, fmt.Errorf("capdir: capture.json: %w", err)
	}
	if c.Format != Format {
		return c, fmt.Errorf("capdir: format %d, want %d", c.Format, Format)
	}
	return c, checkCapture(c)
}

// sizedRegular checks name under root is a regular file with one link, of at most most bytes, reading none, and
// returns its size.
func sizedRegular(root *os.Root, name string, most int64) (int64, error) {
	f, err := atrest.OpenRegular(root, name, os.O_RDONLY)
	if err != nil {
		return 0, err
	}
	info, err := f.Stat()
	if err != nil {
		return 0, errors.Join(err, f.Close())
	}
	if info.Size() > most {
		err = ErrLimit
	}
	return info.Size(), errors.Join(err, f.Close())
}

// ReadRegular is atrest.ReadRegular.
func ReadRegular(root *os.Root, name string, most int64) ([]byte, error) {
	return atrest.ReadRegular(root, name, most)
}

// Journal replaces the journal with j, renaming a new file over it, so it is never seen part-written.
// It refuses, writing nothing, what ReadJournal would refuse.
func (w *Writer) Journal(j Journal) error {
	if err := checkJournal(j); err != nil {
		return fmt.Errorf("capdir: journal: %w", err)
	}
	line, err := jsonLine(j)
	if err != nil {
		return fmt.Errorf("capdir: journal: %w", err)
	}
	if len(line) > MaxJournal {
		return fmt.Errorf("capdir: journal over %d bytes", MaxJournal)
	}
	return w.replace("journal", line)
}

// RemoveJournal removes the journal, once the capture can no longer be resumed.
func (w *Writer) RemoveJournal() error {
	return w.in(func(root *os.Root) error {
		if err := root.Remove("journal"); !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	})
}

func checkJournal(j Journal) error {
	switch {
	case j.Written.Location() != time.UTC:
		return errors.New("written is not in UTC with a Z")
	case j.Seq < 0 || j.Requests < 0 || j.RuntimeMS < 0 || j.UnhealthyMS < 0 || j.Backoff < 0 || j.ErrorRun < 0 ||
		j.SessionsDropped < 0:
		return errors.New("a count below zero")
	case min(j.Guards.Backoff, j.Guards.Errors, j.Guards.Latency) < 0:
		return errors.New("a guard below zero")
	case len(j.Sessions)+len(j.HiddenSessions) > MaxSessions || slices.Contains(j.Sessions, ""):
		return fmt.Errorf("%d sessions", len(j.Sessions)+len(j.HiddenSessions))
	case j.SecretsDropped < 0 || len(j.Secrets) > MaxSecrets:
		return fmt.Errorf("%d secrets", len(j.Secrets))
	case !fingerprint(j.ScrubSalt) || j.ScrubSalt == "" && (len(j.Secrets) > 0 || len(j.HiddenSessions) > 0):
		return errors.New("scrubSalt is not 32 bytes in lower-case hex")
	case !fingerprint(j.LeafSHA256):
		return errors.New("leafSha256 is not a SHA-256 in lower-case hex")
	case j.Skew != nil && j.Skew.Seq < 1:
		return fmt.Errorf("skew at seq %d", j.Skew.Seq)
	case j.Stop != "" && !j.Stop.known():
		return errors.New("a stop no run gives")
	case len(j.Runs) == 0:
		return errors.New("no runs")
	}
	if len(j.Settings) != len(journalKeys) {
		return fmt.Errorf("%d settings, want %d", len(j.Settings), len(journalKeys))
	}
	for _, name := range journalKeys {
		if _, ok := j.Settings[name]; !ok {
			return fmt.Errorf("no setting %s", name)
		}
	}
	lengths := map[int]bool{}
	for _, forms := range append(slices.Clone(j.Secrets), j.HiddenSessions) {
		if len(forms) > maxForms {
			return fmt.Errorf("%d digests of one secret", len(forms))
		}
		for _, d := range forms {
			if d.Len < 1 || d.Len > MaxDigest || len(d.MAC) != 32 || !lowerHex(d.MAC) {
				return errors.New("a digest the scrub gives no secret")
			}
			lengths[d.Len] = true
		}
	}
	if len(lengths) > MaxLengths {
		return fmt.Errorf("digests of %d lengths", len(lengths))
	}
	for i, p := range j.Probes {
		if p.ID == "" || p.Seq < 0 {
			return fmt.Errorf("probe %d", i)
		}
	}
	return checkRuns(j.Runs, true)
}

// checkRuns holds what capture.json and the journal share; a journal's last run may still be running.
func checkRuns(runs []Run, running bool) error {
	for i, r := range runs {
		last := i == len(runs)-1
		switch {
		case r.Start.Location() != time.UTC:
			return fmt.Errorf("run %d: start is not in UTC with a Z", i)
		case r.GapMS < 0, r.ClockBack && r.GapMS != 0, i == 0 && (r.GapMS != 0 || r.ClockBack):
			return fmt.Errorf("run %d: gap %d", i, r.GapMS)
		case r.Stop == "" && (!running || !last):
			return fmt.Errorf("run %d: no stop", i)
		case r.Stop != "" && r.Stop != StopKilled && !r.Stop.known():
			return fmt.Errorf("run %d: a stop no run gives", i)
		case (i == 0) != (r.StaleLogout == nil):
			return fmt.Errorf("run %d: staleLogout on the first run, or none on a resume", i)
		}
		for _, o := range r.StaleLogout {
			if !slices.Contains(staleOutcomes, o) {
				return fmt.Errorf("run %d: an unknown staleLogout", i)
			}
		}
	}
	return nil
}

// fingerprint is empty, or a SHA-256 in lower-case hex.
func lowerHex(s string) bool {
	_, err := hex.DecodeString(s)
	return err == nil && strings.ToLower(s) == s
}

func fingerprint(s string) bool {
	if s == "" {
		return true
	}
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == 32 && strings.ToLower(s) == s
}

// Resumed is a capture directory checked to go on with it, and what a kill left in it to repair.
type Resumed struct {
	*Writer
	Capture  Capture
	Requests []Request
	Probes   []Probe
	whole    int64    // the bytes of requests.jsonl in whole lines
	torn     bool     // a last line with no newline follows them
	strays   []string // what a kill left: the body of the request after the last line, and replace's own files
}

// bodyExtensions are those Body gives a file.
var bodyExtensions = []string{".json", ".xml", ".html", ".txt", ".bin"}

// Check reads the capture directory at dir to go on with it after a run that may have been killed,
// changing nothing. It refuses a symlink or anything but a regular file where it reads, a seq other than
// 1, 2, 3 and so on, a body whose length or hash differs from its line's, a line over MaxLine bytes, a
// last line with no newline over it, more than most lines or MaxLines bytes of them, a body over maxBody
// bytes, a body file no line names but the one a kill can leave, of the request after the last line, and
// a directory without the marker.
func Check(dir string, most int, maxBody int64) (*Resumed, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	r := &Resumed{}
	if r.Capture, err = readCapture(root); err != nil {
		return nil, err
	}
	if r.Requests, r.whole, r.torn, err = readBounded(root, most); err != nil {
		return nil, err
	}
	if data, err := atrest.ReadRegular(root, "probes.jsonl", MaxLine); err != nil {
		return nil, err
	} else if r.Probes, err = parseLines[Probe](data, "probes.jsonl"); err != nil {
		return nil, err
	}
	named := map[string]bool{}
	for i, req := range r.Requests {
		if req.Seq != i+1 {
			return nil, fmt.Errorf("capdir: requests.jsonl line %d has seq %d", i+1, req.Seq)
		}
		if err := checkRequest(req); err != nil {
			return nil, fmt.Errorf("capdir: requests.jsonl line %d: %w", i+1, err)
		}
		if req.Body == nil {
			continue
		}
		if int64(req.Body.Len) > maxBody {
			return nil, fmt.Errorf("capdir: the body of line %d is over %d bytes", i+1, maxBody)
		}
		if err := hashed(root, *req.Body); err != nil {
			return nil, err
		}
		named[req.Body.File] = true
	}
	top, err := list(root, ".", maxTop)
	if err != nil {
		return nil, err
	}
	marked := false
	for _, e := range top {
		switch name := e.Name(); {
		case name == "bodies" && e.Type().IsDir():
		case !e.Type().IsRegular() || hardLinked(e):
			return nil, atrest.ErrNotRegular
		case name == marker.Name:
			marked = true
		case slices.ContainsFunc([]string{"journal", "capture.json", "volatile.json"}, func(n string) bool {
			return name == tempName(n)
		}):
			r.strays = append(r.strays, name)
		}
	}
	if !marked {
		return nil, errors.New("capdir: no marker")
	}
	bodies, err := list(root, "bodies", most+1)
	if err != nil {
		return nil, err
	}
	next := "bodies/" + strconv.Itoa(len(r.Requests)+1)
	for _, e := range bodies {
		switch name := "bodies/" + e.Name(); {
		case !e.Type().IsRegular() || hardLinked(e):
			return nil, atrest.ErrNotRegular
		case named[name]:
		case slices.ContainsFunc(bodyExtensions, func(ext string) bool {
			return name == next+ext || name == rescrubName(next+ext)
		}):
			r.strays = append(r.strays, name)
		default:
			return nil, errors.New("capdir: a body file no line names")
		}
	}
	last := math.MinInt
	if n := len(r.Requests); n > 0 {
		last = r.Requests[n-1].Seq
	}
	r.Writer = &Writer{dir: dir, last: last}
	for _, req := range r.Requests {
		if req.Body != nil {
			r.bodies += int64(req.Body.Len)
		}
	}
	return r, nil
}

// hardLinked says whether the file e names has another name besides, or cannot be told.
func hardLinked(e os.DirEntry) bool {
	info, err := e.Info()
	return err != nil || atrest.Linked(info)
}

// hashed refuses the body file b records when its length or hash differs, reading it a block at a time.
func hashed(root *os.Root, b Body) error {
	f, err := atrest.OpenRegular(root, b.File, os.O_RDONLY)
	if err != nil {
		return err
	}
	hash := sha256.New()
	n, err := io.Copy(hash, io.LimitReader(f, int64(b.Len)+1))
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if !b.matches(n, hash.Sum(nil)) {
		return errBodyRecord
	}
	return nil
}

// list reads the entries of the directory name under root, refusing a symlink to one and more than most
// entries, without reading past them.
func list(root *os.Root, name string, most int) ([]os.DirEntry, error) {
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if entry, err := root.Lstat(name); err != nil || !opened.IsDir() || !os.SameFile(opened, entry) {
		return nil, errors.Join(err, fmt.Errorf("capdir: %s is not a directory", name))
	}
	var out []os.DirEntry
	for {
		batch, err := f.ReadDir(256)
		if out = append(out, batch...); len(out) > most {
			return nil, fmt.Errorf("capdir: %s holds more than %d entries", name, most)
		}
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
	}
}

// Repair cuts away the last line with no newline and removes the files a kill left that Check found.
func (r *Resumed) Repair() error {
	return r.in(func(root *os.Root) error {
		if r.torn {
			f, err := atrest.OpenRegular(root, "requests.jsonl", os.O_WRONLY)
			if err != nil {
				return err
			}
			if err := errors.Join(f.Truncate(r.whole), f.Close()); err != nil {
				return err
			}
		}
		for _, name := range r.strays {
			if err := root.Remove(name); err != nil {
				return err
			}
		}
		return nil
	})
}

func parseLines[T any](data []byte, name string) ([]T, error) {
	var out []T
	for line := range bytes.Lines(data) {
		var v T
		if err := decode(line, &v); err != nil {
			return nil, fmt.Errorf("capdir: %s line %d: %w", name, len(out)+1, err)
		}
		out = append(out, v)
	}
	return out, nil
}

// readBounded reads requests.jsonl a line at a time, each at most MaxLine bytes, at most most of them and
// MaxLines bytes in all, and reports the bytes in whole lines and whether a last line with no newline
// follows.
func readBounded(root *os.Root, most int) ([]Request, int64, bool, error) {
	f, err := atrest.OpenRegular(root, "requests.jsonl", os.O_RDONLY)
	if err != nil {
		return nil, 0, false, err
	}
	defer f.Close()
	var out []Request
	var whole int64
	buf := make([]byte, 0, 64<<10)
	chunk := make([]byte, 64<<10)
	for {
		n, rerr := f.Read(chunk)
		buf = append(buf, chunk[:n]...)
		for {
			i := bytes.IndexByte(buf, '\n')
			if i < 0 {
				break
			}
			switch {
			case i+1 > MaxLine:
				return nil, 0, false, fmt.Errorf("capdir: requests.jsonl line %d over %d bytes", len(out)+1, MaxLine)
			case len(out) >= most:
				return nil, 0, false, fmt.Errorf("capdir: requests.jsonl holds more than %d lines", most)
			case whole+int64(i+1) > MaxLines:
				return nil, 0, false, fmt.Errorf("capdir: requests.jsonl over %d bytes", MaxLines)
			}
			var req Request
			if err := decode(buf[:i+1], &req); err != nil {
				return nil, 0, false, fmt.Errorf("capdir: requests.jsonl line %d: %w", len(out)+1, err)
			}
			out = append(out, req)
			whole += int64(i + 1)
			buf = buf[i+1:]
		}
		if len(buf) > MaxLine {
			return nil, 0, false, fmt.Errorf("capdir: requests.jsonl line %d over %d bytes", len(out)+1, MaxLine)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return nil, 0, false, rerr
		}
	}
	return out, whole, len(buf) > 0, nil
}

// Rewrite empties links.jsonl and probes.jsonl, for a run that writes them again whole.
func (w *Writer) Rewrite() error {
	return w.in(func(root *os.Root) error {
		for _, name := range []string{"links.jsonl", "probes.jsonl"} {
			f, err := atrest.OpenRegular(root, name, os.O_WRONLY)
			if err != nil {
				return err
			}
			if err := errors.Join(f.Truncate(0), f.Close()); err != nil {
				return err
			}
		}
		return nil
	})
}
