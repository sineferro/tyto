// SPDX-License-Identifier: BSD-3-Clause

package wire

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

type readOutcome struct {
	req                   *Request
	eof, malformed, short bool
	body, rest            []byte
	bodyErr               error
}

func readFrom(t *testing.T, data []byte, size int) readOutcome {
	br := bufio.NewReaderSize(bytes.NewReader(data), size)
	req, err := ReadRequest(br)
	o := readOutcome{req: req, eof: err == io.EOF,
		malformed: errors.Is(err, ErrMalformed), short: errors.Is(err, io.ErrUnexpectedEOF)}
	if err != nil && !o.eof && !o.malformed && !o.short {
		t.Fatalf("ReadRequest(%q): %v, which is neither ErrMalformed nor a cut-short stream", data, err)
	}
	if err == nil {
		o.body, o.bodyErr = io.ReadAll(req.Body)
		o.rest, _ = io.ReadAll(br)
		req.Body = nil
	}
	return o
}

func FuzzReadRequest(f *testing.F) {
	for _, in := range []string{
		"GET /redfish/v1 HTTP/1.1\r\nHost: bmc\r\nX-Dup: a\r\nx-dup:  b \t\r\n\r\n",
		"POST /s HTTP/1.0\r\ncontent-length: 3\r\nContent-Length: 3\r\n\r\nabcGET / HTTP/1.1\r\n\r\n",
		"POST /s HTTP/1.1\r\nContent-Length: 9\r\n\r\nabc",
		"POST /s HTTP/1.1\r\nContent-Length: 1\r\nContent-Length: 2\r\n\r\nab",
		"POST /s HTTP/1.1\r\nTransfer-Encoding: chunked\r\n\r\n0\r\n\r\n",
		"GET /x HTTP/1.1\r\nNo colon\r\n\r\n",
		"GET /x HTTP/2.0\r\n\r\n",
		"GET  /x HTTP/1.1\r\n\r\n",
		"GET /x HTTP/1.1\r\nHost: \xff\xfe\r\n\r\n",
		"GET /x HTTP/1.1\r\nHost",
		"0 0 HTTP/1.0\r\n\n",
		"",
		"GET /" + strings.Repeat("a", maxLine) + " HTTP/1.1\r\n\r\n",
		"GET /x HTTP/1.1\r\n" + strings.Repeat("X: y\r\n", maxHeaders+1) + "\r\n",
	} {
		f.Add([]byte(in))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		o := readFrom(t, data, 4096)
		if small := readFrom(t, data, 16); !reflect.DeepEqual(o, small) {
			t.Fatalf("a 16-byte buffer reads %+v, a 4 KiB one %+v", small, o)
		}
		if o.eof != (len(data) == 0) {
			t.Fatalf("io.EOF is %v for %q", o.eof, data)
		}
		if o.malformed && o.req == nil {
			if i := bytes.Index(data, []byte("\r\n")); i >= 0 {
				alone := slices.Concat(data[:i+2], []byte("\r\n"))
				if readFrom(t, alone, 4096).req != nil {
					t.Fatalf("refused %q with no request, though its request line %q reads", data, data[:i])
				}
			}
		}
		if o.eof || o.malformed || o.short {
			return
		}
		req := o.req
		head := req.Method + " " + req.Target + " " + req.Proto + "\r\n"
		if !token(req.Method) || req.Target == "" || strings.ContainsFunc(req.Target, control) ||
			strings.Contains(req.Target, " ") {
			t.Fatalf("request line %q", head)
		}
		if len(req.Headers) > maxHeaders {
			t.Fatalf("%d headers", len(req.Headers))
		}
		length := -1
		for _, h := range req.Headers {
			name, value, _ := strings.Cut(h.Raw, ":")
			if name != h.Name || !token(name) || strings.Trim(value, " \t") != h.Value ||
				strings.ContainsFunc(h.Raw, control) || len(h.Raw) > maxLine {
				t.Fatalf("header %+v", h)
			}
			switch {
			case strings.EqualFold(name, "Transfer-Encoding"):
				t.Fatalf("Transfer-Encoding accepted: %q", data)
			case strings.EqualFold(name, "Content-Length"):
				n, err := strconv.Atoi(h.Value)
				if err != nil || n < 0 || h.Value[0] == '+' || length >= 0 && n != length {
					t.Fatalf("Content-Length %q accepted after %d", h.Value, length)
				}
				length = n
			}
			head += h.Raw + "\r\n"
		}
		head += "\r\n"
		if len(head) > maxHead+4 { // the request line's CRLF and the blank line are not counted
			t.Fatalf("a %d-byte head accepted", len(head))
		}
		if !bytes.HasPrefix(data, []byte(head)) {
			t.Fatalf("head %q is not the input's %q", head, data)
		}
		after := data[len(head):]
		length = max(length, 0)
		if length > len(after) {
			if o.bodyErr != io.ErrUnexpectedEOF || !bytes.Equal(o.body, after) {
				t.Fatalf("a body cut short read %q, %v", o.body, o.bodyErr)
			}
			return
		}
		if o.bodyErr != nil || !bytes.Equal(o.body, after[:length]) || !bytes.Equal(o.rest, after[length:]) {
			t.Fatalf("body %q (%v) then %q; want %q then %q", o.body, o.bodyErr, o.rest, after[:length], after[length:])
		}
	})
}

