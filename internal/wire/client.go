// SPDX-License-Identifier: BSD-3-Clause

package wire

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sineferro/tyto/clock"
)

var (
	// ErrTimeout is returned when an exchange outlasts the client's Timeout on its clock.
	ErrTimeout = errors.New("wire: exchange timed out")
	// ErrBodyOver is returned when a body holds more than the client's MaxBody bytes.
	ErrBodyOver = errors.New("wire: body over the cap")
	// ErrHandshake wraps the failure of a TLS handshake.
	ErrHandshake = errors.New("wire: TLS handshake failed")
)

// maxInterim is how many interim (1xx) responses are read past before a final one.
const maxInterim = 8

// encodeRequest is r as sent: the request line, exactly the given headers (Raw when set), the blank
// line and the body if any, adding nothing. It refuses a method that is not a token, an empty
// target or one holding a space, a protocol other than HTTP/1.1, a raw line that is not a header
// line, and a line holding a control byte other than tab.
func encodeRequest(r *Request) ([]byte, error) {
	b, err := encodeHead(r)
	if err != nil || r.Body == nil {
		return b, within("request", err)
	}
	body := bytes.NewBuffer(b)
	if _, err = body.ReadFrom(r.Body); err != nil {
		return nil, err
	}
	return body.Bytes(), nil
}

func encodeHead(r *Request) ([]byte, error) {
	if !isToken(r.Method) || r.Target == "" || strings.ContainsAny(r.Target, " \t") || r.Proto != "HTTP/1.1" {
		return nil, malformed("request line is not METHOD TARGET HTTP/1.1")
	}
	lines := []string{r.Method + " " + r.Target + " " + r.Proto}
	for i, h := range r.Headers {
		line := h.Raw
		if line == "" {
			if !isToken(h.Name) {
				return nil, malformed("header %d has a name that is not a token", i+1)
			}
			line = h.Name + ": " + h.Value
		} else if _, err := parseHeader(line); err != nil {
			return nil, err
		}
		lines = append(lines, line)
	}
	var b bytes.Buffer
	for n, line := range lines {
		if i := strings.IndexFunc(line, isCtl); i >= 0 {
			return nil, malformed("line %d holds a control byte at %d", n+1, i)
		}
		b.WriteString(line + "\r\n")
	}
	b.WriteString("\r\n")
	return b.Bytes(), nil
}

// incoming is a response as read: its head, its body as framed, and whether the peer ends the
// connection after it.
type incoming struct {
	resp  *Response
	body  io.Reader
	close bool
	chunk *chunked
}

// readResponse reads one response's head, past up to maxInterim interim ones, keeping header order,
// case, duplicates and raw lines. Its body runs for Content-Length, or to the end of the stream
// without one; 204 and 304 and the answer to a HEAD have none. A chunked body is decoded, and its trailers join the headers
// once it is read to its end. A response it cannot read wraps ErrMalformed; a stream cut short is
// io.ErrUnexpectedEOF. When it fails after a status line, it returns that response's head as far as
// it was read, with no body; it returns nil only when the first line is no status line. No length the peer sends sizes
// memory.
func readResponse(br *bufio.Reader, method string) (*incoming, error) {
	in, _, err := readFinal(br, nil, method)
	return in, inResponse(err)
}

func inResponse(err error) error { return within("response", err) }

// readFinal is readResponse and, with raw, what RelayResponse reads: the interim heads as well, each head copied to raw
// once it is read whole and framed.
func readFinal(br *bufio.Reader, raw io.Writer, method string) (*incoming, []*Response, error) {
	var interim []*Response
	for n := 0; ; n++ {
		var none *incoming
		if n > 0 {
			none = &incoming{}
		}
		line, err := readLine(br, n == 0)
		if err != nil {
			return none, nil, err
		}
		resp, proto, err := parseStatusLine(line)
		if err != nil {
			return none, nil, err
		}
		in := &incoming{resp: resp}
		if resp.Headers, err = readFields(br, maxHead-len(line), nil); err != nil {
			return in, nil, err
		}
		if resp.Status >= 200 {
			framed, err := frame(br, resp, proto, method, raw)
			if err != nil {
				return in, nil, err
			}
			in = framed
		} else if n == maxInterim {
			return &incoming{}, nil, malformed("more than %d interim responses", maxInterim)
		}
		if raw != nil {
			if _, err := raw.Write(rawLines(resp.Headers, line)); err != nil {
				return in, nil, err
			}
		}
		if resp.Status >= 200 {
			return in, interim, nil
		}
		if raw != nil {
			interim = append(interim, resp)
		}
	}
}

