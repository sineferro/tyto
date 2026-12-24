// SPDX-License-Identifier: BSD-3-Clause

package wire

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"os"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/tlscert"
	"github.com/sineferro/tyto/testing/testkit"
)

var epoch = time.Date(2026, 11, 23, 9, 0, 0, 0, time.UTC)

const failsafe = 5 * time.Second

func TestEncodeRequest(t *testing.T) {
	t.Run("writes the line, exactly the given headers, raw lines as given, and the body", func(t *testing.T) {
		b, err := encodeRequest(&Request{
			Method: "POST", Target: "/redfish/v1/SessionService/Sessions?x=%2F", Proto: "HTTP/1.1",
			Headers: []Header{
				{Name: "Host", Value: "bmc"},
				{Name: "x-dup", Value: "1"},
				{Name: "X-Dup", Value: "2"},
				{Name: "X-Raw", Value: "kept", Raw: "X-Raw:\t kept  "},
			},
			Body: strings.NewReader(`{"UserName":"u"}`),
		})
		want := "POST /redfish/v1/SessionService/Sessions?x=%2F HTTP/1.1\r\n" +
			"Host: bmc\r\nx-dup: 1\r\nX-Dup: 2\r\nX-Raw:\t kept  \r\n\r\n" + `{"UserName":"u"}`
		if err != nil || string(b) != want {
			t.Fatalf("encodeRequest = %v, \n%q\nwant\n%q", err, b, want)
		}
	})

	t.Run("a body that cannot be read is the error", func(t *testing.T) {
		boom := errors.New("boom")
		r := getOf("/redfish/v1/")
		r.Body = iotest.ErrReader(boom)
		if b, err := encodeRequest(r); !errors.Is(err, boom) || b != nil {
			t.Fatalf("encodeRequest = %q, %v; want nothing and the read error", b, err)
		}
	})

	t.Run("refuses what the reader would refuse, and HTTP/1.0, quoting none of it", func(t *testing.T) {
		const secret = "SECRET-9f2c"
		good := func() *Request {
			return &Request{Method: "GET", Target: "/redfish/v1/", Proto: "HTTP/1.1",
				Headers: []Header{{Name: "X-Auth-Token", Value: secret}}}
		}
		for name, edit := range map[string]func(*Request){
			"a method that is not a token":         func(r *Request) { r.Method = "GE T" },
			"an empty target":                      func(r *Request) { r.Target = "" },
			"a target holding a space":             func(r *Request) { r.Target = "/redfish/v1/a b" + secret },
			"a target holding DEL":                 func(r *Request) { r.Target = "/redfish/v1/a\x7f" + secret },
			"a target holding a tab":               func(r *Request) { r.Target = "/redfish/v1/a\t" + secret },
			"another protocol":                     func(r *Request) { r.Proto = "HTTP/2.0" },
			"HTTP/1.0":                             func(r *Request) { r.Proto = "HTTP/1.0" },
			"a header name not a token":            func(r *Request) { r.Headers[0].Name = "Ho st" },
			"a header value holding CR":            func(r *Request) { r.Headers[0].Value = secret + "\r" },
			"a raw line holding LF":                func(r *Request) { r.Headers[0].Raw = "X-Auth-Token: " + secret + "\n" },
			"a raw line with no colon":             func(r *Request) { r.Headers[0].Raw = "X-Auth-Token " + secret },
			"a raw line whose name is not a token": func(r *Request) { r.Headers[0].Raw = "X-Auth-Token : " + secret },
		} {
			t.Run(name, func(t *testing.T) {
				if _, err := encodeRequest(good()); err != nil {
					t.Fatalf("the request before the edit: %v", err)
				}
				r := good()
				edit(r)
				b, err := encodeRequest(r)
				if !errors.Is(err, ErrMalformed) || b != nil {
					t.Fatalf("encodeRequest = %q, %v; want nothing and ErrMalformed", b, err)
				}
				if strings.Contains(err.Error(), secret) || !strings.Contains(err.Error(), "request") {
					t.Fatalf("error %q quotes the request or does not name it", err)
				}
			})
		}
	})
}

// parseRaw reads one response from raw and its body to the end.
func parseRaw(raw string) (*Response, []byte, error) {
	in, err := readResponse(bufio.NewReader(strings.NewReader(raw)), "GET")
	if err != nil {
		return nil, nil, err
	}
	body, err := io.ReadAll(in.body)
	return in.resp, body, err
}