func token(s string) bool {
	return s != "" && !strings.ContainsFunc(s, func(r rune) bool {
		return !strings.ContainsRune("!#$%&'*+-.^_`|~0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz", r)
	})
}

func control(r rune) bool { return r < 0x20 && r != '\t' || r == 0x7f }

func FuzzWriteResponse(f *testing.F) {
	f.Add(200, "OK", "Content-Type", "application/json", "", []byte(`{"a": 1}`))
	f.Add(304, "", "ETag", `"1"`, "etag:  \"1\" ", []byte{})
	f.Add(503, "Service Unavailable", "Retry-After", "120", "", []byte("\r\n\r\nHTTP/1.1 200 OK\r\n"))
	f.Add(200, "OK", "X", "a\x00b", "", []byte{})
	f.Add(200, "OK\r\nX: y", "X", "v", "", []byte{})
	f.Fuzz(func(t *testing.T, status int, reason, name, value, raw string, body []byte) {
		r := &Response{Status: status, Reason: reason, Body: body, Headers: []Header{
			{Name: name, Value: value, Raw: raw},
			{Name: "Content-Length", Value: strconv.Itoa(len(body))},
		}}
		line := raw
		if raw == "" {
			line = name + ": " + value
		}
		var whole, head bytes.Buffer
		errWhole, errHead := WriteResponse(&whole, r), WriteHead(&head, r)
		if strings.ContainsFunc(reason+line, control) || raw == "" && !isToken(name) {
			if errWhole == nil || errHead == nil || whole.Len()+head.Len() > 0 {
				t.Fatalf("a control byte or a name that is no token in %q or %q wrote %q (%v) and %q (%v)",
					reason, line, whole.Bytes(), errWhole, head.Bytes(), errHead)
			}
			return
		}
		if errWhole != nil || errHead != nil {
			t.Fatal(errWhole, errHead)
		}
		if !bytes.Equal(whole.Bytes(), append(head.Bytes(), body...)) {
			t.Fatalf("WriteResponse %q is not WriteHead %q then the body", whole.Bytes(), head.Bytes())
		}
		lines := []string{"HTTP/1.1 " + strconv.Itoa(status) + " " + reason, line, "Content-Length: " + strconv.Itoa(len(body)),
			""}
		rest := whole.String()
		for _, want := range lines {
			got, after, ok := strings.Cut(rest, "\r\n")
			if !ok || got != want {
				t.Fatalf("line %q, want %q, in %q", got, want, whole.String())
			}
			rest = after
		}
		if rest != string(body) {
			t.Fatalf("after the head %q, want the %d-byte body %q", rest, len(body), body)
		}
	})
}

type responseOutcome struct {
	resp, partial         *Response
	body, rest            []byte
	close                 bool
	eof, malformed, short bool
}

func readResponseFrom(t *testing.T, data []byte, size int, method string) responseOutcome {
	br := bufio.NewReaderSize(bytes.NewReader(data), size)
	in, err := readResponse(br, method)
	var partial *Response
	if err != nil && in != nil {
		if in.body != nil {
			t.Fatalf("readResponse(%q) failed with a body to read: %v", data, err)
		}
		partial = in.resp
	}
	var body []byte
	if err == nil {
		body, err = io.ReadAll(in.body)
	}
	o := responseOutcome{eof: err == io.EOF, malformed: errors.Is(err, ErrMalformed), short: errors.Is(err, io.ErrUnexpectedEOF)}
	if err != nil && !o.eof && !o.malformed && !o.short {
		t.Fatalf("readResponse(%q): %v, which is neither ErrMalformed nor a cut-short stream", data, err)
	}
	o.partial = partial
	if err == nil {
		o.resp, o.body, o.close = in.resp, body, in.close
		o.rest, _ = io.ReadAll(br)
	}
	return o
}

