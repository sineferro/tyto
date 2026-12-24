// SPDX-License-Identifier: BSD-3-Clause

package capture

import (
	"bufio"
	"bytes"
	"cmp"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sineferro/tyto/internal/credential"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/transport"
	"github.com/sineferro/tyto/internal/wire"
)

var errRefused = errors.New("refused by policy")

// errCoding is a body in a content coding the run cannot read, none of which is written, or one that stops
// decoding, of which what decoded before the fault is written, scrubbed.
var errCoding = errors.New("a content coding not read")

// errRedacted is a request a resume never sends: its target, read back from a body as written, holds a redaction,
// and so names no path on the BMC.
var errRedacted = errors.New("its target holds a redaction")

// cancelled are the words of a request the run's own stop cut.
const cancelled = "cancelled"

var errEventStream = errors.New("event stream")

type call struct {
	method, target, from string
	phase                capdir.Phase
	body                 []byte
	creds                bool          // carries the session's token, or Basic auth
	bare                 bool          // a GET sent without credentials, as the root was in step 1
	exempt               bool          // the caps do not hold it back
	keep                 bool          // the run reads the body, so it is kept in memory as well
	links                bool          // the crawl reads links from the body, so it is kept when it can give some
	probe                bool          // sent once, through the probe transport
	once                 bool          // never sent again on a new connection: a resend may make a second session
	timeout              time.Duration // in place of --timeout, when above zero
	alive                bool          // a re-login answers it, so it is not sent again after one
	witness              bool          // asks whether the credentials are still taken, so a 401 is its answer
	unpaced              bool          // the recovery wait before it stands in for its pacing
	stale                bool          // a DELETE of an earlier run's session, which counts toward nothing
	probeID              capdir.ProbeID
	extra                []wire.Header
}

// reply is what a request got: the head when one was read whole, its Body the bytes kept, or else
// the head as far as it came; whether the request went out and any byte of an answer arrived; and
// what ended the exchange early, if anything.
type reply struct {
	resp, partial  *wire.Response
	sent, answered bool
	written        bool // the request was written whole on the connection that last carried it
	err            error
	seq            int           // the request's line; 0 when none was written
	file           *capdir.Body  // the body's file, when one was written
	fields         []wire.Header // the head's fields, whole or cut short, without the trailers
}

// capped is the stop, if any, that keeps the next request from being sent.
func (s *state) capped(ctx context.Context) *stop {
	switch {
	case s.writeErr != nil:
		return s.writeErr
	case ctx.Err() != nil:
		return stopped(capdir.StopSignal)
	case s.sent >= s.r.Limits.MaxRequests:
		return stopped(capdir.StopMaxRequests)
	case s.remaining() <= 0:
		return stopped(capdir.StopMaxRuntime)
	}
	return nil
}

