// SPDX-License-Identifier: BSD-3-Clause

package https

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/internal/draw"
	"github.com/sineferro/tyto/internal/wire"
)

// Kind is what a protocol fault does to a request it applies to.
type Kind string

const (
	Latency   Kind = "latency"    // the answer is held for Delay on the node clock, then written
	Status    Kind = "status"     // the controller is not asked: the answer is Code, with RetryAfter and Body
	Reset     Kind = "reset"      // the connection is reset, unanswered
	TLS       Kind = "tls"        // a TLS record the client cannot read is sent in place of an answer
	Truncate  Kind = "truncate"   // the answer, its whole length declared, is cut after Bytes body bytes and closed
	Hang      Kind = "hang"       // never answered: held until the client goes or the listener closes
	Expire    Kind = "expire"     // the session the request presents ends before the controller answers it
	StaleETag Kind = "stale-etag" // the answer's ETag is one that no longer names its body
)

// StatusBody is a status override's body.
type StatusBody string

const (
	ErrorBody StatusBody = "error" // the answering controller's error form
	EmptyBody StatusBody = "empty"
	GivenBody StatusBody = "given"
)

// Kinds are every kind of fault, in a fixed order.
func Kinds() []Kind { return []Kind{Latency, Status, Reset, TLS, Truncate, Hang, Expire, StaleETag} }

// StatusBodies are every body a status override may have, in a fixed order.
func StatusBodies() []StatusBody { return []StatusBody{ErrorBody, EmptyBody, GivenBody} }

// Fault is one protocol fault: what it does and what it matches.
type Fault struct {
	Kind        Kind
	Method      string  // "" matches any
	Path        string  // a path.Match pattern; "" matches any
	Probability float64 // of a match applying, in (0, 1]
	Count       int     // the most times it applies; 0 for no limit
	// After and For are its window on the node clock, from when it was added; For 0 leaves it open.
	After, For time.Duration
	Delay      time.Duration // Latency
	Code       int           // Status
	RetryAfter string        // Status: seconds or an HTTP-date; "" sends none
	Body       StatusBody    // Status
	Given      []byte        // Status with GivenBody
	// Bytes is how many body bytes Truncate sends, and Hang once the controller has answered; a Hang with Bytes
	// below zero holds the request before the controller is asked.
	Bytes int
}

// Listed is a fault as the table holds it.
type Listed struct {
	ID      int
	Fault   Fault
	Added   time.Time // on the node clock
	Applied int
	Holding int // connections a hang holds now
}

// The bounds on a fault table.
const (
	maxFaults  = 64
	maxGiven   = 4 << 10
	maxPattern = 1024
	maxDelay   = 24 * time.Hour
	maxBytes   = maxBody
)

var (
	errFault     = errors.New("redfish: not a fault the listener can apply")
	errFull      = errors.New("redfish: the fault table is full")
	errNoFault   = errors.New("redfish: no such fault")
	errFaultable = errors.New("redfish: faults need a controller that can take them")
)

// Faults is a listener's protocol fault table, changed while it serves. Which matches apply is drawn from its seed,
// so a run with the same seed and the same requests applies the same faults.
type Faults struct {
	clk  clock.Clock
	seed []byte

	mu   sync.Mutex
	next int
	set  []*entry
}

type entry struct {
	Listed
	matched uint64 // matches seen, the index of each one's draw
}

// NewFaults returns an empty table on clk, drawing from seed; an empty seed draws one from the system.
func NewFaults(clk clock.Clock, seed []byte) (*Faults, error) {
	seed = slices.Clone(seed)
	if len(seed) == 0 {
		seed = make([]byte, 32)
		if _, err := rand.Read(seed); err != nil {
			return nil, err
		}
	}
	return &Faults{clk: clk, seed: seed}, nil
}

// Add adds f, applying from now, and returns it as listed.
func (fs *Faults) Add(f Fault) (Listed, error) {
	if !f.valid() {
		return Listed{}, errFault
	}
	f.Given = slices.Clone(f.Given)
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if len(fs.set) >= maxFaults {
		return Listed{}, errFull
	}
	fs.next++
	e := &entry{Listed: Listed{ID: fs.next, Fault: f, Added: fs.clk.Now()}}
	fs.set = append(fs.set, e)
	return e.copied(), nil
}