func TestReadResponse(t *testing.T) {
	t.Run("keeps header order, case, duplicates and raw lines, and the body's bytes", func(t *testing.T) {
		body := "{ \"Reading\" :1152921504606846977 }\r\n\xff\x00"
		raw := "HTTP/1.1 200 OK\r\nAllow: GET\r\nallow: PATCH\r\nETag: \"x\"\r\nServer:\t y \r\n" +
			"Content-Length: " + strconv.Itoa(len(body)) + "\r\n\r\n" + body
		r, got, err := parseRaw(raw)
		if err != nil {
			t.Fatal(err)
		}
		want := &Response{Status: 200, Reason: "OK", Headers: []Header{
			{Name: "Allow", Value: "GET", Raw: "Allow: GET"},
			{Name: "allow", Value: "PATCH", Raw: "allow: PATCH"},
			{Name: "ETag", Value: `"x"`, Raw: `ETag: "x"`},
			{Name: "Server", Value: "y", Raw: "Server:\t y "},
			{Name: "Content-Length", Value: strconv.Itoa(len(body)), Raw: "Content-Length: " + strconv.Itoa(len(body))},
		}}
		if !reflect.DeepEqual(r, want) || string(got) != body {
			t.Fatalf("response =\n%+v with body %q\nwant\n%+v with %q", r, got, want, body)
		}
	})

	t.Run("Content-Length frames each body, so responses read in turn", func(t *testing.T) {
		br := bufio.NewReader(strings.NewReader("HTTP/1.1 200 OK\r\nContent-Length: 3\r\n\r\nabc" +
			"HTTP/1.1 404 Not Found Here\r\nContent-Length: 0\r\n\r\n" +
			"HTTP/1.0 503 Service Unavailable\r\nContent-Length: 2\r\n\r\nxy"))
		for _, w := range []struct {
			status       int
			reason, body string
		}{{200, "OK", "abc"}, {404, "Not Found Here", ""}, {503, "Service Unavailable", "xy"}} {
			in, err := readResponse(br, "GET")
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(in.body)
			if err != nil || in.resp.Status != w.status || in.resp.Reason != w.reason || string(body) != w.body {
				t.Fatalf("readResponse = %+v with body %q, %v; want %d %q with body %q", in.resp, body, err, w.status,
					w.reason, w.body)
			}
		}
	})

	t.Run("without Content-Length the body runs to the end of the stream, which closes the connection", func(t *testing.T) {
		raw := "HTTP/1.1 200 OK\r\nAllow: GET\r\n\r\nabc\r\n\r\nHTTP/1.1 200 OK\r\n"
		in, err := readResponse(bufio.NewReader(strings.NewReader(raw)), "GET")
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(in.body)
		if err != nil || string(body) != "abc\r\n\r\nHTTP/1.1 200 OK\r\n" || !in.close {
			t.Fatalf("body %q, %v, close %v; want the rest of the stream as the body and the connection closed", body, err,
				in.close)
		}
	})

	t.Run("204 and 304 have no body, whatever Content-Length says", func(t *testing.T) {
		for _, status := range []string{"204 No Content", "304 Not Modified"} {
			br := bufio.NewReader(strings.NewReader("HTTP/1.1 " + status + "\r\nContent-Length: 5\r\n\r\n" +
				"HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok"))
			in, err := readResponse(br, "GET")
			if err != nil {
				t.Fatal(err)
			}
			if body, err := io.ReadAll(in.body); err != nil || len(body) != 0 {
				t.Fatalf("%s: body %q, %v; want none", status, body, err)
			}
			next, err := readResponse(br, "GET")
			if err != nil {
				t.Fatal(err)
			}
			if body, err := io.ReadAll(next.body); err != nil || string(body) != "ok" {
				t.Fatalf("%s: the next response's body %q, %v; want it read whole", status, body, err)
			}
		}
	})

	t.Run("reads past up to 8 interim responses, keeping none of them", func(t *testing.T) {
		interim := "HTTP/1.1 100 Continue\r\n\r\n" + "HTTP/1.1 103 Early Hints\r\nLink: </x>\r\n\r\n" +
			strings.Repeat("HTTP/1.1 102 Processing\r\n\r\n", 5) + "HTTP/1.1 101 Switching Protocols\r\nUpgrade: x\r\n\r\n"
		r, body, err := parseRaw(interim + plainOK)
		want := &Response{Status: 200, Reason: "OK", Headers: []Header{{Name: "Content-Length", Value: "2",
			Raw: "Content-Length: 2"}}}
		if err != nil || !reflect.DeepEqual(r, want) || string(body) != "{}" {
			t.Fatalf("readResponse = %+v with body %q, %v; want the final answer alone", r, body, err)
		}
		if _, _, err := parseRaw(interim + "HTTP/1.1 100 Continue\r\n\r\n" + plainOK); !errors.Is(err, ErrMalformed) {
			t.Fatalf("a ninth interim response: %v, want ErrMalformed", err)
		}
	})

	t.Run("says whether the peer closes the connection after the answer", func(t *testing.T) {
		for head, closes := range map[string]bool{
			"HTTP/1.1 200 OK":                                                false,
			"HTTP/1.1 200 OK\r\nConnection: close":                           true,
			"HTTP/1.1 200 OK\r\nConnection: Close":                           true,
			"HTTP/1.1 200 OK\r\nConnection: keep-alive, close":               true,
			"HTTP/1.1 200 OK\r\nconnection: x-trace,  CLOSE ":                true,
			"HTTP/1.1 200 OK\r\nConnection: x-trace\r\nConnection: close":    true,
			"HTTP/1.1 200 OK\r\nConnection: closed":                          false,
			"HTTP/1.1 200 OK\r\nX-Connection: close":                         false,
			"HTTP/1.0 200 OK":                                                true,
			"HTTP/1.0 200 OK\r\nConnection: keep-alive":                      false,
			"HTTP/1.0 200 OK\r\nConnection: Keep-Alive, x-trace":             false,
			"HTTP/1.0 200 OK\r\nConnection: keep-alive\r\nConnection: close": true,
			// A chunked body framed beside a Content-Length cannot be trusted to end where the next answer starts.
			"HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked": true,
		} {
			in, err := readResponse(bufio.NewReader(strings.NewReader(head+"\r\nContent-Length: 0\r\n\r\n")), "GET")
			if err != nil || in.close != closes {
				t.Errorf("%q: close %v (%v), want %v", head, in != nil && in.close, err, closes)
			}
		}
	})

	t.Run("decodes a chunked body, its trailers after the head's headers once the body is read", func(t *testing.T) {
		br := bufio.NewReader(strings.NewReader("HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\nETag: \"x\"\r\n\r\n" +
			"4;name=value\r\n{\"a\"\r\nA\r\n:115292150\r\n2\r\n}\n\r\n0\r\nX-Checksum: 9\r\nx-checksum: 10\r\n\r\n" +
			plainOK))
		in, err := readResponse(br, "GET")
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(in.body)
		if err != nil {
			t.Fatal(err)
		}
		want := &Response{Status: 200, Reason: "OK", Headers: []Header{
			{Name: "Transfer-Encoding", Value: "chunked", Raw: "Transfer-Encoding: chunked"},
			{Name: "ETag", Value: `"x"`, Raw: `ETag: "x"`},
			{Name: "X-Checksum", Value: "9", Raw: "X-Checksum: 9"},
			{Name: "x-checksum", Value: "10", Raw: "x-checksum: 10"},
		}}
		if !reflect.DeepEqual(in.resp, want) || string(body) != "{\"a\":115292150}\n" || in.close {
			t.Fatalf("response =\n%+v with body %q, close %v\nwant\n%+v", in.resp, body, in.close, want)
		}
		next, err := readResponse(br, "GET")
		if err != nil {
			t.Fatal(err)
		}
		if body, err := io.ReadAll(next.body); err != nil || string(body) != "{}" {
			t.Fatalf("the next response's body %q, %v; want it read whole", body, err)
		}
	})

	t.Run("a chunked body read past its end stays ended, and the stream after it is left", func(t *testing.T) {
		br := bufio.NewReader(strings.NewReader("HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n2\r\n{}\r\n0\r\n\r\n" +
			plainOK))
		in, err := readResponse(br, "GET")
		if err != nil {
			t.Fatal(err)
		}
		if body, err := io.ReadAll(in.body); err != nil || string(body) != "{}" {
			t.Fatalf("body %q, %v", body, err)
		}
		if n, err := in.body.Read(make([]byte, 8)); n != 0 || err != io.EOF {
			t.Fatalf("a read past the end = %d, %v; want 0, io.EOF", n, err)
		}
		next, err := readResponse(br, "GET")
		if err != nil || next.resp.Status != 200 {
			t.Fatalf("the next response = %+v, %v; want it whole", next, err)
		}
	})

	t.Run("a head and its trailers share one budget of fields", func(t *testing.T) {
		answer := func(headers, trailers int) string {
			var b strings.Builder
			b.WriteString("HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n")
			for i := 1; i < headers; i++ {
				fmt.Fprintf(&b, "X-H%d: v\r\n", i)
			}
			b.WriteString("\r\n2\r\n{}\r\n0\r\n")
			for i := range trailers {
				fmt.Fprintf(&b, "X-T%d: v\r\n", i)
			}
			return b.String() + "\r\n"
		}
		if r, _, err := parseRaw(answer(156, 100)); err != nil || len(r.Headers) != maxHeaders {
			t.Errorf("156 headers and 100 trailers: %v, want all %d kept", err, maxHeaders)
		}
		if _, _, err := parseRaw(answer(157, 100)); !errors.Is(err, ErrMalformed) {
			t.Errorf("157 headers and 100 trailers: %v, want ErrMalformed", err)
		}
	})

	t.Run("trailers read before a bad one are kept with the head", func(t *testing.T) {
		in, err := readResponse(bufio.NewReader(strings.NewReader("HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n"+
			"2\r\n{}\r\n0\r\nX-A: 1\r\nX-B: 2\r\nbad line\r\n\r\n")), "GET")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadAll(in.body); !errors.Is(err, ErrMalformed) {
			t.Fatalf("reading the body: %v, want ErrMalformed", err)
		}
		want := []Header{{Name: "Transfer-Encoding", Value: "chunked", Raw: "Transfer-Encoding: chunked"},
			{Name: "X-A", Value: "1", Raw: "X-A: 1"}, {Name: "X-B", Value: "2", Raw: "X-B: 2"}}
		if !reflect.DeepEqual(in.resp.Headers, want) {
			t.Errorf("headers %+v, want %+v", in.resp.Headers, want)
		}
	})

	t.Run("refuses a malformed response with ErrMalformed, naming the response and quoting none of it", func(t *testing.T) {
		const s = "SECRET-9f2c"
		const chunked = "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n"
		for name, raw := range map[string]string{
			"a four-digit status":              "HTTP/1.1 2000 " + s + "\r\nContent-Length: 0\r\n\r\n",
			"a status that is not digits":      "HTTP/1.1 abc " + s + "\r\nContent-Length: 0\r\n\r\n",
			"another protocol":                 "HTTP/2 200 " + s + "\r\nContent-Length: 0\r\n\r\n",
			"a header with no colon":           "HTTP/1.1 200 OK\r\nX-Auth-Token " + s + "\r\nContent-Length: 0\r\n\r\n",
			"a space before the colon":         "HTTP/1.1 200 OK\r\nX-Auth-Token : " + s + "\r\nContent-Length: 0\r\n\r\n",
			"a control byte in a value":        "HTTP/1.1 200 OK\r\nSet-Cookie: " + s + "\x01b\r\nContent-Length: 0\r\n\r\n",
			"a line ending in a bare LF":       "HTTP/1.1 200 OK\nX: " + s + "\r\n\r\n",
			"a negative Content-Length":        "HTTP/1.1 200 OK\r\nContent-Length: -1" + s + "\r\n\r\n",
			"conflicting Content-Lengths":      "HTTP/1.1 200 OK\r\nContent-Length: 3\r\nContent-Length: 4\r\n\r\nabcd",
			"an unsupported Transfer-Encoding": "HTTP/1.1 200 OK\r\nTransfer-Encoding: " + s + "\r\n\r\n",
			"two Transfer-Encodings":           chunked + "Transfer-Encoding: chunked\r\n\r\n0\r\n\r\n",
			"a chunk size that is not hex":     chunked + "\r\n" + s + "\r\nab\r\n0\r\n\r\n",
			"a chunk longer than its size":     chunked + "\r\n2\r\nab" + s + "\r\n0\r\n\r\n",
			"a chunk ending in CR alone":       "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n2\r\nab\rX0\r\n\r\n",
			"a trailer with no colon":          "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n0\r\nX " + s + "\r\n\r\n",
			"a line over 64 KiB":               "HTTP/1.1 200 " + s + strings.Repeat("a", maxLine) + "\r\n\r\n",
			"a chunk size past 63 bits":        chunked + "\r\n8000000000000000\r\nab\r\n0\r\n\r\n" + s,
		} {
			_, _, err := parseRaw(raw)
			if !errors.Is(err, ErrMalformed) {
				t.Errorf("%s: error %v, want ErrMalformed", name, err)
				continue
			}
			msg := err.Error()
			if strings.Contains(msg, s) || strings.Contains(msg, "\\x") || !strings.Contains(msg, "response") {
				t.Errorf("%s: error %q quotes the response or does not name it", name, msg)
			}
		}
	})

	t.Run("an answer that breaks after its status line keeps the head as far as it was read", func(t *testing.T) {
		token := Header{Name: "X-Auth-Token", Value: "t", Raw: "X-Auth-Token: t"}
		location := Header{Name: "Location", Value: "/s/1", Raw: "Location: /s/1"}
		for raw, want := range map[string]*Response{
			"HTTP/1.1 201 Created\r\nX-Auth-Token: t\r\nSet-Cookie : x\r\n\r\n": {Status: 201, Reason: "Created",
				Headers: []Header{token}},
			"HTTP/1.1 201 Created\r\nX-Auth-Token: t\r\nTransfer-Encoding: gzip\r\n\r\n": {Status: 201, Reason: "Created",
				Headers: []Header{token, {Name: "Transfer-Encoding", Value: "gzip", Raw: "Transfer-Encoding: gzip"}}},
			"HTTP/1.1 201 Created\r\nX-Auth-Token: t\r\nLocation: /s/1\r\n": {Status: 201, Reason: "Created",
				Headers: []Header{token, location}},
			"HTTP/1.1 201 Created\r\nX-Auth-Token: t\r\nLocation: /s": {Status: 201, Reason: "Created", Headers: []Header{token}},
			"HTTP/1.1 100 Continue\r\nX : y\r\n\r\n" + plainOK:        {Status: 100, Reason: "Continue"},
		} {
			in, err := readResponse(bufio.NewReader(strings.NewReader(raw)), "GET")
			if err == nil || in == nil || in.body != nil || !reflect.DeepEqual(in.resp, want) {
				t.Errorf("%q: readResponse = %+v, %v; want the head %+v, no body and the error", raw, in, err, want)
			}
		}
		for _, raw := range []string{"HTTP/1.1 2000 OK\r\n\r\n", "HTTP/1.1 20", ""} {
			if in, err := readResponse(bufio.NewReader(strings.NewReader(raw)), "GET"); in != nil || err == nil {
				t.Errorf("%q: readResponse = %+v, %v; want no head and the error", raw, in, err)
			}
		}
	})

	t.Run("a head of 1 MiB past its status line is read, and one byte more refused", func(t *testing.T) {
		status := "HTTP/1.1 200 " + strings.Repeat("r", maxLine-13)
		// fill is header lines whose bytes, each line's CRLF counted, come to n.
		fill := func(n int) string {
			var b strings.Builder
			line := func(i, cost int) {
				name := fmt.Sprintf("X-%03d: ", i)
				b.WriteString(name + strings.Repeat("v", cost-2-len(name)) + "\r\n")
			}
			const most = 1 << 15
			i := 0
			for ; n > 2*most; n -= most {
				line(i, most)
				i++
			}
			line(i, n/2)
			line(i+1, n-n/2)
			return b.String()
		}
		budget := maxHead - len(status)
		if _, _, err := parseRaw(status + "\r\n" + fill(budget) + "\r\n"); err != nil {
			t.Fatalf("a head at the budget: %v", err)
		}
		if _, _, err := parseRaw(status + "\r\n" + fill(budget+1) + "\r\n"); !errors.Is(err, ErrMalformed) {
			t.Fatalf("a head a byte over the budget: %v, want ErrMalformed", err)
		}
	})

	t.Run("a chunk size may carry spaces and tabs around it", func(t *testing.T) {
		r, body, err := parseRaw("HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n 5 \r\nabcde\r\n\t0\t\r\n\r\n")
		if err != nil || r.Status != 200 || string(body) != "abcde" {
			t.Fatalf("readResponse = %+v with body %q, %v; want the five bytes", r, body, err)
		}
	})

	t.Run("a stream cut short is io.ErrUnexpectedEOF, not malformed", func(t *testing.T) {
		for name, raw := range map[string]string{
			"in the head":                  "HTTP/1.1 200 OK\r\nAllow",
			"in the body":                  "HTTP/1.1 200 OK\r\nContent-Length: 10\r\n\r\nabc",
			"before the body's first byte": "HTTP/1.1 200 OK\r\nContent-Length: 3\r\n\r\n",
			"in a chunk":                   "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n5\r\nabc",
			"before a chunk's first byte":  "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n3\r\n",
			"before a chunk's terminator":  "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n3\r\nabc",
			"inside a chunk's terminator":  "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n3\r\nabc\r",
			"before the last chunk":        "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n3\r\nabc\r\n",
			"in the trailers":              "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n0\r\nX: y\r\n",
			"after an interim response":    "HTTP/1.1 100 Continue\r\n\r\n",
		} {
			if _, _, err := parseRaw(raw); !errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, ErrMalformed) {
				t.Errorf("%s: error %v, want io.ErrUnexpectedEOF", name, err)
			}
		}
	})

}