// cutLine splits the CRLF-terminated line at the start of data from what follows it.
func cutLine(data []byte) (string, []byte, bool) {
	line, after, ok := bytes.Cut(data, []byte("\r\n"))
	return string(line), after, ok
}

// counted counts the bytes read from it.
type counted struct {
	r io.Reader
	n int
}

func (c *counted) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

func FuzzReadResponse(f *testing.F) {
	for _, in := range []string{
		plainOK,
		"HTTP/1.1 200 OK\r\nAllow: GET\r\nallow: PATCH\r\nServer:\t y \r\nContent-Length: 4\r\n\r\n" +
			"\xff\x00\r\nHTTP/1.1 200 OK\r\n",
		"HTTP/1.1 404 Not Found Here\r\nContent-Length: 0\r\n\r\n" + plainOK,
		"HTTP/1.1 200 OK\r\nAllow: GET\r\n\r\nabc\r\n\r\nHTTP/1.1 200 OK\r\n",
		"HTTP/1.1 204 No Content\r\nContent-Length: 5\r\n\r\n" + plainOK,
		"HTTP/1.1 304 Not Modified\r\nContent-Length: 5\r\n\r\n",
		"HTTP/1.1 101 Switching\r\n\r\nrest",
		"HTTP/1.1 100 Continue\r\n\r\nHTTP/1.1 103 Early\r\nLink: </x>\r\n\r\n" + plainOK,
		strings.Repeat("HTTP/1.1 100 Continue\r\n\r\n", 9) + plainOK,
		"HTTP/1.0 200 OK\r\nConnection: keep-alive, x\r\nContent-Length: 2\r\n\r\n{}",
		"HTTP/1.1 200 OK\r\nConnection: x, close\r\nContent-Length: 2\r\n\r\n{}",
		"HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\nETag: \"x\"\r\n\r\n" +
			"4;name=value\r\n{\"a\"\r\nA\r\n:115292150\r\n2\r\n}\n\r\n0\r\nX-Checksum: 9\r\nx-checksum: 10\r\n\r\n" + plainOK,
		"HTTP/1.1 200 OK\r\ntransfer-encoding: chunked\r\nContent-Length: 3\r\n\r\n0\r\n\r\n",
		"HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n0\r\nX-A: 1\r\nbad line\r\n\r\n",
		"HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n" + strings.Repeat("X: y\r\n", maxHeaders-2) +
			"\r\n0\r\nX-A: 1\r\nX-B: 2\r\n\r\n",
		"HTTP/1.1 20 OK\r\nContent-Length: 0\r\n\r\n",
		"HTTP/2 200 OK\r\nContent-Length: 0\r\n\r\n",
		"HTTP/1.1 200 OK\r\nBad Name: x\r\nContent-Length: 0\r\n\r\n",
		"HTTP/1.1 200 OK\r\nX-A: a\x01b\r\nContent-Length: 0\r\n\r\n",
		"HTTP/1.1 200 OK\nContent-Length: 0\r\n\r\n",
		"HTTP/1.1 200 OK\r\nContent-Length: -1\r\n\r\n",
		"HTTP/1.1 200 OK\r\nContent-Length: 3\r\nContent-Length: 4\r\n\r\nabcd",
		"HTTP/1.1 200 OK\r\nContent-Length: 99999999999999999\r\n\r\nabc",
		"HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n7fffffff\r\nab",
		"HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n2\r\nabc\r\n0\r\n\r\n",
		"HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n-1\r\nab\r\n0\r\n\r\n",
		"HTTP/1.1 200 OK\r\nConnection: close\r\nTransfer-Encoding: chunked\r\n\r\n2\r\nab\r\n0\r\n\r\n",
		"HTTP/1.1 200 OK\r\n X-Folded: y\r\nX-N: a\x00b\r\nContent-Length: 0\r\n\r\n",
		"HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n3\r\nabc\r\n",
		"HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n1\r\na\r\n1\r\nb\r\n1\r\nc\r\n0\r\n\r\n",
		"HTTP/1.1 200 OK\r\nTransfer-Encoding: gzip\r\n\r\n\x1f\x8b",
		"HTTP/1.1 200 OK\r\nAllow",
		"HTTP/1.1 200 OK\r\n" + strings.Repeat("X: y\r\n", maxHeaders+1) + "\r\n",
		"HTTP/1.1 200 " + strings.Repeat("a", maxLine) + "\r\n\r\n",
		"HTTP/1.1 503 Service Unavailable\r\nContent-Length: 40\r\n\r\n" + plainOK,
		"",
	} {
		for _, max := range []uint16{0, 1, 2, 3, 1024} {
			f.Add([]byte(in), max, false)
			f.Add([]byte(in), max, true)
		}
	}
	f.Fuzz(func(t *testing.T, data []byte, max uint16, head bool) {
		method := "GET"
		if head {
			method = "HEAD"
		}
		o := readResponseFrom(t, data, 4096, method)
		if small := readResponseFrom(t, data, 16, method); !reflect.DeepEqual(o, small) {
			t.Fatalf("a 16-byte buffer reads %+v, a 4 KiB one %+v", small, o)
		}
		if o.eof != (len(data) == 0) {
			t.Fatalf("io.EOF is %v for %q", o.eof, data)
		}
		if p := o.partial; p != nil {
			after := string(data)
			for _, h := range p.Headers {
				i := strings.Index(after, "\r\n"+h.Raw+"\r\n")
				if i < 0 || p.Status < 100 || p.Status > 999 {
					t.Fatalf("the head %+v kept from %q is not as the stream gave it", p, data)
				}
				after = after[i+2+len(h.Raw):]
			}
		}
		if o.resp == nil {
			return
		}
		resp, after := o.resp, data
		var status string
		for interim := 0; ; interim++ {
			status, after, _ = cutLine(after)
			code, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(status, "HTTP/1.1 "), "HTTP/1.0 "), " ")
			if !strings.HasPrefix(code, "1") || len(code) != 3 {
				break
			}
			if interim == 8 {
				t.Fatalf("read past %d interim responses: %q", interim+1, data)
			}
			for {
				var line string
				line, after, _ = cutLine(after)
				if line == "" {
					break
				}
			}
		}
		code := strconv.Itoa(resp.Status)
		proto, rest, _ := strings.Cut(status, " ")
		if proto != "HTTP/1.0" && proto != "HTTP/1.1" || resp.Status < 200 || resp.Status > 999 ||
			rest != code+" "+resp.Reason && (resp.Reason != "" || rest != code) || strings.ContainsFunc(status, control) {
			t.Fatalf("status line %q read as %d %q", status, resp.Status, resp.Reason)
		}
		inHead, size := 0, len(status)
		var lengths, codings []string
		keepAlive, closeToken := false, false
		for {
			line, next, ok := cutLine(after)
			if !ok {
				t.Fatalf("accepted a head with no blank line: %q", data)
			}
			after = next
			if line == "" {
				break
			}
			if inHead == len(resp.Headers) || resp.Headers[inHead].Raw != line {
				t.Fatalf("headers %+v are not the head's lines in order, from %q", resp.Headers, line)
			}
			h := resp.Headers[inHead]
			name, value, _ := strings.Cut(line, ":")
			if name != h.Name || !token(name) || strings.Trim(value, " \t") != h.Value ||
				strings.ContainsFunc(line, control) || len(line) > maxLine {
				t.Fatalf("header %+v", h)
			}
			switch {
			case strings.EqualFold(name, "Transfer-Encoding"):
				codings = append(codings, h.Value)
			case strings.EqualFold(name, "Content-Length"):
				lengths = append(lengths, h.Value)
			case strings.EqualFold(name, "Connection"):
				for _, tok := range strings.Split(h.Value, ",") {
					tok = strings.Trim(tok, " \t")
					keepAlive = keepAlive || strings.EqualFold(tok, "keep-alive")
					closeToken = closeToken || strings.EqualFold(tok, "close")
				}
			}
			inHead++
			size += len(line) + 2
		}
		if inHead > maxHeaders || size > maxHead {
			t.Fatalf("a head of %d headers and %d bytes accepted", inHead, size)
		}
		trailers := resp.Headers[inHead:]
		bodyAt := len(data) - len(after)
		var body []byte
		var ends []int // the offset in data just past each body byte
		toEnd := false
		switch {
		case head || resp.Status == 204 || resp.Status == 304:
			body = []byte{}
		case len(codings) == 1 && strings.EqualFold(codings[0], "chunked"):
			body, after, trailers, ends = unchunk(t, data, after, trailers)
		case codings != nil:
			t.Fatalf("Transfer-Encoding %q accepted", codings)
		case lengths != nil:
			n, err := strconv.ParseUint(lengths[0], 10, 63)
			if err != nil || n > uint64(len(after)) || slices.ContainsFunc(lengths, func(v string) bool {
				m, err := strconv.ParseUint(v, 10, 63)
				return err != nil || m != n
			}) {
				t.Fatalf("Content-Length %q framed a body of the %d bytes left", lengths, len(after))
			}
			body, after = after[:n], after[n:]
		default:
			body, after, toEnd = after, nil, true
		}
		if ends == nil {
			for i := range body {
				ends = append(ends, bodyAt+i+1)
			}
		}
		if len(trailers) > 0 || !bytes.Equal(o.body, body) || !bytes.Equal(o.rest, after) {
			t.Fatalf("body %q, trailers %+v, then %q; want %q, then %q", o.body, trailers, o.rest, body, after)
		}
		framedTwice := codings != nil && lengths != nil
		if closes := proto == "HTTP/1.0" && !keepAlive || closeToken || toEnd || framedTwice; o.close != closes {
			t.Fatalf("close %v for %q, want %v", o.close, data, closes)
		}

		// Read under a cap of max bytes, the body yields its first max bytes, says whether there were more, and
		// reads at most one byte past the cap from the stream, besides what the buffer holds ahead.
		src := &counted{r: bytes.NewReader(data)}
		in, err := readResponse(bufio.NewReaderSize(src, 16), method)
		if err != nil {
			t.Fatalf("a second read of %q: %v", data, err)
		}
		c := &capped{r: in.body, left: int64(max)}
		kept, err := io.ReadAll(c)
		want := body[:min(len(body), int(max))]
		if err != nil || !bytes.Equal(kept, want) || c.over != (len(body) > int(max)) || c.err != nil {
			t.Fatalf("under a cap of %d: kept %q (%v), over %v, error %v; want %q, over %v", max, kept, err, c.over, c.err,
				want, len(body) > int(max))
		}
		need := len(data) - len(after)
		if len(body) > int(max) {
			need = ends[max]
		}
		if src.n > need+16 {
			t.Fatalf("under a cap of %d, read %d bytes of %q, want at most %d", max, src.n, data, need+16)
		}
	})
}