// copied is e as listed, sharing nothing with the table.
func (e *entry) copied() Listed {
	l := e.Listed
	l.Fault.Given = slices.Clone(l.Fault.Given)
	return l
}

// List is every fault the table holds, oldest first.
func (fs *Faults) List() []Listed {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	out := make([]Listed, 0, len(fs.set))
	for _, e := range fs.set {
		out = append(out, e.copied())
	}
	return out
}

// Clear removes the fault id.
func (fs *Faults) Clear(id int) error {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	i := slices.IndexFunc(fs.set, func(e *entry) bool { return e.ID == id })
	if i < 0 {
		return errNoFault
	}
	fs.set = slices.Delete(fs.set, i, i+1)
	return nil
}

// ClearAll removes every fault.
func (fs *Faults) ClearAll() {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	fs.set = nil
}

// match is the fault that applies to a request of method at p now, if one does: the first added that matches it and
// whose draw for this match comes up. A draw that does not come up uses none of the fault's count; a match a stand-in
// answers uses its draw, and gives its count back through unapply.
func (fs *Faults) match(method, p string) (applied, bool) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	now := fs.clk.Now()
	for _, e := range fs.set {
		f := e.Fault
		from := e.Added.Add(f.After)
		switch {
		case f.Count > 0 && e.Applied >= f.Count,
			f.Method != "" && f.Method != method,
			f.Path != "" && !matches(f.Path, p) && !matches(slashed(f.Path), p),
			now.Before(from),
			f.For > 0 && !now.Before(from.Add(f.For)):
			continue
		}
		n := e.matched
		e.matched++
		if f.Probability < 1 && fs.draw(e.ID, n) >= f.Probability {
			continue
		}
		e.Applied++
		return applied{e.copied().Fault, e.ID}, true
	}
	return applied{}, false
}

// unapply gives back the count a fault applied to a request it did not answer after all.
func (fs *Faults) unapply(id int) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	for _, e := range fs.set {
		if e.ID == id && e.Applied > 0 {
			e.Applied--
		}
	}
}

// applied is a fault applied to one request, and which of the table's it is.
type applied struct {
	Fault
	id int
}

// slashed is pattern p in its other slash form: with a trailing slash, or without the one it has. The pattern's form
// is turned, not the path's, so that a pattern ending in a wildcard segment still needs that segment.
func slashed(p string) string {
	if trimmed, ok := strings.CutSuffix(p, "/"); ok && trimmed != "" && !strings.HasSuffix(trimmed, "/") {
		return trimmed
	}
	if strings.HasSuffix(p, "/") {
		return p
	}
	return p + "/"
}

// holds counts a connection the fault id holds, or no longer holds; a cleared fault counts nothing.
func (fs *Faults) holds(id, by int) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	for _, e := range fs.set {
		if e.ID == id {
			e.Holding += by
		}
	}
}

func matches(pattern, p string) bool {
	ok, _ := path.Match(pattern, p) // the pattern was checked when added
	return ok
}

// draw is the fault id's draw for its nth match, in [0, 1): keyed by the seed, so it is the same in every run.
func (fs *Faults) draw(id int, n uint64) float64 {
	return draw.Unit(fs.seed, "fault-draw", strconv.Itoa(id), strconv.FormatUint(n, 10))
}