// frame finds how resp's body is delimited, and when raw is set copies its wire bytes there as they are read;
// a chunked body's trailers are then kept apart from resp's headers.
func frame(br *bufio.Reader, resp *Response, proto, method string, raw io.Writer) (*incoming, error) {
	in := &incoming{resp: resp, close: Closes(proto, resp.Headers)}
	if _, length := Get(resp.Headers, "Content-Length"); length && len(Values(resp.Headers, "Transfer-Encoding")) > 0 {
		in.close = true // a body framed twice may end elsewhere for the peer, so nothing after it is read
	}
	if method == "HEAD" || resp.Status == 204 || resp.Status == 304 {
		in.body = bytes.NewReader(nil)
		return in, nil
	}
	codings := Values(resp.Headers, "Transfer-Encoding")
	n, err := contentLength(resp.Headers)
	switch {
	case len(codings) > 1 || len(codings) == 1 && !strings.EqualFold(codings[0], "chunked"):
		return nil, malformed("Transfer-Encoding other than chunked alone")
	case len(codings) == 1:
		in.chunk = &chunked{br: br, raw: raw}
		if raw == nil {
			in.chunk.resp = resp
		}
		in.body = in.chunk
		return in, nil
	case err != nil:
		return nil, err
	case n < 0:
		in.body, in.close = br, true
	default:
		in.body = &bodyReader{br: br, left: n}
	}
	if raw != nil {
		in.body = io.TeeReader(in.body, raw)
	}
	return in, nil
}

func parseStatusLine(line string) (*Response, string, error) {
	proto, rest, _ := strings.Cut(line, " ")
	code, reason, _ := strings.Cut(rest, " ")
	status, err := strconv.Atoi(code)
	if proto != "HTTP/1.1" && proto != "HTTP/1.0" || err != nil || len(code) != 3 || status < 100 {
		return nil, "", malformed("status line of %d bytes is not HTTP/1.x, three digits and a reason", len(line))
	}
	return &Response{Status: status, Reason: reason}, proto, nil
}

// Closes reports whether the peer ends the connection after a response of proto with headers:
// Connection: close in any token list, or HTTP/1.0 without keep-alive.
func Closes(proto string, headers []Header) bool {
	keepAlive := false
	for _, line := range Values(headers, "Connection") {
		for _, token := range strings.Split(line, ",") {
			switch token = strings.Trim(token, " \t"); {
			case strings.EqualFold(token, "close"):
				return true
			case strings.EqualFold(token, "keep-alive"):
				keepAlive = true
			}
		}
	}
	return proto == "HTTP/1.0" && !keepAlive
}

// contentLength is the one length the headers agree on, or -1 when there is none.
func contentLength(headers []Header) (int64, error) {
	n := int64(-1)
	for _, line := range Values(headers, "Content-Length") {
		v, err := parseLength(line)
		if err != nil {
			return 0, err
		}
		if n >= 0 && v != n {
			return 0, malformed("conflicting Content-Length headers")
		}
		n = v
	}
	return n, nil
}

// chunked decodes a chunked body as it is read, and appends the trailers to resp's headers at its
// end. Its first error, the end included, is its answer from then on.
type chunked struct {
	br       *bufio.Reader
	resp     *Response // when set, takes the trailers
	raw      io.Writer // when set, takes every byte read, framing included
	trailers []Header
	left     int64 // bytes of the current chunk not yet read
	inChunk  bool  // a chunk's data has begun, so its CRLF is still to come
	err      error
}

