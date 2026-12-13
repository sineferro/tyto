// SPDX-License-Identifier: BSD-3-Clause

package wire

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"
)

func readAll(t *testing.T, r *Request) string {
	t.Helper()
	if r.Body == nil {
		t.Fatal("Body is nil")
	}
	b, err := io.ReadAll(r.Body)
	if err != nil {
		t.Fatalf("reading body: %v", err)
	}
	return string(b)
}

func TestReadRequest(t *testing.T) {
	t.Run("keeps header order, case, duplicates and raw lines, and the raw body", func(t *testing.T) {
		raw := "POST /redfish/v1/SessionService/Sessions HTTP/1.1\r\n" +
			"Host: bmc\r\nX-Dup: 1\r\nx-dup: 2\r\nX-Pad:\t two  \r\nContent-Length: 5\r\n\r\n{ } \n"
		r, err := ReadRequest(bufio.NewReader(strings.NewReader(raw)))
		if err != nil {
			t.Fatal(err)
		}
		if r.Method != "POST" || r.Target != "/redfish/v1/SessionService/Sessions" || r.Proto != "HTTP/1.1" {
			t.Fatalf("request line = %q %q %q", r.Method, r.Target, r.Proto)
		}
		want := []Header{
			{Name: "Host", Value: "bmc", Raw: "Host: bmc"},
			{Name: "X-Dup", Value: "1", Raw: "X-Dup: 1"},
			{Name: "x-dup", Value: "2", Raw: "x-dup: 2"},
			{Name: "X-Pad", Value: "two", Raw: "X-Pad:\t two  "},
			{Name: "Content-Length", Value: "5", Raw: "Content-Length: 5"},
		}
		if !reflect.DeepEqual(r.Headers, want) {
			t.Fatalf("headers = %q, want %q", r.Headers, want)
		}
		if got := readAll(t, r); got != "{ } \n" {
			t.Fatalf("body = %q", got)
		}
	})

	t.Run("the target is kept raw", func(t *testing.T) {
		target := "/redfish/v1/Systems/../Chassis/%2F?$expand=.($levels=2)&x=%20"
		r, err := ReadRequest(bufio.NewReader(strings.NewReader("GET " + target + " HTTP/1.1\r\nHost: bmc\r\n\r\n")))
		if err != nil {
			t.Fatal(err)
		}
		if r.Target != target {
			t.Fatalf("target = %q, want %q", r.Target, target)
		}
	})

	t.Run("the body stops at Content-Length, so pipelined requests read in turn", func(t *testing.T) {
		raw := "POST /a HTTP/1.1\r\nContent-Length: 3\r\n\r\nabc" +
			"GET /b HTTP/1.1\r\nHost: bmc\r\n\r\n" +
			"PATCH /c HTTP/1.1\r\nContent-Length: 2\r\n\r\nxy"
		br := bufio.NewReader(strings.NewReader(raw))
		for _, w := range []struct{ method, target, body string }{
			{"POST", "/a", "abc"}, {"GET", "/b", ""}, {"PATCH", "/c", "xy"},
		} {
			r, err := ReadRequest(br)
			if err != nil {
				t.Fatalf("%s %s: %v", w.method, w.target, err)
			}
			if r.Method != w.method || r.Target != w.target {
				t.Fatalf("read %s %s, want %s %s", r.Method, r.Target, w.method, w.target)
			}
			if got := readAll(t, r); got != w.body {
				t.Fatalf("%s body = %q, want %q", w.target, got, w.body)
			}
		}
		if _, err := ReadRequest(br); err != io.EOF {
			t.Fatalf("ReadRequest at a clean end of stream = %v, want io.EOF", err)
		}
	})

	t.Run("the body streams: bytes are readable before the rest arrive", func(t *testing.T) {
		pr, pw := io.Pipe()
		t.Cleanup(func() { pr.Close(); pw.Close() })
		go io.WriteString(pw, "PUT /upload HTTP/1.1\r\nContent-Length: 6\r\n\r\nabc")
		// "def" follows only once "abc" was read, so a reader that buffers the body blocks forever.
		type result struct {
			r   *Request
			err error
		}
		got := make(chan result, 1)
		go func() {
			r, err := ReadRequest(bufio.NewReader(pr))
			if err == nil && r.Body != nil {
				buf := make([]byte, 3)
				if _, err = io.ReadFull(r.Body, buf); err == nil && string(buf) != "abc" {
					err = io.ErrUnexpectedEOF
				}
			}
			got <- result{r, err}
		}()
		var res result
		select {
		case res = <-got:
		case <-time.After(2 * time.Second):
			t.Fatal("ReadRequest or the first body bytes blocked until the whole body arrived")
		}
		if res.err != nil {
			t.Fatal(res.err)
		}
		go func() { io.WriteString(pw, "def"); pw.Close() }()
		if rest := readAll(t, res.r); rest != "def" {
			t.Fatalf("rest = %q", rest)
		}
	})

	t.Run("framing headers are recognised without case", func(t *testing.T) {
		for _, name := range []string{"content-length", "cOnTeNt-LeNgTh"} {
			raw := "POST /a HTTP/1.1\r\n" + name + ": 3\r\n\r\nabcGET /b HTTP/1.1\r\n\r\n"
			br := bufio.NewReader(strings.NewReader(raw))
			r, err := ReadRequest(br)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if got := readAll(t, r); got != "abc" {
				t.Fatalf("%s: body = %q, want abc", name, got)
			}
			next, err := ReadRequest(br)
			if err != nil || next.Target != "/b" {
				t.Fatalf("%s: next request = %+v, %v; want GET /b (no desync)", name, next, err)
			}
			if r.Headers[0].Name != name {
				t.Fatalf("%s: header name rewritten to %q", name, r.Headers[0].Name)
			}
		}
		for _, name := range []string{"TRANSFER-ENCODING"} {
			raw := "POST / HTTP/1.1\r\n" + name + ": chunked\r\n\r\n0\r\n\r\n"
			if _, err := ReadRequest(bufio.NewReader(strings.NewReader(raw))); err == nil {
				t.Errorf("%s: chunked request accepted", name)
			}
		}
	})

	t.Run("a partial request at end of stream is not io.EOF", func(t *testing.T) {
		for _, raw := range []string{"GET / HT", "GET / HTTP/1.1\r\nHost: bmc\r\n"} {
			_, err := ReadRequest(bufio.NewReader(strings.NewReader(raw)))
			// A dropped connection is not a malformed request: a listener must not answer it 400.
			if err == nil || err == io.EOF || errors.Is(err, ErrMalformed) {
				t.Errorf("ReadRequest(%q) = %v, want an I/O error, neither io.EOF nor ErrMalformed", raw, err)
			}
		}
	})

}