// unchunk decodes the chunked body at the start of after, matching its trailer lines against
// trailers; it returns the body, what follows it, the trailers no line matched, and the offset in
// data just past each body byte.
func unchunk(t *testing.T, data, after []byte, trailers []Header) ([]byte, []byte, []Header, []int) {
	t.Helper()
	body := []byte{}
	var ends []int
	for {
		line, next, ok := cutLine(after)
		sizeField, _, _ := strings.Cut(line, ";")
		n, err := strconv.ParseUint(strings.Trim(sizeField, " \t"), 16, 63)
		if !ok || err != nil || strings.ContainsFunc(line, control) {
			t.Fatalf("accepted the chunk size line %q in %q", line, data)
		}
		if n == 0 {
			after = next
			break
		}
		if uint64(len(next)) < n+2 || string(next[n:n+2]) != "\r\n" {
			t.Fatalf("accepted a chunk of %d bytes that does not end in CRLF, in %q", n, data)
		}
		at := len(data) - len(next)
		for i := range int(n) {
			ends = append(ends, at+i+1)
		}
		body = append(body, next[:n]...)
		after = next[n+2:]
	}
	for {
		line, next, ok := cutLine(after)
		if !ok {
			t.Fatalf("accepted trailers with no blank line: %q", data)
		}
		after = next
		if line == "" {
			return body, after, trailers, ends
		}
		if len(trailers) == 0 || trailers[0].Raw != line {
			t.Fatalf("trailer line %q, want the header %+v", line, trailers)
		}
		name, value, _ := strings.Cut(line, ":")
		if name != trailers[0].Name || !token(name) || strings.Trim(value, " \t") != trailers[0].Value {
			t.Fatalf("trailer %+v", trailers[0])
		}
		trailers = trailers[1:]
	}
}