func (c *chunked) Read(p []byte) (int, error) {
	if c.err != nil {
		return 0, c.err
	}
	if c.left == 0 {
		if c.err = c.next(); c.err != nil {
			return 0, c.err
		}
	}
	if int64(len(p)) > c.left {
		p = p[:c.left]
	}
	n, err := c.br.Read(p)
	c.left -= int64(n)
	if err = c.emit(p[:n], unexpected(err)); err != nil {
		c.err = err
	}
	return n, c.err
}

// emit copies b to raw, and gives err, or the copy's own failure.
func (c *chunked) emit(b []byte, err error) error {
	if c.raw != nil && len(b) > 0 {
		if _, werr := c.raw.Write(b); werr != nil {
			return werr
		}
	}
	return err
}

// next ends the current chunk, if any, and reads the next one's size; at the last chunk it reads
// the trailers and is io.EOF.
func (c *chunked) next() error {
	if c.inChunk {
		var end [2]byte
		if _, err := io.ReadFull(c.br, end[:]); err != nil {
			return unexpected(err)
		}
		if string(end[:]) != "\r\n" {
			return inResponse(malformed("chunk longer than its size"))
		}
		if err := c.emit(end[:], nil); err != nil {
			return err
		}
	}
	line, err := readLine(c.br, false)
	if err != nil {
		return inResponse(err)
	}
	size, _, _ := strings.Cut(line, ";")
	n, err := strconv.ParseUint(strings.Trim(size, " \t"), 16, 63)
	if err != nil {
		return inResponse(malformed("chunk size line of %d bytes is not hex", len(line)))
	}
	if err := c.emit([]byte(line+"\r\n"), nil); err != nil {
		return err
	}
	if n > 0 {
		c.left, c.inChunk = int64(n), true
		return nil
	}
	// A client's trailers join its head under the head's count of fields, and those read before a bad one stay.
	if c.resp != nil {
		c.resp.Headers, err = readFields(c.br, maxHead, c.resp.Headers)
	} else {
		c.trailers, err = readFields(c.br, maxHead, nil)
	}
	if err != nil {
		return inResponse(err)
	}
	return c.emit(rawLines(c.trailers, ""), io.EOF)
}

// rawLines is the lines of hs as read, each ended with CRLF, then the blank line, after first.
func rawLines(hs []Header, first string) []byte {
	var b []byte
	if first != "" {
		b = append(b, first+"\r\n"...)
	}
	for _, h := range hs {
		b = append(b, h.Raw+"\r\n"...)
	}
	return append(b, "\r\n"...)
}

func unexpected(err error) error {
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}

// capped is a body cut at left bytes, which ends, too, at the body's own end or at a read error,
// so a sink sees only a clean end. done says the body ended within the cap, over that it held
// more, and err what failed.
type capped struct {
	r          io.Reader
	left       int64
	done, over bool
	err        error
}

func (c *capped) Read(p []byte) (int, error) {
	if c.done || c.over || c.err != nil {
		return 0, io.EOF
	}
	if c.left == 0 {
		var one [1]byte
		n, err := io.ReadFull(c.r, one[:])
		c.over = n == 1
		c.ended(err)
		return 0, io.EOF
	}
	if int64(len(p)) > c.left {
		p = p[:c.left]
	}
	n, err := c.r.Read(p)
	c.left -= int64(n)
	if err != nil {
		c.ended(err)
		return n, io.EOF
	}
	return n, nil
}

// CleanEnd says whether a body a sink was handed ended at its own end, not cut short, past the cap or at a read
// error, once the sink has read it to io.EOF. Any other reader ends clean.
func CleanEnd(body io.Reader) bool {
	c, ok := body.(*capped)
	return !ok || c.done
}

func (c *capped) ended(err error) {
	if err == io.EOF {
		c.done = true
	} else if err != nil {
		c.err = err
	}
}

// Timing is how long each step of one exchange took on the client's clock: opening the
// connection, the TLS handshake, from the request written to the first response byte, and the
// whole exchange. Connect and TLS are zero on a reused connection.
type Timing struct {
	Connect, TLS, FirstByte, Total time.Duration
}