// do sends c, streaming the body to its file, and records it. It returns the stop when the run must
// end, and otherwise the reply, whatever its status.
func (s *state) do(ctx context.Context, c call) (reply, *stop) {
	s.flush()
	if s.redacted(c.target) {
		return reply{err: errRedacted}, nil
	}
	if !c.exempt {
		if st := s.capped(ctx); st != nil {
			return reply{}, st
		}
	}
	if st := s.pace(ctx, c); st != nil {
		return reply{err: ctx.Err()}, st
	}
	if c.probe {
		_ = s.tc.Wire.Close() // a stale keep-alive must not lose a probe, which is never sent twice
		if st := s.aboutToProbe(c.probeID); st != nil {
			return reply{}, st
		}
	}
	method, target := hook(c.method, c.target)
	req := &wire.Request{Method: method, Target: target, Proto: "HTTP/1.1", Headers: headerHook(method, target, s.headers(c)),
		Timeout: c.timeout, Once: c.once}
	if c.body != nil {
		req.Body = bytes.NewReader(c.body)
	}
	s.seq++
	seq := s.seq
	s.lastSend = s.r.Clock.Now()
	var kept bytes.Buffer
	var file *capdir.Body
	var werr error
	var skew *capdir.Skew
	var head [][2]string     // the head a held request's body file is written with
	var fields []wire.Header // the head's fields as it came, before any trailer
	var coding string        // the content coding the body is decoded from
	var dec *decoded
	var codingErr error // why the body was not read whole: a coding the run cannot read, or decoded past the cap
	var over error      // the body was read whole, but its scrub ran past the cap
	var cut error       // why the body ended uncleanly, as the scrub was told
	send := s.tc.Do
	if c.probe {
		send = s.tc.Probe
	}
	resp, ex, err := send(ctx, req, func(resp *wire.Response, body io.Reader) error {
		if s.c.Skew == nil {
			skew = s.skewOf(resp, seq)
		}
		if s.writeErr != nil {
			return nil // no line can be written now, so no body file either
		}
		fields = slices.Clone(resp.Headers) // the head's alone: the trailers join resp's headers as the body ends
		if c.method == "POST" && c.phase == "session" {
			// The token a login issues is scrubbed from its own answer on: from the body that follows this head.
			s.learn(fields)
		}
		stream := mediaType(resp) == "text/event-stream"
		// The scrub reads a body decoded, so it never rewrites a compressed stream; one it cannot decode is
		// never written, nor read.
		var readable bool
		if coding, readable = contentCoding(resp.Headers); !readable && !stream {
			codingErr = errCoding
			_, werr = io.Copy(io.Discard, body)
			return werr
		}
		raw := body
		body = &ending{r: body, clean: func() bool { return wire.CleanEnd(raw) }}
		if coding != "" && !stream {
			dec = decodedOf(coding, body, s.r.Limits.MaxBody)
			body = dec
		}
		switch {
		case stream:
			body = http.NoBody
		case c.keep || s.holding || c.links && mayLink(resp):
			body = io.TeeReader(body, &kept)
		}
		if s.holding {
			head = transport.Record(resp.Headers)
			_, werr = io.Copy(io.Discard, &ended{r: body, cut: &cut})
		} else {
			var past bool
			if file, past, werr = s.bodyFile(seq, transport.Record(resp.Headers), body, &cut, coding != ""); file != nil {
				file.Coding = coding
			}
			if past {
				over = wire.ErrBodyOver
			}
		}
		if werr == nil && stream {
			return errEventStream
		}
		return werr
	})
	end := s.r.Clock.Now()
	s.finished(end)
	if file != nil {
		killHook("body", seq)
	}
	if werr != nil {
		s.refusedWrite(werr)
	}
	var refused *exit.Error
	if errors.As(err, &refused) && refused.Kind == exit.Policy {
		err = errRefused
	}
	if e, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		err = s.untrusted(e)
	}
	if dec != nil {
		codingErr = cmp.Or(codingErr, dec.err)
	}
	if err == nil {
		err = cmp.Or(codingErr, over)
	}
	if resp != nil {
		resp.Body = withoutBOM(kept.Bytes())
	}
	if fields == nil && ex.Head != nil {
		fields = ex.Head.Headers // a head cut short has no trailer
		if c.method == "POST" && c.phase == "session" {
			s.learn(fields)
		}
	}
	rep := reply{resp: resp, partial: ex.Head, sent: ex.Sent, answered: ex.Answered, written: ex.Written, err: err,
		seq: seq, file: file, fields: fields}
	line := func() {
		s.record(c, seq, req, rep, ex, file)
		if skew != nil && s.writeErr == nil && s.c.Skew == nil {
			s.c.Skew = skew // its line was written, the first with a date
		}
	}
	if s.holding {
		s.held = append(s.held, func() (*capdir.Body, bool) {
			var shorter bool
			if head != nil && !s.unheld {
				var none error
				held := io.MultiReader(bytes.NewReader(kept.Bytes()), &failing{cut})
				var past bool
				file, past, werr = s.bodyFile(seq, head, held, &none, coding != "")
				if shorter = past && rep.err == nil; shorter {
					rep.err = wire.ErrBodyOver // the run went on from the body as read; the line tells of the file
				}
				switch {
				case werr != nil:
					s.refusedWrite(werr)
				case file != nil:
					file.Coding = coding
					killHook("body", seq)
				}
			}
			line()
			return file, shorter
		})
	} else {
		line()
	}
	var st *stop
	switch {
	case err == errRefused:
		st = stopped(capdir.StopPolicy)
	case errors.Is(err, errPin), errors.Is(err, errUntrusted):
		st = stopped(capdir.StopPin)
	case err != nil && ctx.Err() != nil:
		st = stopped(capdir.StopSignal)
	}
	return rep, st
}