// peer is the far end of a client under test: a loopback listener whose connections the test
// serves by hand.
type peer struct {
	ln    net.Listener
	conns chan net.Conn
}

func newPeer(t *testing.T, tlsConf *tls.Config) *peer {
	t.Helper()
	ln, err := net.Listen("tcp", testkit.Loopback())
	if err != nil {
		t.Fatal(err)
	}
	if tlsConf != nil {
		ln = tls.NewListener(ln, tlsConf)
	}
	p := &peer{ln: ln, conns: make(chan net.Conn, 4)}
	t.Cleanup(func() {
		ln.Close()
		for c := range p.conns {
			c.Close()
		}
	})
	go func() {
		defer close(p.conns)
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			p.conns <- c
		}
	}()
	return p
}

// next is the next connection to reach the peer; an exchange that ends first fails the test.
func (p *peer) next(t *testing.T, done <-chan outcome) (net.Conn, *bufio.Reader) {
	t.Helper()
	select {
	case c := <-p.conns:
		if err := c.SetDeadline(time.Now().Add(failsafe)); err != nil {
			t.Fatal(err)
		}
		return c, bufio.NewReader(c)
	case o := <-done:
		t.Fatalf("Do returned before reaching the peer: %+v, %v", o.resp, o.err)
	case <-time.After(failsafe):
		t.Fatal("no connection reached the peer")
	}
	return nil, nil
}

func (p *peer) noMore(t *testing.T) {
	t.Helper()
	select {
	case c := <-p.conns:
		t.Fatalf("a second connection, from %v, reached the peer", c.RemoteAddr())
	default:
	}
}

func receive(t *testing.T, br *bufio.Reader) *Request {
	t.Helper()
	r, err := ReadRequest(br)
	if err != nil {
		t.Fatalf("the peer read: %v", err)
	}
	if _, err := io.Copy(io.Discard, r.Body); err != nil {
		t.Fatal(err)
	}
	return r
}

func peerSends(t *testing.T, c net.Conn, raw string) {
	t.Helper()
	if _, err := io.WriteString(c, raw); err != nil {
		t.Fatalf("the peer wrote: %v", err)
	}
}

const plainOK = "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\n{}"

// connectIn is a dial that takes d on the driven clock.
func connectIn(clk *clock.Driven, d time.Duration) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		clk.Advance(d)
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
}

// stall moves the clock, once set, while the client reads the answer: after the request is written,
// whenever the client takes that to be, and before it sees the first byte.
type stall struct {
	clk *clock.Driven
	d   atomic.Int64
}

func (s *stall) dial(connect time.Duration) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := connectIn(s.clk, connect)(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return stalledConn{c, s}, nil
	}
}

func (s *stall) set(d time.Duration) { s.d.Store(int64(d)) }

type stalledConn struct {
	net.Conn
	s *stall
}

func (c stalledConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if d := c.s.d.Swap(0); d != 0 {
		c.s.clk.Advance(time.Duration(d))
	}
	return n, err
}

// readSignal closes read once the client has read want bytes through the connections it dials.
type readSignal struct {
	want int
	n    atomic.Int64
	read chan struct{}
}

func (r *readSignal) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	c, err := (&net.Dialer{}).DialContext(ctx, network, addr)
	return readCounted{c, r}, err
}

type readCounted struct {
	net.Conn
	r *readSignal
}

func (c readCounted) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if before := c.r.n.Add(int64(n)) - int64(n); before < int64(c.r.want) && before+int64(n) >= int64(c.r.want) {
		close(c.r.read)
	}
	return n, err
}

// untilReadable waits until the client's end of conn holds something to read, an end of stream included, without
// reading it.
func untilReadable(t *testing.T, conn net.Conn) {
	t.Helper()
	rc, err := conn.(syscall.Conn).SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(failsafe)); err != nil {
		t.Fatal(err)
	}
	err = rc.Read(func(fd uintptr) bool {
		_, _, err := syscall.Recvfrom(int(fd), make([]byte, 1), syscall.MSG_PEEK|syscall.MSG_DONTWAIT)
		return !errors.Is(err, syscall.EAGAIN)
	})
	if err == nil {
		err = conn.SetReadDeadline(time.Time{})
	}
	if err != nil {
		t.Fatalf("the close never reached the client: %v", err)
	}
}

// gather is a connection that, once on, holds what is written to it, so the test sends it all in one write.
type gather struct {
	net.Conn
	on   bool
	held []byte
}

func (g *gather) Write(b []byte) (int, error) {
	if !g.on {
		return g.Conn.Write(b)
	}
	g.held = append(g.held, b...)
	return len(b), nil
}

// writeSignal closes writing when the client first writes to it.
// closeAfterRead is a connection whose close waits until something was read from it.
type closeAfterRead struct {
	net.Conn
	read chan struct{}
	once sync.Once
}

func (c *closeAfterRead) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if n > 0 {
		c.once.Do(func() { close(c.read) })
	}
	return n, err
}

func (c *closeAfterRead) Close() error {
	select {
	case <-c.read:
	case <-time.After(failsafe):
	}
	return c.Conn.Close()
}

type writeSignal struct {
	net.Conn
	writing chan struct{}
}

func (c writeSignal) Write(b []byte) (int, error) {
	select {
	case <-c.writing:
	default:
		close(c.writing)
	}
	return c.Conn.Write(b)
}

func newClient(p *peer, clk *clock.Driven) *Client {
	return &Client{Addr: p.ln.Addr().String(), Dial: connectIn(clk, 0), Clock: clk, Timeout: time.Hour, MaxBody: 1 << 20}
}

type outcome struct {
	resp *Response
	body []byte
	ex   Exchange
	err  error
}

