// SPDX-License-Identifier: BSD-3-Clause

package wire

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

// relayPlanted is what a hostile peer puts where a refusal might quote it.
const relayPlanted = "QUOTED-BY-THE-PEER"

const chunkedAnswer = "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\nContent-Type: application/json\r\n\r\n" +
	"7;ext=1\r\n{\"a\":1}\r\n3\r\n,\"b\r\n00a \r\n\":\"xyzwv\"}\r\n0\r\nX-Trailer: t\r\n\r\n"

// relayOne relays one response from br, reading its body whole, and returns what it decoded.
func relayOne(t *testing.T, br *bufio.Reader, raw io.Writer, method string) (*Incoming, []byte) {
	t.Helper()
	in, err := RelayResponse(br, raw, method)
	if err != nil {
		t.Fatalf("RelayResponse: %v", err)
	}
	if in == nil || in.Head == nil || in.Body == nil {
		t.Fatalf("RelayResponse gave %+v", in)
	}
	body, err := io.ReadAll(in.Body)
	if err != nil {
		t.Fatalf("reading the body: %v", err)
	}
	return in, body
}

func TestRelayResponse(t *testing.T) {
	t.Run("a chunked answer with odd sizes, an extension and a trailer is copied byte for byte and decoded", func(t *testing.T) {
		next := "HTTP/1.1 204 No Content\r\n\r\n"
		br := bufio.NewReader(strings.NewReader(chunkedAnswer + next))
		var raw bytes.Buffer
		in, body := relayOne(t, br, &raw, "GET")
		if raw.String() != chunkedAnswer {
			t.Errorf("copied\n%q\nwant\n%q", raw.String(), chunkedAnswer)
		}
		if string(body) != `{"a":1},"b":"xyzwv"}` {
			t.Errorf("decoded %q", body)
		}
		if got := in.Trailers(); len(got) != 1 || got[0].Name != "X-Trailer" || got[0].Value != "t" {
			t.Errorf("trailers %+v", got)
		}
		raw.Reset()
		if in, _ := relayOne(t, br, &raw, "GET"); in.Head.Status != 204 || raw.String() != next {
			t.Errorf("the next answer on the connection: %d, %q", in.Head.Status, raw.String())
		}
	})
	t.Run("interim answers are kept and copied ahead of the final one", func(t *testing.T) {
		answer := "HTTP/1.1 100 Continue\r\n\r\nHTTP/1.1 102 Processing\r\nX-A: 1\r\n\r\nHTTP/1.1 201 Created\r\n" +
			"Content-Length: 2\r\n\r\n{}"
		var raw bytes.Buffer
		in, body := relayOne(t, bufio.NewReader(strings.NewReader(answer)), &raw, "POST")
		if raw.String() != answer || string(body) != "{}" || in.Head.Status != 201 || len(in.Interim) != 2 ||
			in.Interim[0].Status != 100 || in.Interim[1].Status != 102 || len(in.Interim[1].Headers) != 1 {
			t.Errorf("relayed %+v, %q, copied %q", in, body, raw.String())
		}
	})
	t.Run("eight interim answers pass, a ninth is refused with nothing of it copied", func(t *testing.T) {
		eight := strings.Repeat("HTTP/1.1 102 Processing\r\n\r\n", 8)
		final := "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok"
		var raw bytes.Buffer
		if in, _ := relayOne(t, bufio.NewReader(strings.NewReader(eight+final)), &raw, "GET"); len(in.Interim) != 8 ||
			raw.String() != eight+final {
			t.Errorf("eight interim answers: kept %d, copied %q", len(in.Interim), raw.String())
		}
		raw.Reset()
		_, err := RelayResponse(bufio.NewReader(strings.NewReader(eight+"HTTP/1.1 103 Early Hints\r\n\r\n"+final)), &raw, "GET")
		if !errors.Is(err, ErrMalformed) || raw.String() != eight {
			t.Errorf("a ninth: %v, copied %q; want ErrMalformed and the eight alone", err, raw.String())
		}
	})
	t.Run("an answer to HEAD has no body whatever its length says, and the next answer follows", func(t *testing.T) {
		head := "HTTP/1.1 200 OK\r\nContent-Length: 431\r\n\r\n"
		next := "HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\n\r\n"
		br := bufio.NewReader(strings.NewReader(head + next))
		var raw bytes.Buffer
		if _, body := relayOne(t, br, &raw, "HEAD"); len(body) != 0 || raw.String() != head {
			t.Errorf("decoded %q, copied %q", body, raw.String())
		}
		raw.Reset()
		if in, _ := relayOne(t, br, &raw, "GET"); in.Head.Status != 404 || raw.String() != next {
			t.Errorf("the next answer: copied %q", raw.String())
		}
	})
	t.Run("a body to the end of the stream is copied whole, and closes the connection", func(t *testing.T) {
		answer := "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\n\r\ndata: 1\n\ndata: 2\n\n"
		var raw bytes.Buffer
		in, body := relayOne(t, bufio.NewReader(strings.NewReader(answer)), &raw, "GET")
		if raw.String() != answer || string(body) != "data: 1\n\ndata: 2\n\n" || !in.Close {
			t.Errorf("copied %q, decoded %q, close %v", raw.String(), body, in.Close)
		}
	})
	for name, answer := range map[string]string{
		"a header line with no colon": "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n" + relayPlanted + "\r\n\r\nok",
		"a bad status line":           "HTTP/1.1 2000 " + relayPlanted + "\r\n\r\n",
		"two Content-Lengths": "HTTP/1.1 200 OK\r\nContent-Length: 2\r\nContent-Length: 3\r\nX: " + relayPlanted +
			"\r\n\r\nok",
		"a coding other than chunked": "HTTP/1.1 200 OK\r\nTransfer-Encoding: gzip\r\nX: " + relayPlanted + "\r\n\r\n",
		"a head cut short":            "HTTP/1.1 200 OK\r\nX: " + relayPlanted,
		"an interim then a bad final": "HTTP/1.1 100 Continue\r\n\r\nHTTP/1.1 200 OK\r\n" + relayPlanted + "\r\n\r\n",
	} {
		t.Run("a head it cannot frame is refused, nothing of it copied: "+name, func(t *testing.T) {
			var raw bytes.Buffer
			_, err := RelayResponse(bufio.NewReader(strings.NewReader(answer)), &raw, "GET")
			if err == nil {
				t.Fatal("RelayResponse took it")
			}
			if name != "a head cut short" && !errors.Is(err, ErrMalformed) {
				t.Errorf("error %v, want ErrMalformed", err)
			}
			if strings.Contains(err.Error(), relayPlanted) {
				t.Errorf("the refusal quotes the answer: %v", err)
			}
			interimOnly := name == "an interim then a bad final" && raw.String() == "HTTP/1.1 100 Continue\r\n\r\n"
			if raw.Len() != 0 && !interimOnly {
				t.Errorf("copied %q of a head it refused", raw.String())
			}
			good := "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok"
			var again bytes.Buffer
			if _, body := relayOne(t, bufio.NewReader(strings.NewReader(good)), &again, "GET"); again.String() != good ||
				string(body) != "ok" {
				t.Errorf("a good answer after it: copied %q, decoded %q", again.String(), body)
			}
		})
	}
	t.Run("a bad chunk size copies the head alone, and the body read fails without quoting it", func(t *testing.T) {
		head := "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n"
		var raw bytes.Buffer
		in, err := RelayResponse(bufio.NewReader(strings.NewReader(head+"zz"+relayPlanted+"\r\nabc\r\n")), &raw, "GET")
		if err != nil {
			t.Fatalf("the head is good: %v", err)
		}
		_, err = io.ReadAll(in.Body)
		if !errors.Is(err, ErrMalformed) || strings.Contains(err.Error(), relayPlanted) {
			t.Errorf("reading the body: %v, want ErrMalformed without the bytes", err)
		}
		if raw.String() != head {
			t.Errorf("copied %q, want the head alone", raw.String())
		}
	})
}