func FuzzRequestRoundTrip(f *testing.F) {
	f.Add("POST", "/redfish/v1/SessionService/Sessions?x=%2F", "HTTP/1.1", "X-Dup", " 2\t", []byte(`{"UserName":"u"}`))
	f.Add("GET", "/redfish/v1/", "HTTP/1.0", "Host", "bmc", []byte{})
	f.Add("GET", "/redfish/v1/", "HTTP/1.1", "X-Auth-Token", "s\x01ecret", []byte{})
	f.Add("GET", "/redfish/v1/", "HTTP/1.1", "X-Auth-Token", "\U00028ae8\x03", []byte{})
	for _, bad := range [][5]string{
		{"GE T", "/x", "HTTP/1.1", "Host", "bmc"}, {"", "/x", "HTTP/1.1", "Host", "bmc"},
		{"GET", "", "HTTP/1.1", "Host", "bmc"}, {"GET", "/a b", "HTTP/1.1", "Host", "bmc"},
		{"GET", "/a\x7f", "HTTP/1.1", "Host", "bmc"}, {"GET", "/x", "HTTP/2.0", "Host", "bmc"},
		{"GET", "/x", "HTTP/1.1", "Ho st", "bmc"}, {"GET", "/x", "HTTP/1.1", "Host", "b\rmc"},
		{"GET", "/x", "HTTP/1.1", "X:Y", "v"},
		{"GET", "/x", "HTTP/1.1", "Transfer-Encoding", "chunked"}, {"GET", "/x", "HTTP/1.1", "content-length", "9"},
		{"GET", "/x", "HTTP/1.1", "X", strings.Repeat("v", maxLine)},
	} {
		f.Add(bad[0], bad[1], bad[2], bad[3], bad[4], []byte("ab"))
	}
	f.Fuzz(func(t *testing.T, method, target, proto, name, value string, body []byte) {
		length := strconv.Itoa(len(body))
		r := &Request{Method: method, Target: target, Proto: proto, Body: bytes.NewReader(body),
			Headers: []Header{{Name: name, Value: value}, {Name: "Content-Length", Value: length}}}
		b, err := encodeRequest(r)
		requestLine, headerLine := method+" "+target+" "+proto, name+": "+value
		valid := token(method) && target != "" && !strings.ContainsAny(target, " \t") && proto == "HTTP/1.1" && token(name) &&
			!strings.ContainsFunc(requestLine+headerLine, control)
		if !valid {
			if !errors.Is(err, ErrMalformed) || b != nil {
				t.Fatalf("encodeRequest(%q, %q) = %q, %v; want a refusal and nothing", requestLine, headerLine, b, err)
			}
			// The value's bytes, but for the control bytes that make it invalid, must not show in the refusal,
			// which may give their place.
			mask := []byte(value)
			for i, b := range mask {
				if !control(rune(b)) {
					mask[i] = 'v'
				}
			}
			masked := string(mask)
			r.Headers[0].Value, r.Body = masked, bytes.NewReader(body)
			if _, again := encodeRequest(r); again == nil || again.Error() != err.Error() {
				t.Fatalf("the refusal %q depends on the value %q: with %q it is %v", err, value, masked, again)
			}
			return
		}
		want := requestLine + "\r\n" + headerLine + "\r\nContent-Length: " + length + "\r\n\r\n" + string(body)
		if err != nil || string(b) != want {
			t.Fatalf("encodeRequest = %q, %v; want %q", b, err, want)
		}
		if strings.EqualFold(name, "Content-Length") || strings.EqualFold(name, "Transfer-Encoding") {
			return
		}
		o := readFrom(t, b, 4096)
		if len(requestLine) > maxLine || len(headerLine) > maxLine {
			if !o.malformed {
				t.Fatalf("a line over %d bytes read back as %+v", maxLine, o)
			}
			return
		}
		wantReq := &Request{Method: method, Target: target, Proto: proto, Headers: []Header{
			{Name: name, Value: strings.Trim(value, " \t"), Raw: headerLine},
			{Name: "Content-Length", Value: length, Raw: "Content-Length: " + length},
		}, Length: int64(len(body))}
		if !reflect.DeepEqual(o.req, wantReq) || o.bodyErr != nil || !bytes.Equal(o.body, body) || len(o.rest) != 0 {
			t.Fatalf("read back %+v with body %q (%v) then %q; want %+v with body %q", o.req, o.body, o.bodyErr, o.rest,
				wantReq, body)
		}
	})
}