// inBackground runs one exchange in the background, so a red client never hangs the test. Its sink
// keeps the whole body.
func inBackground(ctx context.Context, c *Client, r *Request) <-chan outcome {
	return withSink(ctx, c, r, func(_ *Response, body io.Reader, kept *bytes.Buffer) error {
		_, err := kept.ReadFrom(body)
		return err
	})
}

func withSink(ctx context.Context, c *Client, r *Request, sink func(*Response, io.Reader, *bytes.Buffer) error) <-chan outcome {
	done := make(chan outcome, 1)
	go func() {
		var kept bytes.Buffer
		resp, ex, err := c.Do(ctx, r, func(resp *Response, body io.Reader) error { return sink(resp, body, &kept) })
		done <- outcome{resp, kept.Bytes(), ex, err}
	}()
	return done
}

func await(t *testing.T, done <-chan outcome) outcome {
	t.Helper()
	select {
	case o := <-done:
		return o
	case <-time.After(failsafe):
		t.Fatal("Do did not return")
	}
	return outcome{}
}

func getOf(target string) *Request {
	return &Request{Method: "GET", Target: target, Proto: "HTTP/1.1", Headers: []Header{{Name: "Host", Value: "bmc"}}}
}

// rig is a peer, a driven clock and a client of the peer on that clock.
func rig(t *testing.T) (*peer, *clock.Driven, *Client) {
	t.Helper()
	p, clk := newPeer(t, nil), clock.NewDriven(epoch)
	return p, clk, newClient(p, clk)
}

// serve runs r through c on the next connection the peer takes, the peer answering with answer; it returns
// the outcome and the connection, for the exchanges after it.
func answered(t *testing.T, p *peer, c *Client, r *Request, answer string) (outcome, net.Conn, *bufio.Reader) {
	t.Helper()
	done := inBackground(t.Context(), c, r)
	conn, br := p.next(t, done)
	receive(t, br)
	peerSends(t, conn, answer)
	return await(t, done), conn, br
}

// serveOn runs r through c on the kept connection conn, the peer answering with answer.
func answeredOn(t *testing.T, c *Client, conn net.Conn, br *bufio.Reader, r *Request, answer string) outcome {
	t.Helper()
	done := inBackground(t.Context(), c, r)
	receive(t, br)
	peerSends(t, conn, answer)
	return await(t, done)
}

// armed waits until the client has set its timer for the timeout.
func armed(t *testing.T, clk *clock.Driven) {
	t.Helper()
	if err := clk.BlockUntil(1, failsafe); err != nil {
		t.Fatalf("no timer armed for the timeout: %v", err)
	}
}

