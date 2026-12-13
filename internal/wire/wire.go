// SPDX-License-Identifier: BSD-3-Clause

package wire

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

// ErrMalformed is what every refusal of a message's bytes is, so a listener can answer 400 rather
// than treat the connection as broken. A refusal names the rule the bytes broke and never quotes
// them: they may hold a credential.
var ErrMalformed = errors.New("wire: malformed message")

type malformedError struct{ what, rule string }

func (e *malformedError) Error() string { return "wire: malformed " + e.what + ": " + e.rule }

func (e *malformedError) Is(target error) bool { return target == ErrMalformed }

const (
	maxLine    = 64 << 10
	maxHead    = 1 << 20
	maxHeaders = 256
)

func malformed(format string, a ...any) error {
	return &malformedError{what: "message", rule: fmt.Sprintf(format, a...)}
}

// within names the kind of message a refusal was found in, request or response.
func within(what string, err error) error {
	var m *malformedError
	if errors.As(err, &m) {
		m.what = what
	}
	return err
}

// Header keeps a line as received: order by position, case, duplicates. Value is trimmed;
// Raw is the exact line without CRLF, and a writer sends Raw when it is set.
type Header struct {
	Name, Value string
	Raw         string
}

// Request is an HTTP/1.1 request as read off the wire.
type Request struct {
	Method, Target, Proto string // Target is the raw request-target: no decoding, no cleaning
	Headers               []Header
	// Length is the body length the head declares, which ReadRequest has already checked: none is zero, and a
	// Content-Length given twice agrees with itself.
	Length int64
	// Body streams the Content-Length body; drain it before the next ReadRequest.
	Body io.Reader
	// Timeout, when above zero, holds this exchange in place of Client.Timeout.
	Timeout time.Duration
	// Once sends the request at most once: Client.Do does not send it again on a new connection.
	Once bool
}

// Response is an HTTP/1.1 response to write byte for byte.
type Response struct {
	Status  int
	Reason  string
	Headers []Header
	Body    []byte
}

// ReadRequest returns io.EOF only at a clean end of stream. With ErrMalformed after the request
// line parsed, it also returns the request as far as it was read, so a listener can log it.
func ReadRequest(br *bufio.Reader) (*Request, error) {
	req, err := readRequest(br)
	return req, within("request", err)
}

func readRequest(br *bufio.Reader) (*Request, error) {
	line, err := readLine(br, true)
	if err != nil {
		return nil, err
	}
	req, err := parseRequestLine(line)
	if err != nil {
		return nil, err
	}
	req.Headers, err = readFields(br, maxHead-len(line), nil)
	if errors.Is(err, ErrMalformed) {
		return req, err
	}
	if err != nil {
		return nil, err
	}
	n, err := bodyLength(req.Headers)
	if err != nil {
		return req, err
	}
	req.Length = n
	req.Body = &bodyReader{br: br, left: n}
	return req, nil
}

// readFields reads header lines up to the blank line that ends them, appending to fields, which it
// returns as far as it got. budget is the head's bytes left.
func readFields(br *bufio.Reader, budget int, fields []Header) ([]Header, error) {
	for {
		line, err := readLine(br, false)
		if err != nil {
			return fields, err
		}
		if line == "" {
			return fields, nil
		}
		if budget -= len(line) + 2; budget < 0 || len(fields) == maxHeaders {
			return fields, malformed("head over %d bytes or %d headers", maxHead, maxHeaders)
		}
		h, err := parseHeader(line)
		if err != nil {
			return fields, err
		}
		fields = append(fields, h)
	}
}

// readLine reads one CRLF-terminated line. Only when first is set may the stream end cleanly,
// before the first byte.
func readLine(br *bufio.Reader, first bool) (string, error) {
	var buf []byte
	for {
		chunk, err := br.ReadSlice('\n')
		buf = append(buf, chunk...)
		if len(buf) > maxLine+2 {
			return "", malformed("line over %d bytes", maxLine)
		}
		switch err {
		case nil:
			if len(buf) < 2 || buf[len(buf)-2] != '\r' {
				return "", malformed("line ends in a bare LF")
			}
			line := buf[:len(buf)-2]
			if i := bytes.IndexFunc(line, isCtl); i >= 0 {
				return "", malformed("control byte at %d in a line of %d bytes", i, len(line))
			}
			return string(line), nil
		case bufio.ErrBufferFull:
		case io.EOF:
			if first && len(buf) == 0 {
				return "", io.EOF
			}
			return "", io.ErrUnexpectedEOF
		default:
			return "", err
		}
	}
}