// Exchange is how a response was obtained.
type Exchange struct {
	Timing Timing
	// Reused is whether the answer came over a connection an earlier exchange opened.
	Reused bool
	// Answered is whether any byte of an answer arrived.
	Answered bool
	// Sent is whether the request was written, in part or whole, and Resent whether it was written
	// again on a new connection after the reused one failed before any byte of an answer, or gave a first line that is
	// no status line.
	Sent, Resent bool
	// Written is whether the request was written whole on the connection that last carried it, so an
	// answer was awaited there: a replacement that never connected leaves it false.
	Written bool
	// Head is the answer's head as far as it was read when the exchange broke in it, once its status
	// line was read; nil otherwise, and whenever Do returns a response.
	Head *Response
}

// Client sends one request at a time over one connection, opened through Dial and reopened only
// when the peer closed it. It is not safe for concurrent use.
type Client struct {
	Addr    string // host:port, handed to Dial as given
	Dial    func(ctx context.Context, network, addr string) (net.Conn, error)
	TLS     *tls.Config // nil speaks plain HTTP
	Clock   clock.Clock
	Timeout time.Duration // per exchange, on Clock; the connection is closed when it passes
	MaxBody int64         // the most body bytes a sink is given

	conn net.Conn
	br   *bufio.Reader
}