func TestClient(t *testing.T) {
	t.Run("sends the request as given and reads the response", func(t *testing.T) {
		p, _, c := rig(t)
		done := inBackground(t.Context(), c, &Request{Method: "GET", Target: "/redfish/v1/?$select=Id", Proto: "HTTP/1.1",
			Headers: []Header{{Name: "Host", Value: "bmc"}, {Name: "x-auth-token", Value: "t"}}})
		conn, br := p.next(t, done)
		got := receive(t, br)
		wantHeaders := []Header{{Name: "Host", Value: "bmc", Raw: "Host: bmc"},
			{Name: "x-auth-token", Value: "t", Raw: "x-auth-token: t"}}
		if got.Method != "GET" || got.Target != "/redfish/v1/?$select=Id" || !reflect.DeepEqual(got.Headers, wantHeaders) {
			t.Fatalf("the peer read %s %s %q", got.Method, got.Target, got.Headers)
		}
		peerSends(t, conn, "HTTP/1.1 200 OK\r\nAllow: GET\r\nallow: PATCH\r\nContent-Length: 2\r\n\r\n{}")
		o := await(t, done)
		if o.err != nil || o.resp.Status != 200 || string(o.body) != "{}" || len(o.resp.Headers) != 3 || o.ex.Reused {
			t.Fatalf("Do = %+v, %+v, %v; want the 200, its three headers and a new connection", o.resp, o.ex, o.err)
		}
	})

	t.Run("keeps one connection open across exchanges", func(t *testing.T) {
		p, _, c := rig(t)
		o, conn, br := answered(t, p, c, getOf("/redfish/v1/0"), plainOK)
		if o.err != nil || o.ex.Reused {
			t.Fatalf("exchange 1: Do = %+v, %v; want a new connection", o.ex, o.err)
		}
		for i := 1; i < 3; i++ {
			if o := answeredOn(t, c, conn, br, getOf("/redfish/v1/"+strconv.Itoa(i)), plainOK); o.err != nil || !o.ex.Reused {
				t.Fatalf("exchange %d: Do = %+v, %v; want the connection reused", i+1, o.ex, o.err)
			}
		}
		p.noMore(t)
	})

	t.Run("opens a new connection when the peer closed the idle one", func(t *testing.T) {
		p, _, c := rig(t)
		o, conn, _ := answered(t, p, c, getOf("/redfish/v1/"), plainOK)
		if o.err != nil {
			t.Fatal(o.err)
		}
		conn.Close()
		if o, _, _ := answered(t, p, c, getOf("/redfish/v1/Systems"), plainOK); o.err != nil || o.ex.Reused {
			t.Fatalf("Do = %+v, %v; want the answer over a new connection", o.ex, o.err)
		}
	})

	t.Run("Close closes the open connection", func(t *testing.T) {
		p, _, c := rig(t)
		o, _, br := answered(t, p, c, getOf("/redfish/v1/"), plainOK)
		if o.err != nil {
			t.Fatal(o.err)
		}
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := br.ReadByte(); err != io.EOF {
			t.Fatalf("the peer read %v after Close, want the connection closed", err)
		}
	})

	t.Run("times each step on its clock, and only the exchange on a reused connection", func(t *testing.T) {
		p, clk, c := rig(t)
		s := &stall{clk: clk}
		c.Dial = s.dial(3 * time.Millisecond)
		done := inBackground(t.Context(), c, getOf("/redfish/v1/"))
		conn, br := p.next(t, done)
		receive(t, br)
		s.set(20 * time.Millisecond)
		peerSends(t, conn, plainOK)
		want := Timing{Connect: 3 * time.Millisecond, FirstByte: 20 * time.Millisecond, Total: 23 * time.Millisecond}
		if o := await(t, done); o.err != nil || o.ex.Timing != want {
			t.Fatalf("first exchange: Do = %+v, %v; want timing %+v", o.ex, o.err, want)
		}
		done = inBackground(t.Context(), c, getOf("/redfish/v1/Systems"))
		receive(t, br)
		s.set(7 * time.Millisecond)
		peerSends(t, conn, plainOK)
		want = Timing{FirstByte: 7 * time.Millisecond, Total: 7 * time.Millisecond}
		if o := await(t, done); o.err != nil || o.ex.Timing != want || !o.ex.Reused {
			t.Fatalf("second exchange: Do = %+v, %v; want timing %+v on the reused connection", o.ex, o.err, want)
		}
	})

	t.Run("times the TLS handshake apart from the connect", func(t *testing.T) {
		clk := clock.NewDriven(epoch)
		cert := selfSigned(t)
		p := newPeer(t, &tls.Config{GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			clk.Advance(4 * time.Millisecond)
			return &cert, nil
		}})
		c := newClient(p, clk)
		s := &stall{clk: clk}
		c.Dial = s.dial(3 * time.Millisecond)
		c.TLS = &tls.Config{InsecureSkipVerify: true} // the peer's certificate is made for this test
		done := inBackground(t.Context(), c, getOf("/redfish/v1/"))
		conn, br := p.next(t, done)
		receive(t, br)
		s.set(20 * time.Millisecond)
		peerSends(t, conn, plainOK)
		want := Timing{Connect: 3 * time.Millisecond, TLS: 4 * time.Millisecond, FirstByte: 20 * time.Millisecond,
			Total: 27 * time.Millisecond}
		if o := await(t, done); o.err != nil || o.ex.Timing != want {
			t.Fatalf("Do = %+v, %v; want timing %+v", o.ex, o.err, want)
		}
	})

	t.Run("the timeout runs on the clock and closes the connection", func(t *testing.T) {
		p, clk, c := rig(t)
		c.Timeout = 30 * time.Second
		done := inBackground(t.Context(), c, getOf("/redfish/v1/"))
		conn, br := p.next(t, done)
		receive(t, br)
		armed(t, clk)
		clk.Advance(30 * time.Second)
		if o := await(t, done); !errors.Is(o.err, ErrTimeout) || o.resp != nil {
			t.Fatalf("Do = %+v, %v; want ErrTimeout and no response", o.resp, o.err)
		}
		if _, err := br.ReadByte(); err != io.EOF {
			t.Fatalf("the peer read %v after the timeout, want the connection closed", err)
		}
		conn.Close()
	})

	t.Run("an answer read once the timeout has passed is not taken, nor its connection kept", func(t *testing.T) {
		p, clk, c := rig(t)
		c.Timeout = 30 * time.Second
		dial := c.Dial
		// A TLS connection tells the peer of its close before it closes, and the peer may answer in between.
		c.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
			conn, err := dial(ctx, network, addr)
			return &closeAfterRead{Conn: conn, read: make(chan struct{})}, err
		}
		done := inBackground(t.Context(), c, getOf("/redfish/v1/"))
		conn, br := p.next(t, done)
		receive(t, br)
		armed(t, clk)
		clk.Advance(30 * time.Second)
		peerSends(t, conn, plainOK)
		if o := await(t, done); !errors.Is(o.err, ErrTimeout) {
			t.Fatalf("Do = %+v, %v; want ErrTimeout", o.resp, o.err)
		}
		if o, _, _ := answered(t, p, c, getOf("/redfish/v1/Systems"), plainOK); o.err != nil || o.ex.Reused || o.ex.Resent {
			t.Fatalf("Do = %+v, %v; want the next request sent once, over a new connection", o.ex, o.err)
		}
	})

	t.Run("the timeout covers writing the request", func(t *testing.T) {
		clk := clock.NewDriven(epoch)
		near, far := net.Pipe() // far is never read, so the write blocks
		t.Cleanup(func() { far.Close() })
		writing := make(chan struct{})
		c := &Client{Addr: "bmc:443", Clock: clk, Timeout: 30 * time.Second,
			Dial: func(context.Context, string, string) (net.Conn, error) { return writeSignal{near, writing}, nil }}
		done := inBackground(t.Context(), c, getOf("/redfish/v1/"))
		select {
		case <-writing:
		case o := <-done:
			t.Fatalf("Do = %+v, %v before writing the request", o.resp, o.err)
		case <-time.After(failsafe):
			t.Fatal("the client never wrote the request")
		}
		if err := clk.BlockUntil(1, failsafe); err != nil {
			t.Fatalf("no timer armed for the timeout while the request is written: %v", err)
		}
		clk.Advance(30 * time.Second)
		if o := await(t, done); !errors.Is(o.err, ErrTimeout) || o.resp != nil {
			t.Fatalf("Do = %+v, %v; want ErrTimeout and no response", o.resp, o.err)
		}
	})

	t.Run("a context already done sends nothing, on a new connection or a kept one", func(t *testing.T) {
		p, _, c := rig(t)
		done, cancel := context.WithCancel(t.Context())
		cancel()
		if o := await(t, inBackground(done, c, getOf("/redfish/v1/"))); !errors.Is(o.err, context.Canceled) || o.ex.Sent {
			t.Fatalf("Do = %+v, %v; want context.Canceled, nothing sent", o.ex, o.err)
		}
		if o, _, _ := answered(t, p, c, getOf("/redfish/v1/"), plainOK); o.err != nil {
			t.Fatal(o.err)
		}
		if o := await(t, inBackground(done, c, getOf("/redfish/v1/Systems"))); !errors.Is(o.err, context.Canceled) ||
			o.ex.Sent {
			t.Fatalf("Do on the kept connection = %+v, %v; want context.Canceled, nothing sent", o.ex, o.err)
		}
		p.noMore(t)
	})

	t.Run("a request's own timeout counts from its write; the dial and handshake keep the client's", func(t *testing.T) {
		clk := clock.NewDriven(epoch)
		near, far := net.Pipe() // far is never read, so the handshake stalls
		t.Cleanup(func() { far.Close() })
		c := &Client{Addr: "bmc:443", Clock: clk, Timeout: 30 * time.Second, TLS: &tls.Config{InsecureSkipVerify: true},
			Dial: func(context.Context, string, string) (net.Conn, error) { return near, nil }}
		long := getOf("/redfish/v1/")
		long.Timeout = 90 * time.Second
		done := inBackground(t.Context(), c, long)
		if err := clk.BlockUntil(1, failsafe); err != nil {
			t.Fatalf("no timer armed for the handshake: %v", err)
		}
		clk.Advance(30 * time.Second)
		if o := await(t, done); !errors.Is(o.err, ErrTimeout) || o.ex.Sent {
			t.Fatalf("Do = %+v, %v; want ErrTimeout at the client's timeout, nothing written", o.ex, o.err)
		}
	})

	t.Run("a request's own timeout shorter than the client's ends its exchange", func(t *testing.T) {
		p, clk, c := rig(t)
		c.Timeout = 30 * time.Second
		short := getOf("/redfish/v1/")
		short.Timeout = 10 * time.Second
		done := inBackground(t.Context(), c, short)
		_, br := p.next(t, done)
		receive(t, br)
		armed(t, clk)
		clk.Advance(10 * time.Second)
		if o := await(t, done); !errors.Is(o.err, ErrTimeout) {
			t.Fatalf("Do = %+v, %v; want ErrTimeout at the request's own 10 s", o.resp, o.err)
		}
	})

	t.Run("a request's own timeout holds for its exchange alone", func(t *testing.T) {
		p, clk, c := rig(t)
		c.Timeout = 30 * time.Second
		long := getOf("/redfish/v1/")
		long.Timeout = 90 * time.Second
		done := inBackground(t.Context(), c, long)
		conn, br := p.next(t, done)
		receive(t, br)
		armed(t, clk)
		clk.Advance(90*time.Second - time.Nanosecond)
		peerSends(t, conn, plainOK)
		if o := await(t, done); o.err != nil || o.resp == nil || o.resp.Status != 200 {
			t.Fatalf("Do = %+v, %v; want the 200 inside the request's own timeout", o.resp, o.err)
		}
		done = inBackground(t.Context(), c, getOf("/redfish/v1/"))
		receive(t, br)
		armed(t, clk)
		clk.Advance(30 * time.Second)
		if o := await(t, done); !errors.Is(o.err, ErrTimeout) {
			t.Fatalf("Do = %+v, %v; want ErrTimeout at the client's timeout for the next request", o.resp, o.err)
		}
	})

	t.Run("cancelling the context ends the exchange", func(t *testing.T) {
		p, _, c := rig(t)
		ctx, cancel := context.WithCancel(t.Context())
		done := inBackground(ctx, c, getOf("/redfish/v1/"))
		_, br := p.next(t, done)
		receive(t, br)
		cancel()
		if o := await(t, done); !errors.Is(o.err, context.Canceled) {
			t.Fatalf("Do error %v, want context.Canceled", o.err)
		}
		if _, err := br.ReadByte(); err != io.EOF {
			t.Fatalf("the peer read %v after the cancel, want the connection closed", err)
		}
	})

	t.Run("a refused connection is an error with no response", func(t *testing.T) {
		clk := clock.NewDriven(epoch)
		c := &Client{Addr: "127.0.0.1:1", Clock: clk, Timeout: time.Hour,
			Dial: func(context.Context, string, string) (net.Conn, error) { return nil, syscall.ECONNREFUSED }}
		o := await(t, inBackground(t.Context(), c, getOf("/redfish/v1/")))
		if !errors.Is(o.err, syscall.ECONNREFUSED) || o.resp != nil || o.ex.Sent {
			t.Fatalf("Do = %+v, %+v, %v; want ECONNREFUSED, no response, nothing sent", o.resp, o.ex, o.err)
		}
	})

	t.Run("a malformed response is an error wrapping ErrMalformed", func(t *testing.T) {
		p, _, c := rig(t)
		if o, _, _ := answered(t, p, c, getOf("/redfish/v1/"), "HTTP/1.1 2000 OK\r\nContent-Length: 0\r\n\r\n"); !errors.Is(o.err,
			ErrMalformed) {
			t.Fatalf("Do error %v, want ErrMalformed", o.err)
		}
	})

	t.Run("an answer that breaks in its head returns no response, and the head as far as it came", func(t *testing.T) {
		const cut = "HTTP/1.1 201 Created\r\nX-Auth-Token: t\r\nLocation: /s/1\r\n"
		want := &Response{Status: 201, Reason: "Created", Headers: []Header{{Name: "X-Auth-Token", Value: "t",
			Raw: "X-Auth-Token: t"}, {Name: "Location", Value: "/s/1", Raw: "Location: /s/1"}}}
		for name, c := range map[string]struct {
			end  func(conn net.Conn, clk *clock.Driven, cancel func())
			want error
		}{
			"by the end of the stream": {func(conn net.Conn, _ *clock.Driven, _ func()) { conn.Close() }, io.ErrUnexpectedEOF},
			"by the timeout": {func(_ net.Conn, clk *clock.Driven, _ func()) {
				armed(t, clk)
				clk.Advance(time.Hour)
			}, ErrTimeout},
			"by a cancel": {func(_ net.Conn, _ *clock.Driven, cancel func()) { cancel() }, context.Canceled},
		} {
			t.Run(name, func(t *testing.T) {
				p, clk := newPeer(t, nil), clock.NewDriven(epoch)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				cl := newClient(p, clk)
				got := &readSignal{want: len(cut), read: make(chan struct{})}
				cl.Dial = got.dial
				done := inBackground(ctx, cl, getOf("/redfish/v1/"))
				conn, br := p.next(t, done)
				receive(t, br)
				peerSends(t, conn, cut)
				select {
				case <-got.read:
				case <-time.After(failsafe):
					t.Fatal("the client did not read the head")
				}
				c.end(conn, clk, cancel)
				o := await(t, done)
				if !errors.Is(o.err, c.want) || o.resp != nil || !reflect.DeepEqual(o.ex.Head, want) {
					t.Fatalf("Do = %+v, head %+v, %v; want no response, the head %+v and %v", o.resp, o.ex.Head, o.err, want,
						c.want)
				}
			})
		}
		t.Run("a whole answer leaves no partial head", func(t *testing.T) {
			p, _, c := rig(t)
			if o, _, _ := answered(t, p, c, getOf("/redfish/v1/"), plainOK); o.err != nil || o.resp == nil || o.ex.Head != nil ||
				!o.ex.Sent || o.ex.Resent {
				t.Fatalf("Do = %+v, %+v, %v; want the answer, sent once, no partial head", o.resp, o.ex, o.err)
			}
		})
	})

	t.Run("a failed handshake is ErrHandshake and closes the socket", func(t *testing.T) {
		p, _, c := rig(t)
		c.TLS = &tls.Config{InsecureSkipVerify: true} // the peer speaks no TLS at all
		done := inBackground(t.Context(), c, getOf("/redfish/v1/"))
		conn, br := p.next(t, done)
		if _, err := br.Peek(1); err != nil {
			t.Fatalf("no client hello: %v", err)
		}
		peerSends(t, conn, plainOK)
		if o := await(t, done); !errors.Is(o.err, ErrHandshake) || o.resp != nil || o.ex.Sent {
			t.Fatalf("Do = %+v, %+v, %v; want ErrHandshake, nothing sent", o.resp, o.ex, o.err)
		}
		if _, err := io.Copy(io.Discard, br); err != nil {
			t.Fatalf("the peer read %v after the failed handshake, want the socket closed", err)
		}
	})
}