// isCtl reports bytes no request line may carry. Tab is allowed (header values); obs-text is not
// refused, since devices send it and the proxy must forward it unchanged.
func isCtl(r rune) bool { return r < 0x20 && r != '\t' || r == 0x7f }

// Writable says whether a header is one a response writer writes as it is: a name that is a token, and a value that
// holds no control byte but tab.
func Writable(name, value string) bool {
	return isToken(name) && strings.IndexFunc(value, isCtl) < 0
}

// isToken is the RFC 9110 token rule for methods and field names.
func isToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0 {
			continue
		}
		return false
	}
	return true
}

func parseRequestLine(line string) (*Request, error) {
	parts := strings.Split(line, " ")
	if len(parts) != 3 || !isToken(parts[0]) || parts[1] == "" || strings.ContainsRune(parts[1], '\t') ||
		(parts[2] != "HTTP/1.1" && parts[2] != "HTTP/1.0") {
		return nil, malformed("request line of %d bytes is not METHOD TARGET HTTP/1.x", len(line))
	}
	return &Request{Method: parts[0], Target: parts[1], Proto: parts[2]}, nil
}

func parseHeader(line string) (Header, error) {
	name, value, ok := strings.Cut(line, ":")
	if !ok || !isToken(name) {
		return Header{}, malformed("header line of %d bytes is not a token name, a colon and a value", len(line))
	}
	return Header{Name: name, Value: strings.Trim(value, " \t"), Raw: line}, nil
}

// bodyLength reads the framing headers of a request, whose length is none when no Content-Length gives one. Chunked
// requests are refused rather than half understood, since misframing one desynchronises the connection.
func bodyLength(headers []Header) (int64, error) {
	if _, chunked := Get(headers, "Transfer-Encoding"); chunked {
		return 0, malformed("Transfer-Encoding requests are not supported")
	}
	n, err := contentLength(headers)
	return max(n, 0), err
}

func parseLength(s string) (int64, error) {
	n, err := strconv.ParseUint(s, 10, 63) // refuses signs, spaces, hex and overflow
	if err != nil {
		return 0, malformed("Content-Length of %d bytes is not a decimal length", len(s))
	}
	return int64(n), nil
}

type bodyReader struct {
	br   *bufio.Reader
	left int64
}

func (b *bodyReader) Read(p []byte) (int, error) {
	if b.left == 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > b.left {
		p = p[:b.left]
	}
	n, err := b.br.Read(p)
	b.left -= int64(n)
	if err == io.EOF && b.left > 0 {
		err = io.ErrUnexpectedEOF
	}
	return n, err
}

// WriteHead writes the status line and exactly the given headers, adding nothing, so a caller
// can stream the body. A line holding a control byte other than tab, or a header whose name is no token and that has
// no Raw line, is refused, writing nothing.
func WriteHead(w io.Writer, r *Response) error {
	b, err := head(r)
	if err != nil {
		return err
	}
	_, err = w.Write(b)
	return err
}

// WriteResponse is WriteHead followed by r.Body.
func WriteResponse(w io.Writer, r *Response) error {
	b, err := head(r)
	if err != nil {
		return err
	}
	_, err = w.Write(append(b, r.Body...))
	return err
}

func head(r *Response) ([]byte, error) {
	lines := []string{fmt.Sprintf("HTTP/1.1 %d %s", r.Status, r.Reason)}
	for i, h := range r.Headers {
		switch {
		case h.Raw != "":
			lines = append(lines, h.Raw)
		case !isToken(h.Name):
			return nil, fmt.Errorf("wire: response header %d has a name that is no token", i+1)
		default:
			lines = append(lines, h.Name+": "+h.Value)
		}
	}
	var b bytes.Buffer
	for n, line := range lines {
		if i := strings.IndexFunc(line, isCtl); i >= 0 {
			return nil, fmt.Errorf("wire: response line %d holds a control byte at %d", n+1, i)
		}
		b.WriteString(line + "\r\n")
	}
	b.WriteString("\r\n")
	return b.Bytes(), nil
}