func TestWriteRequestHead(t *testing.T) {
	t.Run("the request line and exactly its header lines, raw where given, then the blank line", func(t *testing.T) {
		var b bytes.Buffer
		r := &Request{Method: "POST", Target: "/redfish/v1/UpdateService/upload?x=%2F", Proto: "HTTP/1.1", Headers: []Header{
			{Name: "Host", Value: "bmc.example"}, {Name: "x-dup", Value: "1"}, {Name: "X-Dup", Value: "2"},
			{Name: "X-Spaced", Value: "padded", Raw: "X-Spaced:   padded  "}, {Name: "X-Obs", Value: "caf\xe9"},
			{Name: "Content-Length", Value: "5"}}, Body: strings.NewReader("never")}
		if err := WriteRequestHead(&b, r); err != nil {
			t.Fatal(err)
		}
		want := "POST /redfish/v1/UpdateService/upload?x=%2F HTTP/1.1\r\nHost: bmc.example\r\nx-dup: 1\r\nX-Dup: 2\r\n" +
			"X-Spaced:   padded  \r\nX-Obs: caf\xe9\r\nContent-Length: 5\r\n\r\n"
		if b.String() != want {
			t.Errorf("wrote\n%q\nwant\n%q", b.String(), want)
		}
	})
	for name, r := range map[string]*Request{
		"a control byte in a value": {Method: "GET", Target: "/", Proto: "HTTP/1.1",
			Headers: []Header{{Name: "X", Value: "a\rb"}}},
		"a method that is no token": {Method: "GE T", Target: "/", Proto: "HTTP/1.1"},
		"a raw line that is no header": {Method: "GET", Target: "/", Proto: "HTTP/1.1",
			Headers: []Header{{Name: "X", Value: "v", Raw: "no colon"}}},
		"a target holding a space": {Method: "GET", Target: "/a b", Proto: "HTTP/1.1"},
	} {
		t.Run("refused, writing nothing: "+name, func(t *testing.T) {
			var b bytes.Buffer
			if err := WriteRequestHead(&b, r); !errors.Is(err, ErrMalformed) || b.Len() != 0 {
				t.Errorf("WriteRequestHead: %v, wrote %d bytes; want ErrMalformed and nothing", err, b.Len())
			}
			good := &Request{Method: "GET", Target: "/", Proto: "HTTP/1.1"}
			if err := WriteRequestHead(&b, good); err != nil || b.String() != "GET / HTTP/1.1\r\n\r\n" {
				t.Errorf("a good request after it: %v, %q", err, b.String())
			}
		})
	}
}