// skewOf is the clock skew resp gives, nil unless its first Date is an HTTP date: that date less the clock
// as the head is read.
func (s *state) skewOf(resp *wire.Response, seq int) *capdir.Skew {
	v, _ := wire.Get(resp.Headers, "Date")
	rest := strings.TrimLeft(v, letters)
	name := v[:len(v)-len(rest)]
	for _, f := range dateForms {
		// Parse also takes a fraction of a second and a day name in any case, which no form writes, so the date
		// must be as the form writes it; its day name need not be the date's.
		if date, err := time.Parse(f.layout, v); err == nil && strings.TrimLeft(date.Format(f.layout), letters) == rest &&
			dayName(name, f.long) {
			return &capdir.Skew{MS: date.Sub(s.r.Clock.Now()).Milliseconds(), Seq: seq}
		}
	}
	return nil
}

const letters = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

// dateForms are RFC 9110's three forms of an HTTP date, and whether each writes the day's whole name. GMT
// is written as text: a zone parsed as one would be written back in the local zone's name.
var dateForms = []struct {
	layout string
	long   bool
}{{http.TimeFormat, false}, {"Monday, 02-Jan-06 15:04:05 GMT", true}, {time.ANSIC, false}}

// dayName says whether name is a day's name as a form writes it: whole, or its first three letters.
func dayName(name string, long bool) bool {
	for d := range time.Weekday(7) {
		if n := d.String(); long && name == n || !long && name == n[:3] {
			return true
		}
	}
	return false
}

func (s *state) headers(c call) []wire.Header {
	h := []wire.Header{{Name: "Host", Value: s.r.Target.Host}}
	switch {
	case !c.creds:
	case s.r.Auth.Basic:
		cred := base64.StdEncoding.EncodeToString([]byte(s.r.Auth.User + ":" + s.r.Auth.Password))
		h = append(h, wire.Header{Name: "Authorization", Value: "Basic " + cred})
	default:
		h = append(h, wire.Header{Name: "X-Auth-Token", Value: s.token})
	}
	h = append(h, c.extra...)
	if c.body != nil {
		h = append(h, wire.Header{Name: "Content-Type", Value: "application/json"},
			wire.Header{Name: "Content-Length", Value: strconv.Itoa(len(c.body))})
	}
	return h
}

// record writes the request's line. A failure is held as a stop for the next request, so the reply in
// hand is still used.
func (s *state) record(c call, seq int, req *wire.Request, rep reply, ex wire.Exchange, file *capdir.Body) {
	if s.writeErr != nil {
		return
	}
	r := capdir.Request{Seq: seq, Phase: c.phase, Method: req.Method, URL: s.scrub.String(req.Target),
		From: s.scrub.String(c.from), ReqHeaders: s.recorded(req.Headers), Reused: ex.Reused,
		Resent: ex.Resent, Timing: capdir.Timing{
			DNS: millis(s.dns), Connect: millis(ex.Timing.Connect), TLS: millis(ex.Timing.TLS),
			TTFB: millis(ex.Timing.FirstByte), Total: millis(ex.Timing.Total),
		}}
	s.dns = 0
	if rep.err != nil {
		r.Error = describe(rep.err, s.r.Limits.MaxBody)
	}
	if resp := rep.resp; resp != nil {
		headers := resp.Headers
		if file != nil && file.Coding != "" {
			// The body is written decoded, so its head names no coding; the body's record keeps it.
			headers = slices.DeleteFunc(slices.Clone(headers), func(h wire.Header) bool {
				return strings.EqualFold(h.Name, "Content-Encoding")
			})
		}
		r.Status, r.Body, r.RespHeaders = resp.Status, file, s.recorded(headers)
		r.Reason, r.RawReason = capdir.EscapeValue(s.scrub.String(resp.Reason))
		for i, h := range r.RespHeaders {
			if v, raw := capdir.EscapeValue(h[1]); raw {
				r.RespHeaders[i][1] = v
				r.RawHeaders = append(r.RawHeaders, i)
			}
		}
	}
	if err := s.w.Add(r); err != nil {
		s.refusedWrite(err)
		return
	}
	s.lastLine, s.pending = seq, true
	r.URL = req.Target // what the line means for the run is read from the path as sent
	s.taken(&r, c.stale)
	killHook("line", seq)
}