// closedByClient holds when the client closed its side of conn, which the peer kept open.
func closedByClient(t *testing.T, br *bufio.Reader) {
	t.Helper()
	if b, err := br.ReadByte(); err != io.EOF {
		t.Fatalf("the peer read %q, %v on the old connection, want the client to have closed it", b, err)
	}
}

func TestClientConnection(t *testing.T) {
	// Each peer below keeps its side open: only the client's reading of the answer can close it.
	for name, c := range map[string]struct {
		answer string
		ends   bool // the body runs to the end of the stream, so the peer ends its side
	}{
		"an HTTP/1.0 answer":          {"HTTP/1.0 200 OK\r\nContent-Length: 2\r\n\r\n{}", false},
		"a body that runs to the end": {"HTTP/1.1 200 OK\r\n\r\n{}", true},
	} {
		t.Run(name+" closes the connection, and the next request opens another", func(t *testing.T) {
			p, _, cl := rig(t)
			done := inBackground(t.Context(), cl, getOf("/redfish/v1/"))
			conn, br := p.next(t, done)
			receive(t, br)
			peerSends(t, conn, c.answer)
			if c.ends {
				if err := conn.(*net.TCPConn).CloseWrite(); err != nil {
					t.Fatal(err)
				}
			}
			if o := await(t, done); o.err != nil || string(o.body) != "{}" {
				t.Fatalf("Do = %+v, %q, %v; want the answer", o.resp, o.body, o.err)
			}
			closedByClient(t, br)
			if o, _, _ := answered(t, p, cl, getOf("/redfish/v1/Systems"), plainOK); o.err != nil || o.ex.Reused {
				t.Fatalf("Do = %+v, %v; want the answer over a new connection", o.ex, o.err)
			}
		})
	}

	t.Run("bytes buffered after an answer: the connection closed, the next request on a new one", func(t *testing.T) {
		p, _, c := rig(t)
		stale := plainOK + "HTTP/1.1 201 Created\r\nX-Auth-Token: stale\r\nContent-Length: 0\r\n\r\n"
		o, _, br := answered(t, p, c, getOf("/redfish/v1/"), stale)
		if o.err != nil || string(o.body) != "{}" {
			t.Fatalf("Do = %+v, %q, %v; want the first answer", o.resp, o.body, o.err)
		}
		closedByClient(t, br)
		o, _, _ = answered(t, p, c, getOf("/redfish/v1/Systems"), "HTTP/1.1 200 OK\r\nContent-Length: 4\r\n\r\nmine")
		if o.err != nil || o.ex.Reused || o.resp.Status != 200 || string(o.body) != "mine" {
			t.Fatalf("Do = %+v, %+v, %q, %v; want its own answer over a new connection", o.resp, o.ex, o.body, o.err)
		}
	})

	past := "HTTP/1.1 200 OK\r\nContent-Length: 1\r\n\r\n{" // of the two bytes "{}"
	t.Run("bytes that arrive past an answer's end: the next request on a new connection alone", func(t *testing.T) {
		for name, answer := range map[string]string{"a short Content-Length": past,
			"a 204 with a body": "HTTP/1.1 204 No Content\r\n\r\n"} {
			for _, once := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, sent once %v", name, once), func(t *testing.T) {
					p, _, c := rig(t)
					var raw net.Conn
					dial := c.Dial
					c.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
						conn, err := dial(ctx, network, addr)
						raw = conn
						return conn, err
					}
					o, conn, _ := answered(t, p, c, getOf("/redfish/v1/"), answer)
					if o.err != nil {
						t.Fatal(o.err)
					}
					peerSends(t, conn, "}")
					untilReadable(t, raw)
					next := getOf("/redfish/v1/Systems")
					next.Once = once
					o, _, _ = answered(t, p, c, next, plainOK)
					if o.err != nil || string(o.body) != "{}" || o.ex.Reused || o.ex.Resent {
						t.Fatalf("Do = %+v, %q, %v; want its own answer over a new connection, sent there alone",
							o.ex, o.body, o.err)
					}
					p.noMore(t)
				})
			}
		}
	})

	t.Run("bytes past an answer's end read off the socket with it, in a TLS record of their own", func(t *testing.T) {
		p, _, c := rig(t)
		c.TLS = &tls.Config{InsecureSkipVerify: true} // the peer's certificate is made for this test
		conf := &tls.Config{Certificates: []tls.Certificate{selfSigned(t)}}
		done := inBackground(t.Context(), c, getOf("/redfish/v1/"))
		socket, _ := p.next(t, done)
		gathered := &gather{Conn: socket}
		conn := tls.Server(gathered, conf)
		receive(t, bufio.NewReader(conn))
		gathered.on = true
		peerSends(t, conn, past)
		peerSends(t, conn, "}")
		if _, err := socket.Write(gathered.held); err != nil {
			t.Fatal(err)
		}
		if o := await(t, done); o.err != nil {
			t.Fatal(o.err)
		}
		done = inBackground(t.Context(), c, getOf("/redfish/v1/Systems"))
		socket, _ = p.next(t, done)
		conn = tls.Server(socket, conf)
		receive(t, bufio.NewReader(conn))
		peerSends(t, conn, plainOK)
		if o := await(t, done); o.err != nil || string(o.body) != "{}" || o.ex.Reused || o.ex.Resent {
			t.Fatalf("Do = %+v, %q, %v; want its own answer over a new connection", o.ex, o.body, o.err)
		}
	})

	t.Run("a TLS connection that is quiet is kept", func(t *testing.T) {
		p := newPeer(t, &tls.Config{Certificates: []tls.Certificate{selfSigned(t)}})
		c := newClient(p, clock.NewDriven(epoch))
		c.TLS = &tls.Config{InsecureSkipVerify: true} // the peer's certificate is made for this test
		o, conn, br := answered(t, p, c, getOf("/redfish/v1/"), plainOK)
		if o.err != nil {
			t.Fatal(o.err)
		}
		for range 3 {
			if o := answeredOn(t, c, conn, br, getOf("/redfish/v1/Systems"), plainOK); o.err != nil || !o.ex.Reused {
				t.Fatalf("Do = %+v, %v; want the answer over the kept connection", o.ex, o.err)
			}
		}
		p.noMore(t)
	})

	// strayed is a reused connection that takes the request and answers it with bytes past the last answer's end.
	strayed := func(t *testing.T, once bool) (*peer, <-chan outcome) {
		t.Helper()
		p, _, c := rig(t)
		o, conn, br := answered(t, p, c, getOf("/redfish/v1/"), past)
		if o.err != nil {
			t.Fatal(o.err)
		}
		r := getOf("/redfish/v1/Systems")
		r.Once = once
		done := inBackground(t.Context(), c, r)
		receive(t, br)
		peerSends(t, conn, "}\r\n"+plainOK)
		return p, done
	}
	t.Run("a reused connection whose first line is no status line is replaced once", func(t *testing.T) {
		p, done := strayed(t, false)
		conn, br := p.next(t, done)
		if got := receive(t, br); got.Target != "/redfish/v1/Systems" {
			t.Fatalf("the replacement carried %s, want the request again", got.Target)
		}
		peerSends(t, conn, plainOK)
		if o := await(t, done); o.err != nil || string(o.body) != "{}" || o.ex.Reused || !o.ex.Resent || !o.ex.Answered {
			t.Fatalf("Do = %+v, %q, %v; want the answer over the new connection, the request resent", o.ex, o.body, o.err)
		}
		p.noMore(t)
	})
	t.Run("a replacement whose first line is no status line is the error, with no third connection", func(t *testing.T) {
		p, done := strayed(t, false)
		conn, br := p.next(t, done)
		receive(t, br)
		peerSends(t, conn, "}\r\n")
		if o := await(t, done); !errors.Is(o.err, ErrMalformed) || o.resp != nil || !o.ex.Resent {
			t.Fatalf("Do = %+v, %v; want ErrMalformed, the request resent", o.ex, o.err)
		}
		p.noMore(t)
	})
	t.Run("a request to send once is not sent again after a first line that is no status line", func(t *testing.T) {
		p, done := strayed(t, true)
		if o := await(t, done); !errors.Is(o.err, ErrMalformed) || o.resp != nil || !o.ex.Answered || o.ex.Resent {
			t.Fatalf("Do = %+v, %v; want ErrMalformed, the request sent once", o.ex, o.err)
		}
		p.noMore(t)
	})

	// failing is a reused connection that takes the second request and ends before any byte of its
	// answer, by close or by reset.
	failing := func(t *testing.T, c *Client, p *peer, r *Request, reset bool) (<-chan outcome, *Request) {
		t.Helper()
		o, conn, br := answered(t, p, c, getOf("/redfish/v1/"), plainOK)
		if o.err != nil {
			t.Fatal(o.err)
		}
		done := inBackground(t.Context(), c, r)
		first := receive(t, br)
		if reset {
			conn.(*net.TCPConn).SetLinger(0)
		}
		conn.Close()
		return done, first
	}
	post := func() *Request {
		return &Request{Method: "POST", Target: "/redfish/v1/SessionService/Sessions", Proto: "HTTP/1.1",
			Headers: []Header{{Name: "Host", Value: "bmc"}, {Name: "Content-Length", Value: "4"}},
			Body:    strings.NewReader("{\"\"}")}
	}
	for _, reset := range []bool{false, true} {
		t.Run(fmt.Sprintf("a reused connection that fails before any answer byte is replaced once (reset %v)", reset),
			func(t *testing.T) {
				p, _, c := rig(t)
				done, first := failing(t, c, p, post(), reset)
				conn, br := p.next(t, done)
				again, err := ReadRequest(br)
				if err != nil {
					t.Fatal(err)
				}
				body, err := io.ReadAll(again.Body)
				if err != nil || again.Method != first.Method || again.Target != first.Target || string(body) != "{\"\"}" {
					t.Fatalf("the replacement carried %s %s with body %q (%v); want the request again, body and all",
						again.Method, again.Target, body, err)
				}
				peerSends(t, conn, plainOK)
				if o := await(t, done); o.err != nil || o.ex.Reused || !o.ex.Answered || !o.ex.Sent || !o.ex.Resent {
					t.Fatalf("Do = %+v, %v; want the answer over the new connection, the request resent", o.ex, o.err)
				}
				p.noMore(t)
			})
	}

	for _, reset := range []bool{false, true} {
		t.Run(fmt.Sprintf("a request to send once is not replaced on a new connection (reset %v)", reset), func(t *testing.T) {
			p, _, c := rig(t)
			once := getOf("/redfish/v1/Systems")
			once.Once = true
			done, _ := failing(t, c, p, once, reset)
			if o := await(t, done); o.err == nil || o.resp != nil || o.ex.Answered || !o.ex.Sent || o.ex.Resent {
				t.Fatalf("Do = %+v, %+v, %v; want the failure, no answer, the request sent once", o.resp, o.ex, o.err)
			}
			p.noMore(t)
		})
	}

	t.Run("a request to send once goes on a new connection when the peer closed the kept one while it sat idle",
		func(t *testing.T) {
			p, _, c := rig(t)
			var raw net.Conn
			dial := c.Dial
			c.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
				conn, err := dial(ctx, network, addr)
				if raw == nil {
					raw = conn
				}
				return conn, err
			}
			o, conn, _ := answered(t, p, c, getOf("/redfish/v1/"), plainOK)
			if o.err != nil {
				t.Fatal(o.err)
			}
			conn.Close()
			untilReadable(t, raw)
			once := getOf("/redfish/v1/Systems")
			once.Once = true
			done := inBackground(t.Context(), c, once)
			fresh, br := p.next(t, done)
			receive(t, br)
			peerSends(t, fresh, plainOK)
			if o := await(t, done); o.err != nil || o.ex.Reused || o.ex.Resent || !o.ex.Answered {
				t.Fatalf("Do = %+v, %v; want the answer over a new connection, the request sent there alone", o.ex, o.err)
			}
			p.noMore(t)
		})

	t.Run("a request to send once goes on the kept connection while the peer keeps it open", func(t *testing.T) {
		p, _, c := rig(t)
		o, conn, br := answered(t, p, c, getOf("/redfish/v1/"), plainOK)
		if o.err != nil {
			t.Fatal(o.err)
		}
		once := getOf("/redfish/v1/Systems")
		once.Once = true
		if o := answeredOn(t, c, conn, br, once, plainOK); o.err != nil || !o.ex.Reused {
			t.Fatalf("Do = %+v, %v; want the answer over the kept connection", o.ex, o.err)
		}
		p.noMore(t)
	})

	t.Run("a replacement that fails as well is the error, with no third connection", func(t *testing.T) {
		p, _, c := rig(t)
		done, _ := failing(t, c, p, getOf("/redfish/v1/Systems"), false)
		conn, br := p.next(t, done)
		receive(t, br)
		conn.Close()
		if o := await(t, done); o.err == nil || o.resp != nil || o.ex.Answered || !o.ex.Resent {
			t.Fatalf("Do = %+v, %+v, %v; want the failure, no answer, the request resent", o.resp, o.ex, o.err)
		}
		p.noMore(t)
	})

	t.Run("a replacement's dial is held to the client's timeout, not what is left of the request's own", func(t *testing.T) {
		p, clk, c := rig(t)
		c.Timeout = 30 * time.Second
		dialled, redialling := 0, make(chan struct{})
		c.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
			if dialled++; dialled > 1 {
				close(redialling)
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		}
		long := getOf("/redfish/v1/Systems")
		long.Timeout = 90 * time.Second
		done, _ := failing(t, c, p, long, false)
		select {
		case <-redialling:
		case o := <-done:
			t.Fatalf("Do = %+v, %v before a replacement was dialled", o.ex, o.err)
		case <-time.After(failsafe):
			t.Fatal("no replacement was dialled")
		}
		clk.Advance(30 * time.Second)
		if o := await(t, done); !errors.Is(o.err, ErrTimeout) || !o.ex.Sent || o.ex.Written {
			t.Fatalf("Do = %+v, %v; want ErrTimeout at the client's 30 s for the replacement's dial, the request sent but"+
				" not written there", o.ex, o.err)
		}
	})

	t.Run("a replacement that cannot connect is the error, the request sent once", func(t *testing.T) {
		p, _, c := rig(t)
		dialled := 0
		c.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
			if dialled++; dialled > 1 {
				return nil, syscall.ECONNREFUSED
			}
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		}
		done, _ := failing(t, c, p, getOf("/redfish/v1/Systems"), false)
		if o := await(t, done); !errors.Is(o.err, syscall.ECONNREFUSED) || !o.ex.Sent || o.ex.Resent {
			t.Fatalf("Do = %+v, %v; want the refusal, the request sent once and not resent", o.ex, o.err)
		}
	})

	t.Run("a new connection that fails before any answer byte is not replaced", func(t *testing.T) {
		p, _, c := rig(t)
		done := inBackground(t.Context(), c, getOf("/redfish/v1/"))
		conn, br := p.next(t, done)
		receive(t, br)
		conn.Close()
		if o := await(t, done); !errors.Is(o.err, io.ErrUnexpectedEOF) || o.resp != nil || !o.ex.Sent || o.ex.Resent {
			t.Fatalf("Do = %+v, %+v, %v; want io.ErrUnexpectedEOF, no response, the request sent once", o.resp, o.ex, o.err)
		}
		p.noMore(t)
	})

	t.Run("a reused connection that fails after an answer byte is not replaced", func(t *testing.T) {
		for name, partial := range map[string]string{
			"cut in its first line":                   "HTTP/1.1 200",
			"malformed past its first line":           "HTTP/1.1 200 OK\r\nno colon\r\n\r\n",
			"malformed after an interim response":     "HTTP/1.1 100 Continue\r\n\r\nHTTP/1.1 2000 OK\r\n\r\n",
			"malformed in too many interim responses": strings.Repeat("HTTP/1.1 100 Continue\r\n\r\n", maxInterim+1),
		} {
			t.Run(name, func(t *testing.T) {
				p, _, c := rig(t)
				o, conn, br := answered(t, p, c, getOf("/redfish/v1/"), plainOK)
				if o.err != nil {
					t.Fatal(o.err)
				}
				done := inBackground(t.Context(), c, getOf("/redfish/v1/Systems"))
				receive(t, br)
				peerSends(t, conn, partial)
				conn.Close()
				if o := await(t, done); o.err == nil || o.resp != nil || !o.ex.Answered {
					t.Fatalf("Do = %+v, %+v, %v; want the failure, answered", o.resp, o.ex, o.err)
				}
				p.noMore(t)
			})
		}
	})

	t.Run("a reused connection that times out is not replaced", func(t *testing.T) {
		p, clk, c := rig(t)
		c.Timeout = 30 * time.Second
		o, _, br := answered(t, p, c, getOf("/redfish/v1/"), plainOK)
		if o.err != nil || !o.ex.Written {
			t.Fatalf("Do = %+v, %v; want the answer, the request written", o.ex, o.err)
		}
		done := inBackground(t.Context(), c, getOf("/redfish/v1/Systems"))
		receive(t, br)
		armed(t, clk)
		clk.Advance(30 * time.Second)
		if o := await(t, done); !errors.Is(o.err, ErrTimeout) || !o.ex.Reused || !o.ex.Sent || !o.ex.Written {
			t.Fatalf("Do = %+v, %v; want ErrTimeout on the reused connection, the request written", o.ex, o.err)
		}
		closedByClient(t, br)
		p.noMore(t)
	})
}