// Do sends r, reads the response's head, and hands it to sink with a reader of its body that ends
// after MaxBody bytes. It returns the head whenever one was read whole, with the error that ended
// the exchange early: ErrBodyOver, the body cut short, or sink's own. The connection is kept only
// when the body was read to its end, nothing the peer sent after it is waiting, and the peer keeps
// it open. A request goes on a new connection when the peer has closed the kept one, or sent anything on it, since its last
// answer: bytes past an answer's end are no answer to the next request. A reused connection that fails before any byte of
// the answer arrives, or whose first line is no status line, as when such bytes come after that look, is replaced once and
// r sent again on the new one, unless r.Once; nothing else is sent twice. Cancelling ctx, or the timeout
// passing (c.Timeout, or r.Timeout from the write on when set), closes the connection and ends the exchange.
func (c *Client) Do(ctx context.Context, r *Request, sink func(*Response, io.Reader) error) (*Response, Exchange, error) {
	if err := ctx.Err(); err != nil {
		return nil, Exchange{}, err // a kept connection would take the request without a look at ctx
	}
	msg, err := encodeRequest(r)
	if err != nil {
		return nil, Exchange{}, err
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	start := c.Clock.Now()
	expire := func() { cancel(ErrTimeout) }
	timer := c.Clock.AfterFunc(c.Timeout, expire)
	defer func() { timer.Stop() }()
	// A request's own timeout runs from its write: the dial and handshake before it, a replacement's
	// included, keep the client's.
	rearm := func(d time.Duration) func() {
		return func() {
			if r.Timeout > 0 && timer.Stop() {
				timer = c.Clock.AfterFunc(d, expire)
			}
		}
	}
	var ex Exchange
	resp, keep, err := c.exchange(ctx, r.Method, msg, r.Once, rearm(r.Timeout), rearm(c.Timeout), sink, &ex)
	// An answer read once ctx ended is not taken: TLS tells the peer of the close before it closes, and the peer may
	// answer in between. One read whole first is taken, though ctx ends before Do returns.
	if cause := context.Cause(ctx); cause != nil {
		keep, err = false, cause
	}
	ex.Timing.Total = c.Clock.Now().Sub(start)
	if !keep {
		_ = c.Close()
	}
	return resp, ex, err
}

func (c *Client) exchange(ctx context.Context, method string, msg []byte, once bool, writing, redialling func(),
	sink func(*Response, io.Reader) error, ex *Exchange) (*Response, bool, error) {
	if c.conn != nil && !c.alive() {
		_ = c.Close()
	}
	in, err := c.send(ctx, method, msg, writing, ex)
	stray := in == nil && errors.Is(err, ErrMalformed)
	if err != nil && !once && ex.Reused && (!ex.Answered || stray) && ctx.Err() == nil {
		_ = c.Close()
		redialling()
		ex.Sent, ex.Answered, ex.Timing.FirstByte = false, false, 0
		in, err = c.send(ctx, method, msg, writing, ex)
		ex.Sent, ex.Resent = true, ex.Sent
	}
	if err != nil {
		if in != nil {
			ex.Head = in.resp
		}
		return nil, false, err
	}
	conn := c.conn
	defer context.AfterFunc(ctx, func() { _ = conn.Close() })()
	body := &capped{r: in.body, left: c.MaxBody}
	if err := sink(in.resp, body); err != nil {
		return in.resp, false, err
	}
	switch {
	case body.err != nil:
		return in.resp, false, body.err
	case body.over:
		return in.resp, false, ErrBodyOver
	}
	return in.resp, body.done && !in.close && c.br.Buffered() == 0, nil
}

// send writes msg, opening a connection when none is open, and reads the answer's head; writing is called
// as the write begins.
func (c *Client) send(ctx context.Context, method string, msg []byte, writing func(), ex *Exchange) (*incoming, error) {
	ex.Reused, ex.Written = c.conn != nil, false
	if !ex.Reused {
		if err := c.open(ctx, ex); err != nil {
			return nil, err
		}
	}
	conn := c.conn
	defer context.AfterFunc(ctx, func() { _ = conn.Close() })()
	ex.Sent = true
	writing()
	if _, err := conn.Write(msg); err != nil {
		return nil, err
	}
	ex.Written = true
	sent := c.Clock.Now()
	if _, err := c.br.Peek(1); err != nil {
		return nil, unexpected(err)
	}
	ex.Answered = true
	ex.Timing.FirstByte = c.Clock.Now().Sub(sent)
	return readResponse(c.br, method)
}

func (c *Client) open(ctx context.Context, ex *Exchange) error {
	t := c.Clock.Now()
	conn, err := c.Dial(ctx, "tcp", c.Addr)
	if err != nil {
		return err
	}
	ex.Timing.Connect = c.Clock.Now().Sub(t)
	if c.TLS != nil {
		t = c.Clock.Now()
		tc := tls.Client(conn, c.TLS)
		conn = tc
		if err := tc.HandshakeContext(ctx); err != nil {
			return errors.Join(fmt.Errorf("%w: %w", ErrHandshake, err), tc.NetConn().Close())
		}
		ex.Timing.TLS = c.Clock.Now().Sub(t)
	}
	c.conn, c.br = conn, bufio.NewReader(conn)
	return nil
}

// alive is whether the kept connection is open and quiet as far as a look that does not wait can tell. A peer
// that closed it while it sat idle left an end of stream, a reset or a TLS alert waiting, and one whose last
// answer ran past its length the rest of it; nothing else arrives unasked. A connection with no socket to
// look at counts as open.
func (c *Client) alive() bool {
	raw := c.conn
	if tc, ok := raw.(*tls.Conn); ok {
		// A record read off the socket with the last answer's waits in the TLS layer, where a read past its deadline
		// finds it, and nothing more.
		if tc.SetReadDeadline(time.Unix(1, 0)) != nil {
			return false
		}
		if _, err := c.br.Peek(1); !errors.Is(err, os.ErrDeadlineExceeded) || tc.SetReadDeadline(time.Time{}) != nil {
			return false
		}
		raw = tc.NetConn()
	}
	sc, ok := raw.(syscall.Conn)
	if !ok {
		return true
	}
	rc, err := sc.SyscallConn()
	if err != nil {
		return false
	}
	var peek error
	if err := rc.Control(func(fd uintptr) {
		_, _, peek = syscall.Recvfrom(int(fd), make([]byte, 1), syscall.MSG_PEEK|syscall.MSG_DONTWAIT)
	}); err != nil {
		return false
	}
	return errors.Is(peek, syscall.EAGAIN)
}

// Close closes the open connection, if any.
func (c *Client) Close() error {
	if c.conn == nil {
		return nil
	}
	err := c.conn.Close()
	c.conn, c.br = nil, nil
	return err
}