func TestRequestValidation(t *testing.T) {
	read := func(raw string, size int) error {
		_, err := ReadRequest(bufio.NewReaderSize(strings.NewReader(raw), size))
		return err
	}
	refused := map[string]string{
		"CR inside a header name":   "POST / HTTP/1.1\r\nContent-Length\r: 5\r\n\r\nhello",
		"bare CR in a value":        "GET / HTTP/1.1\r\nX: a\rb\r\n\r\n",
		"CR in the target":          "GET /a\rb HTTP/1.1\r\n\r\n",
		"separator in a method":     "GE(T / HTTP/1.1\r\n\r\n",
		"empty header name":         "GET / HTTP/1.1\r\n: a\r\n\r\n",
		"HTTP/2.0":                  "GET / HTTP/2.0\r\n\r\n",
		"line one byte over 64 KiB": "GET /" + strings.Repeat("a", 64<<10-13) + " HTTP/1.1\r\n\r\n",
		"257 headers":               "GET / HTTP/1.1\r\n" + strings.Repeat("a: x\r\n", 257) + "\r\n",
		"head over 1 MiB":           "GET / HTTP/1.1\r\n" + strings.Repeat("x: "+strings.Repeat("a", 59997)+"\r\n", 18) + "\r\n",
		"DEL in a value":            "GET / HTTP/1.1\r\nX: a\x7fb\r\n\r\n",
		"empty target":              "GET  HTTP/1.1\r\n\r\n",
		"no proto":                  "GET /\r\n\r\n",
		"header without colon":      "GET / HTTP/1.1\r\nHost bmc\r\n\r\n",
		"space before colon":        "GET / HTTP/1.1\r\nHost : bmc\r\n\r\n",
		"negative Content-Length":   "POST / HTTP/1.1\r\nContent-Length: -1\r\n\r\n",
		"conflicting lengths":       "POST / HTTP/1.1\r\nContent-Length: 1\r\nContent-Length: 2\r\n\r\nab",
		"signed Content-Length":     "POST / HTTP/1.1\r\nContent-Length: +3\r\n\r\nabc",
		"bare LF line ends":         "GET / HTTP/1.1\nHost: bmc\n\n",
		"not an HTTP proto":         "GET / FTP/1.0\r\n\r\n",
		"a tab in the target":       "GET /a\tb HTTP/1.1\r\n\r\n",
	}
	for name, raw := range refused {
		for _, size := range []int{4096, 1 << 20} { // the line cap must not depend on the buffer size
			if err := read(raw, size); !errors.Is(err, ErrMalformed) || !strings.Contains(err.Error(), "malformed request") {
				t.Errorf("%s (buffer %d): err = %v, want ErrMalformed naming the request", name, size, err)
			}
		}
	}
	accepted := map[string]string{
		"HTTP/1.0":                  "GET / HTTP/1.0\r\n\r\n",
		"token method":              "M-SEARCH * HTTP/1.1\r\n\r\n",
		"tab and obs-text in value": "GET / HTTP/1.1\r\nX: a\tb\xe9\r\n\r\n",
		"a 64 KiB line":             "GET /" + strings.Repeat("a", 64<<10-14) + " HTTP/1.1\r\n\r\n",
		"256 headers":               "GET / HTTP/1.1\r\n" + strings.Repeat("a: x\r\n", 256) + "\r\n",
		"a head just under 1 MiB":   "GET / HTTP/1.1\r\n" + strings.Repeat("x: "+strings.Repeat("a", 59997)+"\r\n", 17) + "\r\n",
		"every token character":     "!#$%&'*+-.^_`|~09azAZ / HTTP/1.1\r\n!#$%&'*+-.^_`|~09azAZ: v\r\n\r\n",
		"identical lengths":         "POST / HTTP/1.1\r\nContent-Length: 1\r\nContent-Length: 1\r\n\r\na",
	}
	for name, raw := range accepted {
		if err := read(raw, 4096); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	t.Run("a refused header line returns the request as far as it was read", func(t *testing.T) {
		for name, line := range map[string]string{
			"bare LF":      "\n",
			"control byte": "X: a\x00b\r\n",
			"too long":     "X: " + strings.Repeat("a", 64<<10) + "\r\n",
		} {
			r, err := ReadRequest(bufio.NewReader(strings.NewReader("GET /a HTTP/1.0\r\nHost: bmc\r\n" + line + "\r\n")))
			host := Header{Name: "Host", Value: "bmc", Raw: "Host: bmc"}
			want := &Request{Method: "GET", Target: "/a", Proto: "HTTP/1.0", Headers: []Header{host}}
			if !errors.Is(err, ErrMalformed) || !reflect.DeepEqual(r, want) {
				t.Errorf("%s: ReadRequest = %+v, %v; want %+v and ErrMalformed", name, r, err, want)
			}
		}
	})
	t.Run("a refused request line returns no request", func(t *testing.T) {
		r, err := ReadRequest(bufio.NewReader(strings.NewReader("GET /a\x00 HTTP/1.0\r\n\r\n")))
		if !errors.Is(err, ErrMalformed) || r != nil {
			t.Fatalf("ReadRequest = %+v, %v; want no request and ErrMalformed", r, err)
		}
	})
	t.Run("an I/O error is not ErrMalformed", func(t *testing.T) {
		boom := errors.New("connection reset")
		_, err := ReadRequest(bufio.NewReader(io.MultiReader(strings.NewReader("GET / HT"), errReader{boom})))
		if !errors.Is(err, boom) || errors.Is(err, ErrMalformed) {
			t.Fatalf("err = %v, want the I/O error and not ErrMalformed", err)
		}
	})
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

func TestWriteResponse(t *testing.T) {
	t.Run("writes exactly what it is given", func(t *testing.T) {
		var b bytes.Buffer
		err := WriteResponse(&b, &Response{
			Status: 503, Reason: "Service Unavailable",
			Headers: []Header{{Name: "Retry-After", Value: "120"}, {Name: "retry-after", Value: "60"}},
			Body:    []byte("busy"),
		})
		if err != nil {
			t.Fatal(err)
		}
		want := "HTTP/1.1 503 Service Unavailable\r\nRetry-After: 120\r\nretry-after: 60\r\n\r\nbusy"
		if b.String() != want {
			t.Fatalf("wrote %q, want %q", b.String(), want)
		}
	})
	t.Run("an empty reason and no headers add nothing", func(t *testing.T) {
		var b bytes.Buffer
		if err := WriteResponse(&b, &Response{Status: 204}); err != nil {
			t.Fatal(err)
		}
		if want := "HTTP/1.1 204 \r\n\r\n"; b.String() != want {
			t.Fatalf("wrote %q, want %q", b.String(), want)
		}
	})
	t.Run("a line holding a control byte, or a name that is no token, is refused, writing nothing", func(t *testing.T) {
		for name, r := range map[string]*Response{
			"CR in the reason":   {Status: 200, Reason: "O\rK"},
			"LF in a name":       {Status: 200, Reason: "OK", Headers: []Header{{Name: "X\nY", Value: "v"}}},
			"DEL in a raw line":  {Status: 200, Reason: "OK", Headers: []Header{{Name: "X", Value: "v", Raw: "X: \x7f"}}},
			"CRLF in a raw line": {Status: 200, Reason: "OK", Headers: []Header{{Raw: "X: a\r\nY: b"}}},
			// A name that is no token would frame the answer twice beside the real header.
			"a space after a name": {Status: 200, Reason: "OK",
				Headers: []Header{{Name: "Transfer-Encoding ", Value: "chunked"}}},
			"a tab after a name": {Status: 200, Reason: "OK", Headers: []Header{{Name: "Content-Length\t", Value: "4"}}},
			"an empty name":      {Status: 200, Reason: "OK", Headers: []Header{{Value: "v"}}},
		} {
			var head, whole bytes.Buffer
			if err := WriteHead(&head, r); err == nil || head.Len() > 0 {
				t.Errorf("%s: WriteHead wrote %q, %v; want an error and nothing written", name, head.String(), err)
			}
			if err := WriteResponse(&whole, r); err == nil || whole.Len() > 0 {
				t.Errorf("%s: WriteResponse wrote %q, %v; want an error and nothing written", name, whole.String(), err)
			}
		}
	})
	t.Run("tab and obs-text are written, and a raw line stands in for its name and value", func(t *testing.T) {
		var b bytes.Buffer
		err := WriteResponse(&b, &Response{Status: 200, Reason: "O\tK\xe9", Headers: []Header{
			{Name: "X", Value: "a\tb\xff"}, {Name: "Y\r\n", Value: "\x00", Raw: "Y: c"},
		}})
		if err != nil {
			t.Fatal(err)
		}
		if want := "HTTP/1.1 200 O\tK\xe9\r\nX: a\tb\xff\r\nY: c\r\n\r\n"; b.String() != want {
			t.Fatalf("wrote %q, want %q", b.String(), want)
		}
	})
	t.Run("WriteHead writes the head alone", func(t *testing.T) {
		var b bytes.Buffer
		err := WriteHead(&b,
			&Response{Status: 200, Reason: "OK", Headers: []Header{{Name: "Content-Length", Value: "4"}}, Body: []byte("skip")})
		if err != nil {
			t.Fatal(err)
		}
		if want := "HTTP/1.1 200 OK\r\nContent-Length: 4\r\n\r\n"; b.String() != want {
			t.Fatalf("wrote %q, want %q", b.String(), want)
		}
	})
}

func TestWritable(t *testing.T) {
	for _, c := range []struct {
		name, value string
		want        bool
	}{
		{"X-Note!", "a\tb\xe9", true}, {"ETag", "", true}, {"Transfer-Encoding ", "chunked", false}, {"", "v", false},
		{"X(Y)", "v", false}, {"X", "a\x01b", false}, {"X", "a\r\nY: b", false}, {"X", "a\x7f", false},
	} {
		if got := Writable(c.name, c.value); got != c.want {
			t.Errorf("Writable(%q, %q) = %v, want %v", c.name, c.value, got, c.want)
		}
	}
}