// recorded is headers as a line records them, with the run's secrets scrubbed from each name and value before
// transport.Record redacts the credentials, so no redaction it writes is scrubbed again. A credential's value is
// redacted whole, and is not scrubbed first: its length is the value's own.
func (s *state) recorded(headers []wire.Header) [][2]string {
	raw := slices.Clone(headers)
	for _, h := range raw {
		s.scrub.RecallValue(h.Value) // an earlier run's token, met whole, is a secret in every header
	}
	for i, h := range raw {
		if !credential.Header(h.Name, nil) {
			raw[i].Value = s.scrub.String(h.Value)
		}
	}
	out := transport.Record(raw)
	for i := range out {
		out[i][0] = s.scrub.String(out[i][0])
	}
	return out
}

// aboutToProbe records in the journal the probe about to be sent, before it is: each attempt, so the
// line of one that never went out stays listed.
func (s *state) aboutToProbe(id capdir.ProbeID) *stop {
	if s.writeErr != nil {
		return s.writeErr
	}
	s.j.Probes = append(s.j.Probes, capdir.SentProbe{ID: id})
	s.pending = false
	if s.w.Journal(s.journal()) != nil {
		s.writeFailed()
		return s.writeErr
	}
	killHook("probe", s.lastLine)
	return nil
}

// told are the errors the run's decisions tell apart, by the fixed words a line carries for each, which
// a resume reads back. Any other error is a failure the decisions take alike.
var told = []struct {
	words string
	err   error
}{{errRefused.Error(), errRefused}, {errEventStream.Error(), errEventStream}, {"pin", errPin},
	{"untrusted", errUntrusted},
	{"timeout", wire.ErrTimeout}, {errCoding.Error(), errCoding}, {errRedacted.Error(), errRedacted}}

func bodyOver(maxBody int64) string { return fmt.Sprintf("body over %d bytes", maxBody) }

// errorOf is the error a line's words describe, which describe gives back as they are.
func errorOf(words string, maxBody int64) error {
	for _, t := range told {
		if t.words == words {
			return t.err
		}
	}
	switch {
	case words == "":
		return nil
	case words == bodyOver(maxBody):
		return wire.ErrBodyOver
	case strings.HasPrefix(words, "wire: malformed "): // as wire words each malformed answer
		return &recorded{words, wire.ErrMalformed}
	}
	return &recorded{words: words}
}

type recorded struct {
	words string
	is    error
}

func (r *recorded) Error() string { return r.words }
func (r *recorded) Unwrap() error { return r.is }

// describe is err in the fixed words a line or a report carries: a library's own words can quote
// what the BMC sent, its certificate included.
func describe(err error, maxBody int64) string {
	if r, ok := errors.AsType[*recorded](err); ok {
		return r.words
	}
	for _, t := range told {
		if errors.Is(err, t.err) {
			return t.words
		}
	}
	switch {
	case errors.Is(err, wire.ErrBodyOver):
		return bodyOver(maxBody)
	case errors.Is(err, wire.ErrMalformed):
		return err.Error() // the rule the bytes broke, never the bytes
	case errors.Is(err, wire.ErrHandshake):
		return "tls handshake failed"
	case errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.EPIPE):
		return "reset"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "refused"
	case errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, io.EOF):
		return "EOF"
	case errors.Is(err, context.Canceled):
		return cancelled
	}
	return "connection failed"
}

// commit writes the requests do held, in order, and holds no more: their body files and lines, the journal
// after each but the last, as though each had been written as it came. It returns the first one's body file, if any,
// and whether that file holds less than the body the run read whole.
func (s *state) commit() (*capdir.Body, bool) {
	held := s.held
	s.held, s.holding = nil, false
	var first *capdir.Body
	var shorter bool
	for i, write := range held {
		if i > 0 {
			s.flush()
		}
		if file, cut := write(); i == 0 {
			first, shorter = file, cut
		}
	}
	if s.tookHeld != "" {
		s.took(s.tookHeld)
		s.tookHeld = ""
	}
	return first, shorter
}

