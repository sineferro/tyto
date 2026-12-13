// SPDX-License-Identifier: BSD-3-Clause

package wire

import (
	"bufio"
	"io"
)

// Incoming is one response as RelayResponse reads it: its interim heads, its final head, and its body.
type Incoming struct {
	Interim []*Response
	Head    *Response
	// Body yields the decoded payload. Reading it copies the body's wire bytes, framing included, to the
	// relay's writer as they are read.
	Body io.Reader
	// Close says the peer ends the connection after this response.
	Close bool

	chunk *chunked
}

// Trailers are a chunked body's trailer fields, once Body has been read to its end.
func (in *Incoming) Trailers() []Header {
	if in.chunk == nil {
		return nil
	}
	return in.chunk.trailers
}

// RelayResponse reads one response to a request of method from br, past any interim ones, and copies
// its bytes to raw exactly as read: each head only once it is read whole and framed, each chunk-size
// line and trailer only once read whole, and body bytes as Body is read. A head it refuses writes
// nothing, and wraps ErrMalformed without quoting the bytes. No length the peer sends sizes memory.
func RelayResponse(br *bufio.Reader, raw io.Writer, method string) (*Incoming, error) {
	in, err := relay(br, raw, method)
	return in, inResponse(err)
}

func relay(br *bufio.Reader, raw io.Writer, method string) (*Incoming, error) {
	var interim []*Response
	for n := 0; ; n++ {
		line, err := readLine(br, n == 0)
		if err != nil {
			return nil, err
		}
		resp, proto, err := parseStatusLine(line)
		if err != nil {
			return nil, err
		}
		if resp.Headers, err = readFields(br, maxHead-len(line), nil); err != nil {
			return nil, err
		}
		head := rawLines(resp.Headers, line)
		if resp.Status < 200 {
			if n == maxInterim {
				return nil, malformed("more than %d interim responses", maxInterim)
			}
			if _, err := raw.Write(head); err != nil {
				return nil, err
			}
			interim = append(interim, resp)
			continue
		}
		framed, err := frame(br, resp, proto, method, raw)
		if err != nil {
			return nil, err
		}
		if _, err := raw.Write(head); err != nil {
			return nil, err
		}
		return &Incoming{Interim: interim, Head: resp, Body: framed.body, Close: framed.close, chunk: framed.chunk}, nil
	}
}

// WriteRequestHead writes r's request line, exactly its headers (Raw when set) and the blank line,
// adding nothing and ignoring r.Body, so a caller can stream the body after it. A request
// encodeRequest refuses is refused here too, writing nothing.
func WriteRequestHead(w io.Writer, r *Request) error {
	b, err := encodeHead(r)
	if err != nil {
		return within("request", err)
	}
	_, err = w.Write(b)
	return err
}