// stale is tag with its opaque part replaced by one of the same length and character classes, derived from the seed,
// so a tag is always made stale the same way and never left as it was. What is no entity tag becomes a quoted one.
func (fs *Faults) stale(tag string) string {
	h := hmac.New(sha256.New, fs.seed)
	h.Write([]byte("stale-etag\x00" + tag))
	key := h.Sum(nil)
	weak, opaque := "", tag
	if strings.HasPrefix(opaque, "W/") {
		weak, opaque = "W/", opaque[2:]
	}
	if len(opaque) < 2 || opaque[0] != '"' || opaque[len(opaque)-1] != '"' || strings.Contains(opaque[1:len(opaque)-1], `"`) {
		return `"` + hex.EncodeToString(key[:8]) + `"`
	}
	orig := opaque[1 : len(opaque)-1]
	out := []byte(orig)
	changed, last := false, -1
	for i, c := range out {
		alphabet := classOf(c, orig)
		if alphabet == "" {
			continue
		}
		out[i] = alphabet[int(key[i%len(key)])%len(alphabet)]
		changed = changed || out[i] != c
		last = i
	}
	switch {
	case !changed && last >= 0:
		alphabet := classOf(orig[last], orig)
		out[last] = alphabet[(strings.IndexByte(alphabet, out[last])+1)%len(alphabet)]
	case !changed:
		out = append(out, '0')
	}
	return weak + `"` + string(out) + `"`
}