// onlyReader hands out at most n bytes a read, so a relay is seen to work across any split.
type onlyReader struct {
	r io.Reader
	n int
}

func (o *onlyReader) Read(p []byte) (int, error) {
	if len(p) > o.n {
		p = p[:o.n]
	}
	return o.r.Read(p)
}

func FuzzRelayResponse(f *testing.F) {
	f.Add([]byte(chunkedAnswer), "GET", 3)
	f.Add([]byte("HTTP/1.1 100 Continue\r\n\r\nHTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\n{}"), "POST", 1)
	f.Add([]byte("HTTP/1.1 200 OK\r\nContent-Length: 431\r\n\r\n"), "HEAD", 7)
	f.Add([]byte("HTTP/1.1 200 OK\r\n\r\nto the end"), "GET", 2)
	f.Add([]byte("HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\nzz"+relayPlanted+"\r\n"), "GET", 5)
	f.Add([]byte("HTTP/1.1 200 OK\r\nContent-Length: 2\r\n"+relayPlanted+"\r\n\r\nok"), "GET", 4)
	f.Fuzz(func(t *testing.T, data []byte, method string, split int) {
		if split < 1 || split > 1<<16 {
			split = 1
		}
		relay := func(n int) ([]byte, []byte, error) {
			var raw bytes.Buffer
			in, err := RelayResponse(bufio.NewReader(&onlyReader{bytes.NewReader(data), n}), &raw, method)
			var body []byte
			if err == nil {
				body, err = io.ReadAll(in.Body)
			}
			return raw.Bytes(), body, err
		}
		raw, body, err := relay(split)
		if string(data) == chunkedAnswer && method == "GET" && (err != nil || len(body) == 0) {
			t.Fatalf("the chunked seed: %v", err)
		}
		if !bytes.HasPrefix(data, raw) {
			t.Fatalf("copied bytes the peer did not send:\n%q", raw)
		}
		if err != nil && bytes.Contains(data, []byte(relayPlanted)) && strings.Contains(err.Error(), relayPlanted) {
			t.Fatalf("the refusal quotes the answer: %v", err)
		}
		if len(body) > len(raw) {
			t.Fatalf("decoded %d bytes from %d copied", len(body), len(raw))
		}
		whole, wholeBody, wholeErr := relay(1 << 16)
		if !bytes.Equal(raw, whole) || !bytes.Equal(body, wholeBody) || (err == nil) != (wholeErr == nil) {
			t.Fatalf("reads of %d bytes relayed %q (%v), whole reads %q (%v)", split, raw, err, whole, wholeErr)
		}
	})
}