// writeFailed holds the output's failure as the run's stop: a partial capture once the run has logged
// in, and an internal error before.
func (s *state) writeFailed() {
	kind := exit.Internal
	if s.loggedIn {
		kind = capdir.StopWriteError.Exit()
	}
	s.writeErr = &stop{capdir.StopWriteError, kind}
}

// refusedWrite holds err, a line or a body the output refused, as the run's stop. A bound of the format, which a
// resume would meet again, ends the capture saying which; any other failure is the output's.
func (s *state) refusedWrite(err error) {
	switch {
	case errors.Is(err, capdir.ErrFull):
		s.writeErr = stopped(capdir.StopMaxLog)
	case errors.Is(err, capdir.ErrBodies):
		s.writeErr = stopped(capdir.StopMaxBodies)
	case errors.Is(err, capdir.ErrLong), errors.Is(err, capdir.ErrHeader):
		s.writeErr = stopped(capdir.StopMaxLine)
	default:
		s.writeFailed()
	}
}

func millis(d time.Duration) int { return int(d / time.Millisecond) }

// get sends c as a GET with the session's credentials, unless bare, and sends it again after a failure,
// backed off, while it has retries left and has not timed out twice. It returns the last reply, which is a
// failure's when the retries ran out, and with a stop the last whose line was written.
func (s *state) get(ctx context.Context, c call) (reply, *stop) {
	c.method, c.creds = "GET", !c.bare
	if s.redacted(c.target) {
		return reply{err: errRedacted}, nil // not the BMC's failure: nothing is sent, so nothing to back off from
	}
	timeouts := 0
	var last reply
	for left := s.r.Limits.Retries; ; left-- {
		rep, st := s.attempt(ctx, c)
		if rep.seq != 0 {
			last = rep
		}
		if st != nil {
			return last, st
		}
		if !failure(rep) {
			if s.settle(rep) {
				return rep, s.recover(ctx, rep)
			}
			return rep, nil
		}
		if rep.written && errors.Is(rep.err, wire.ErrTimeout) {
			timeouts++
		}
		if st := s.recover(ctx, rep); st != nil {
			return rep, st
		}
		if left <= 0 || timeouts >= 2 {
			return rep, nil
		}
	}
}

// attempt sends c once, logging in again on a 401 to credentials as the window allows. A 401 the session outlives, or
// that comes again straight after a login the BMC took, is the resource's own answer; one that goes with a 401 to what
// the run has read before ends it, as does one under Basic auth before anything was read. With a stop it returns the
// last reply sent.
func (s *state) attempt(ctx context.Context, c call) (reply, *stop) {
	rep, st := s.do(ctx, c)
	if st != nil || !c.creds || c.witness || rep.resp == nil {
		return rep, st
	}
	if rep.resp.Status != http.StatusUnauthorized {
		if s.witness == "" && rep.err == nil && rep.resp.Status/100 == 2 {
			s.witness = c.target
		}
		return rep, nil
	}
	stands := false
	if s.r.Auth.Basic || s.inWindow() || s.refusing && s.witness != "" {
		if stands, st = s.stands(ctx, c.target); st != nil {
			return rep, st
		}
	}
	if !stands {
		if s.r.Auth.Basic || s.inWindow() {
			return rep, stopped(capdir.StopAuth)
		}
		if st := s.relogin(ctx); st != nil {
			return rep, st
		}
		if c.alive {
			return reply{}, nil
		}
		again, st := s.do(ctx, c)
		switch {
		case st != nil && again.seq == 0:
			return rep, st
		case st != nil:
			return again, st
		case again.resp == nil || again.resp.Status != http.StatusUnauthorized:
			return again, nil
		}
		rep = again
		if stands, st = s.stands(ctx, c.target); st != nil {
			return rep, st
		}
		if !stands {
			return rep, stopped(capdir.StopAuth)
		}
	}
	s.refusing = true
	if s.r.Log != nil {
		s.r.Log.Warn("a resource was refused with a 401, and the run goes on without it", "url", s.scrub.String(c.target),
			"seq", rep.seq)
	}
	return rep, nil
}

// stands says whether the BMC still takes the run's credentials, a 401 to target aside: it asks again for the first
// resource it read with them, once. With none read yet nothing says it does not, but for Basic auth, whose first
// request is its login.
func (s *state) stands(ctx context.Context, target string) (bool, *stop) {
	switch s.witness {
	case "":
		return !s.r.Auth.Basic, nil
	case target:
		return false, nil
	}
	rep, st := s.get(ctx, call{phase: capdir.PhaseHealth, target: s.witness, witness: true})
	return rep.resp == nil || rep.resp.Status != http.StatusUnauthorized, st
}