// classOf is the characters c may be replaced with in opaque: hex digits when the whole of opaque is lower or upper
// hex, else digits, lower or upper letters as c is one; "" for any other byte, which is kept.
func classOf(c byte, opaque string) string {
	const lowerHex, upperHex = "0123456789abcdef", "0123456789ABCDEF"
	switch {
	case strings.Trim(opaque, lowerHex) == "" && strings.IndexByte(lowerHex, c) >= 0:
		return lowerHex
	case strings.Trim(opaque, upperHex) == "" && strings.IndexByte(upperHex, c) >= 0:
		return upperHex
	case c >= '0' && c <= '9':
		return "0123456789"
	case c >= 'a' && c <= 'z':
		return "abcdefghijklmnopqrstuvwxyz"
	case c >= 'A' && c <= 'Z':
		return "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	}
	return ""
}

// Valid says whether f is a fault a table takes.
func Valid(f Fault) bool { return f.valid() }

// valid says whether f is one the listener can apply: each field in range, and only its own kind's set.
func (f Fault) valid() bool {
	if !(f.Probability > 0 && f.Probability <= 1) || f.Count < 0 || f.After < 0 || f.For < 0 ||
		!validMethod(f.Method) || !validPattern(f.Path) {
		return false
	}
	if f.Kind != Latency && f.Delay != 0 || f.Kind != Status && (f.Code != 0 || f.RetryAfter != "" || f.Body != "") ||
		f.Body != GivenBody && f.Given != nil || f.Kind != Truncate && f.Kind != Hang && f.Bytes != 0 {
		return false
	}
	switch f.Kind {
	case Latency:
		return f.Delay > 0 && f.Delay <= maxDelay
	case Status:
		if bodiless(f.Code) && f.Body != EmptyBody {
			return false
		}
		return f.Code >= 200 && f.Code <= 599 && validRetry(f.RetryAfter) &&
			(f.Body == ErrorBody || f.Body == EmptyBody || f.Body == GivenBody && f.Given != nil && len(f.Given) <= maxGiven)
	case Truncate:
		return f.Bytes >= 0 && f.Bytes <= maxBytes
	case Hang:
		return f.Bytes >= -1 && f.Bytes <= maxBytes
	case Reset, TLS, Expire, StaleETag:
		return true
	}
	return false
}

func bodiless(status int) bool {
	return status == http.StatusNoContent || status == http.StatusResetContent || status == http.StatusNotModified
}

func validMethod(m string) bool {
	if len(m) > 16 {
		return false
	}
	for i := range len(m) {
		if m[i] < 'A' || m[i] > 'Z' {
			return false
		}
	}
	return true
}

func validPattern(p string) bool {
	if p == "" {
		return true
	}
	if len(p) > maxPattern || p[0] != '/' {
		return false
	}
	for i := range len(p) {
		if p[i] <= ' ' || p[i] >= 0x7f {
			return false
		}
	}
	_, err := path.Match(p, "")
	return err == nil
}

// validRetry says whether v is a Retry-After value: none, whole seconds, or an HTTP-date.
func validRetry(v string) bool {
	if v == "" {
		return true
	}
	if _, err := strconv.ParseUint(v, 10, 32); err == nil {
		return true
	}
	_, err := http.ParseTime(v)
	return err == nil && len(v) <= 64
}

// override is the answer a Status fault gives in c's place for path.
func override(c Faultable, f Fault, p string) controller.Answer {
	a := c.Failure(p, f.Code)
	switch f.Body {
	case EmptyBody:
		a.Body = nil
		a.Header = slices.DeleteFunc(a.Header, func(h wire.Header) bool { return strings.EqualFold(h.Name, "Content-Type") })
	case GivenBody:
		a.Body = slices.Clone(f.Given)
	}
	a.Parts = nil
	if f.RetryAfter != "" {
		a.Header = append(a.Header, wire.Header{Name: "Retry-After", Value: f.RetryAfter})
	}
	return a
}

// staled is head with each ETag made stale.
func (fs *Faults) staled(head []wire.Header) []wire.Header {
	out := slices.Clone(head)
	for i, h := range out {
		if strings.EqualFold(h.Name, "ETag") {
			out[i] = wire.Header{Name: h.Name, Value: fs.stale(h.Value)}
		}
	}
	return out
}

// faulting is a listener's fault table and the controller its faults reach.
type faulting struct {
	fs *Faults
	c  Faultable
}

var (
	errFaulted   = errors.New("redfish: a fault ended the connection")
	errTruncated = errors.New("redfish: a truncated answer ended the connection")
)

// reset closes the socket so that the client is sent a reset.
func reset(raw net.Conn) error {
	if tc, ok := raw.(*net.TCPConn); ok {
		_ = tc.SetLinger(0)
	}
	raw.Close()
	return errFaulted
}

// Abort closes c so that its peer is sent a reset, as the death of the process that held it does.
func Abort(c net.Conn) { _ = reset(c) }

// tlsAlert is a fatal internal_error alert in the clear, which a client past its handshake cannot read as a record of
// the session.
var tlsAlert = []byte{21, 3, 3, 0, 2, 2, 80}

// broken sends what the client's TLS cannot read beneath the session, within the guard, and closes the socket.
func broken(raw net.Conn, guard time.Duration) error {
	_ = raw.SetWriteDeadline(time.Now().Add(guard))
	_, _ = raw.Write(tlsAlert)
	raw.Close()
	return errFaulted
}

// hold keeps the connection open for the fault id, answering nothing, until the client closes it or the listener
// closes it under the hold; what the client sends meanwhile is read and dropped.
func (fl *faulting) hold(conn *tls.Conn, id int) error {
	if err := conn.SetReadDeadline(time.Time{}); err != nil {
		return err
	}
	fl.fs.holds(id, 1)
	defer fl.fs.holds(id, -1)
	connHeld(conn.LocalAddr())
	_, _ = io.Copy(io.Discard, conn)
	return errFaulted
}

// delayed waits d on the node clock before a request is answered. It reports false when ctx ends or the client goes
// first; a client that sends its next request meanwhile is still there, and its request waits in br. Nothing is left
// reading once it returns.
func (fl *faulting) delayed(ctx context.Context, conn *tls.Conn, br *bufio.Reader, d time.Duration) bool {
	ctx, stop := watch(ctx, conn, br)
	t := fl.fs.clk.NewTimer(d)
	defer t.Stop()
	waited := false
	select {
	case <-t.C():
		waited = true
	case <-ctx.Done():
	}
	return stop() && waited
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// cut writes the head and at most n bytes of the body in parts, always short of the whole: a body of none, or one
// asked to be sent whole, is cut inside its head or one byte short.
func cut(w *bufio.Writer, head *wire.Response, parts [][]byte, n int) error {
	var h bytes.Buffer
	if err := wire.WriteHead(&h, head); err != nil {
		return err
	}
	total := 0
	for _, p := range parts {
		total += len(p)
	}
	if total == 0 {
		if _, err := w.Write(h.Bytes()[:h.Len()-2]); err != nil {
			return err
		}
		return w.Flush()
	}
	n = min(max(n, 0), total-1)
	if _, err := w.Write(h.Bytes()); err != nil {
		return err
	}
	for _, p := range parts {
		k := min(n, len(p))
		if _, err := w.Write(p[:k]); err != nil {
			return err
		}
		n -= k
	}
	return w.Flush()
}