func TestClientBody(t *testing.T) {
	const max = 1024
	for name, body := range map[string]func(net.Conn) error{
		"a Content-Length body": func(c net.Conn) error {
			return endless(c, "HTTP/1.1 200 OK\r\nContent-Length: "+strconv.Itoa(1<<40)+"\r\n\r\n", strings.Repeat("a", 4096))
		},
		"a chunked body": func(c net.Conn) error {
			return endless(c, "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n",
				"1000\r\n"+strings.Repeat("a", 0x1000)+"\r\n")
		},
		"a body to the end of the stream": func(c net.Conn) error {
			return endless(c, "HTTP/1.1 200 OK\r\n\r\n", strings.Repeat("a", 4096))
		},
	} {
		t.Run(name+" that never ends: the first MaxBody bytes, the error, the connection closed", func(t *testing.T) {
			p, _, c := rig(t)
			c.MaxBody = max
			var before runtime.MemStats
			runtime.ReadMemStats(&before)
			done := inBackground(t.Context(), c, getOf("/redfish/v1/"))
			conn, br := p.next(t, done)
			receive(t, br)
			wrote := make(chan error, 1)
			go func() { wrote <- body(conn) }()
			o := await(t, done)
			var after runtime.MemStats
			runtime.ReadMemStats(&after)
			if o.resp == nil || o.resp.Status != 200 || len(o.body) != max || !errors.Is(o.err, ErrBodyOver) {
				t.Fatalf("Do = %+v with %d bytes, %v; want the head, %d bytes and the error", o.resp, len(o.body), o.err, max)
			}
			// The peer's deadline is its only other way out, so its error tells which ended the writing.
			if err := <-wrote; errors.Is(err, os.ErrDeadlineExceeded) {
				t.Fatal("the peer could still write: the client did not close the connection")
			}
			if grew := after.TotalAlloc - before.TotalAlloc; grew > 16<<20 {
				t.Fatalf("the exchange allocated %d bytes for a %d-byte cap", grew, max)
			}
			if o, _, _ := answered(t, p, c, getOf("/redfish/v1/Systems"), plainOK); o.err != nil || o.ex.Reused {
				t.Fatalf("Do = %+v, %v; want the next answer over a new connection", o.ex, o.err)
			}
		})
	}

	for name, answer := range map[string]string{
		"Content-Length": "HTTP/1.1 200 OK\r\nContent-Length: 1024\r\n\r\n" + strings.Repeat("a", max),
		"chunked": "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n200\r\n" + strings.Repeat("a", 512) +
			"\r\n200\r\n" + strings.Repeat("a", 512) + "\r\n0\r\n\r\n",
	} {
		t.Run("a "+name+" body of exactly MaxBody is kept whole and the connection with it", func(t *testing.T) {
			p, _, c := rig(t)
			c.MaxBody = max
			o, conn, br := answered(t, p, c, getOf("/redfish/v1/"), answer)
			if o.err != nil || len(o.body) != max {
				t.Fatalf("Do kept %d bytes, %v; want %d and no error", len(o.body), o.err, max)
			}
			if o := answeredOn(t, c, conn, br, getOf("/redfish/v1/Systems"), plainOK); o.err != nil || !o.ex.Reused {
				t.Fatalf("Do = %+v, %v; want the connection reused", o.ex, o.err)
			}
		})
	}

	t.Run("a sink that stops early leaves the connection closed", func(t *testing.T) {
		p, _, c := rig(t)
		done := withSink(t.Context(), c, getOf("/redfish/v1/"), func(_ *Response, body io.Reader, kept *bytes.Buffer) error {
			_, err := io.CopyN(kept, body, 1)
			return err
		})
		conn, br := p.next(t, done)
		receive(t, br)
		peerSends(t, conn, plainOK)
		if o := await(t, done); o.err != nil || string(o.body) != "{" {
			t.Fatalf("Do = %q, %v; want the byte the sink took and no error", o.body, o.err)
		}
		closedByClient(t, br)
	})

	t.Run("a sink's error ends the exchange with it, the head returned", func(t *testing.T) {
		p, _, c := rig(t)
		boom := errors.New("disk full")
		done := withSink(t.Context(), c, getOf("/redfish/v1/"), func(*Response, io.Reader, *bytes.Buffer) error { return boom })
		conn, br := p.next(t, done)
		receive(t, br)
		peerSends(t, conn, plainOK)
		if o := await(t, done); !errors.Is(o.err, boom) || o.resp == nil || o.resp.Status != 200 {
			t.Fatalf("Do = %+v, %v; want the head and the sink's error", o.resp, o.err)
		}
		closedByClient(t, br)
	})

	t.Run("the timeout covers the body: one that stalls ends the exchange, the head and the bytes kept", func(t *testing.T) {
		p, clk, c := rig(t)
		c.Timeout = 30 * time.Second
		came := make(chan struct{})
		done := withSink(t.Context(), c, getOf("/redfish/v1/"), func(_ *Response, body io.Reader, kept *bytes.Buffer) error {
			b := make([]byte, 1)
			for {
				n, err := body.Read(b)
				kept.Write(b[:n])
				if kept.Len() == 3 && n > 0 {
					close(came)
				}
				if err != nil {
					return err
				}
			}
		})
		conn, br := p.next(t, done)
		receive(t, br)
		peerSends(t, conn, "HTTP/1.1 200 OK\r\nContent-Length: 10\r\n\r\nabc")
		armed(t, clk)
		select { // the timeout must fire with the body stalled, not before the head is read
		case <-came:
		case <-time.After(failsafe):
			t.Fatal("the body's first bytes never reached the sink")
		}
		clk.Advance(30 * time.Second)
		if o := await(t, done); !errors.Is(o.err, ErrTimeout) || o.resp == nil || string(o.body) != "abc" {
			t.Fatalf("Do = %+v, %q, %v; want the head, abc and ErrTimeout", o.resp, o.body, o.err)
		}
		closedByClient(t, br)
	})

	t.Run("a body cut short returns the head, the bytes that came, and the error", func(t *testing.T) {
		p, _, c := rig(t)
		done := inBackground(t.Context(), c, getOf("/redfish/v1/"))
		conn, br := p.next(t, done)
		receive(t, br)
		peerSends(t, conn, "HTTP/1.1 200 OK\r\nContent-Length: 10\r\n\r\nabc")
		conn.Close()
		if o := await(t, done); !errors.Is(o.err, io.ErrUnexpectedEOF) || o.resp == nil || string(o.body) != "abc" {
			t.Fatalf("Do = %+v, %q, %v; want the head, abc and io.ErrUnexpectedEOF", o.resp, o.body, o.err)
		}
	})

	const stating = "HTTP/1.1 503 Service Unavailable\r\nContent-Length: 40\r\n\r\n"
	t.Run("an answer to HEAD states a length and has no body, and the connection goes on", func(t *testing.T) {
		p, _, c := rig(t)
		head := getOf("/redfish/v1/")
		head.Method = "HEAD"
		o, conn, br := answered(t, p, c, head, stating)
		if o.err != nil || o.resp == nil || o.resp.Status != 503 || len(o.body) != 0 {
			t.Fatalf("Do = %+v, %q, %v; want the head, no body and no error", o.resp, o.body, o.err)
		}
		if o := answeredOn(t, c, conn, br, getOf("/redfish/v1/Systems"), plainOK); o.err != nil || !o.ex.Reused ||
			string(o.body) != "{}" {
			t.Fatalf("the GET after = %+v, %q, %v; want {} over the same connection", o.ex, o.body, o.err)
		}
	})

	t.Run("the same head to a GET promises a body that never comes", func(t *testing.T) {
		p, _, c := rig(t)
		done := inBackground(t.Context(), c, getOf("/redfish/v1/"))
		conn, br := p.next(t, done)
		receive(t, br)
		peerSends(t, conn, stating)
		conn.Close()
		if o := await(t, done); !errors.Is(o.err, io.ErrUnexpectedEOF) || o.resp == nil {
			t.Fatalf("Do = %+v, %v; want the head and io.ErrUnexpectedEOF", o.resp, o.err)
		}
	})
}