// inWindow reports whether the last re-login is too recent for another.
func (s *state) inWindow() bool {
	return !s.reloginAt.IsZero() && s.r.Clock.Now().Sub(s.reloginAt) < s.r.Limits.ReloginWindow
}

// learn makes the scrub replace the token a login's head issues, from the line the login writes on, and keeps its
// digests for the journal, so a resume knows it too. A token holding the password has none kept: its digests would
// check a guess at the password.
func (s *state) learn(fields []wire.Header) {
	token, _ := wire.Get(fields, "X-Auth-Token")
	if token == "" {
		return
	}
	s.scrub.Add(token)
	if s.pw.String(token) != token || !tokenLength(token) {
		return // a policy stop, whose digests would test a guess at the password, or bound nothing
	}
	var ds []capdir.Digest
	for _, d := range s.key.Digests(token) {
		ds = append(ds, stored(d))
	}
	s.issued = append(s.issued, ds)
	for len(s.issued) > capdir.MaxSecrets || lengths(s.issued) > capdir.MaxLengths {
		s.issued, s.issuedOut = s.issued[1:], s.issuedOut+1
	}
}

// lengths is how many lengths the digests of tokens hold among them.
func lengths(tokens [][]capdir.Digest) int {
	seen := map[int]bool{}
	for _, ds := range tokens {
		for _, d := range ds {
			seen[d.Len] = true
		}
	}
	return len(seen)
}

// redacted says whether a resume must not request target: it holds a redaction, read back from a body as written.
func (s *state) redacted(target string) bool {
	return s.prior != nil && credential.Holds(target)
}

// contentCoding is a response's one content coding, gzip or deflate, empty for none; false for one the run cannot
// decode, or for more than one.
func contentCoding(headers []wire.Header) (string, bool) {
	var all []string
	for _, h := range headers {
		if !strings.EqualFold(h.Name, "Content-Encoding") {
			continue
		}
		for c := range strings.SplitSeq(h.Value, ",") {
			if c = strings.ToLower(strings.TrimSpace(c)); c != "" && c != "identity" {
				all = append(all, c)
			}
		}
	}
	switch {
	case len(all) == 0:
		return "", true
	case len(all) == 1 && (all[0] == "gzip" || all[0] == "x-gzip"):
		return "gzip", true
	case len(all) == 1 && all[0] == "deflate":
		return "deflate", true
	}
	return "", false
}

// Decoded is body as a capture writes it from an answer with head, and the content coding it was decoded from: gzip or
// deflate, decoded whole to no more than limit bytes. A body that is not so decoded, being of no bytes, of no coding or
// of one a capture does not read, or not decoding whole within limit, is as it came, its coding none.
func Decoded(head []wire.Header, body []byte, limit int64) (string, []byte) {
	coding, ok := contentCoding(head)
	if !ok || coding == "" || len(body) == 0 {
		return "", body
	}
	plain, err := io.ReadAll(decodedOf(coding, bytes.NewReader(body), limit))
	if err != nil {
		return "", body
	}
	return coding, plain
}

// decoded is a body read decoded from its coding, as far as it decodes and to no more than a bound: at bytes that
// do not decode, or past the bound, it ends, and err says why.
type decoded struct {
	r    io.Reader
	src  io.Reader // the body as sent
	left int64
	err  error
}

// decodedOf is body decoded from coding, gzip or deflate, which a server sends zlib-wrapped or raw.
func decodedOf(coding string, body io.Reader, limit int64) *decoded {
	br := bufio.NewReader(body)
	d := &decoded{src: br, left: limit}
	var err error
	switch h, _ := br.Peek(2); {
	case len(h) == 0:
		d.r = br // no bytes on the wire are an empty body, whatever its coding says
	case coding == "gzip":
		d.r, err = gzip.NewReader(br)
	case len(h) == 2 && h[0]&0x0f == 8 && (uint16(h[0])<<8|uint16(h[1]))%31 == 0:
		d.r, err = zlib.NewReader(br)
	default:
		d.r = flate.NewReader(br)
	}
	if err != nil {
		d.r, d.err = nil, errCoding
	}
	return d
}