// source counts the reads made of it.
type source struct {
	r     io.Reader
	reads int
}

func (s *source) Read(p []byte) (int, error) {
	s.reads++
	return s.r.Read(p)
}

func TestCapped(t *testing.T) {
	for name, c := range map[string]struct {
		src  io.Reader
		left int64
		want string
	}{
		"a body that ends within the cap": {strings.NewReader("abc"), 8, "abc"},
		"a body over the cap":             {strings.NewReader("abcdef"), 3, "abc"},
		"a body that fails": {io.MultiReader(strings.NewReader("ab"), iotest.ErrReader(io.ErrUnexpectedEOF)), 8,
			"ab"},
	} {
		t.Run(name+": ends cleanly, then reads the source no more", func(t *testing.T) {
			src := &source{r: c.src}
			body := &capped{r: src, left: c.left}
			got, err := io.ReadAll(body)
			if err != nil || string(got) != c.want {
				t.Fatalf("read %q, %v; want %q and a clean end", got, err, c.want)
			}
			reads := src.reads
			if n, err := body.Read(make([]byte, 8)); n != 0 || err != io.EOF || src.reads != reads {
				t.Fatalf("a read past the end = %d, %v with %d more source reads; want 0, io.EOF and none", n, err,
					src.reads-reads)
			}
		})
	}
}

// endless writes head, then chunk over and over until a write fails, and returns that failure.
func endless(c net.Conn, head, chunk string) error {
	if _, err := io.WriteString(c, head); err != nil {
		return err
	}
	b := []byte(chunk)
	for {
		if _, err := c.Write(b); err != nil {
			return err
		}
	}
}

func selfSigned(t *testing.T) tls.Certificate {
	t.Helper()
	cert, err := tlscert.SelfSigned(x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "bmc.example"},
		NotBefore: epoch.Add(-time.Hour), NotAfter: epoch.Add(24 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	return cert
}