func (d *decoded) Read(p []byte) (int, error) {
	if d.err != nil {
		return 0, d.err
	}
	if len(p) == 0 {
		return 0, nil
	}
	n, err := d.r.Read(p[:min(int64(len(p)), d.left+1)])
	if int64(n) > d.left {
		n, d.err = int(d.left), wire.ErrBodyOver
	}
	d.left -= int64(n)
	switch {
	case d.err != nil:
		return n, nil // the fault is told at the next read, once these bytes are taken
	case err != nil && err != io.EOF:
		d.err = errCoding
		return n, nil
	case err == io.EOF:
		// A deflate stream ends before the body does, and a body not read to its end costs the connection. What its
		// reading meets there is the exchange's to tell.
		_, _ = io.Copy(io.Discard, d.src)
	}
	return n, err
}

// bodyFile writes request seq's body, scrubbed and kept to --max-body, and when the scrub recalled a form in it, reads
// the file again in its place, so the form is replaced before where it was met too; each writing is kept to the cap,
// and it says whether either dropped bytes. Its reading ends at the first error but io.EOF, kept in cut; a coded body
// that ended so before any byte decoded has no file.
func (s *state) bodyFile(seq int, head [][2]string, body io.Reader, cut *error, coded bool) (*capdir.Body, bool, error) {
	scrubbed := s.scrub.Reader(body)
	kept := &keptTo{r: scrubbed, left: s.r.Limits.MaxBody}
	file, err := s.w.Body(seq, head, &ended{r: kept, cut: cut, none: coded})
	switch {
	case errors.Is(err, errNothing):
		return nil, false, nil
	case err != nil || !credential.Recalled(scrubbed):
		return file, kept.over, err
	}
	killHook("again", seq)
	again := s.scrub.Again
	if kept.over {
		again = s.scrub.AgainCut // a form the cut ran through is not whole in the file, and Again would keep its start
	}
	rekept := &keptTo{left: s.r.Limits.MaxBody}
	file, err = s.w.Rescrub(seq, func(r io.Reader) io.Reader {
		rekept.r = again(r)
		return rekept
	})
	return file, kept.over || rekept.over, err
}

// keptTo is r kept to left bytes, the most a body file holds, which a redaction longer than what it replaces can
// pass though the body read did not. Past them it reads r to its end, so the scrub and the connection see the whole
// body, and over says bytes were dropped.
type keptTo struct {
	r    io.Reader
	left int64
	over bool
}

func (k *keptTo) Read(p []byte) (int, error) {
	if k.left == 0 {
		n, err := io.Copy(io.Discard, k.r)
		k.over = k.over || n > 0
		return 0, cmp.Or(err, io.EOF)
	}
	n, err := k.r.Read(p[:min(int64(len(p)), k.left)])
	k.left -= int64(n)
	return n, err
}

// ending is a body that tells the scrub when it ended uncleanly, cut short or past the cap, as a read error.
type ending struct {
	r     io.Reader
	clean func() bool
}

func (e *ending) Read(p []byte) (int, error) {
	n, err := e.r.Read(p)
	if err == io.EOF && !e.clean() {
		err = errUnclean
	}
	return n, err
}

// errUnclean is a body that did not end at its own end; the exchange's error says how.
var errUnclean = errors.New("a body ended uncleanly")

// ended is r ending at its first error other than io.EOF, kept in cut, so a body file keeps what came before an
// unclean end: unless none, when nothing came, so no file is written.
type ended struct {
	r    io.Reader
	cut  *error
	none bool
	n    int64
}

// errNothing is a decoded body that ended uncleanly before any byte: it has no file.
var errNothing = errors.New("nothing decoded")

func (e *ended) Read(p []byte) (int, error) {
	n, err := e.r.Read(p)
	e.n += int64(n)
	if err == nil || err == io.EOF {
		return n, err
	}
	*e.cut = err
	if e.none && e.n == 0 {
		return 0, errNothing
	}
	return n, io.EOF
}

// failing is a reader that fails with err, or ends when err is nil.
type failing struct{ err error }

func (f *failing) Read([]byte) (int, error) { return 0, cmp.Or(f.err, io.EOF) }
