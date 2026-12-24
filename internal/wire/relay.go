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
	in, interim, err := readFinal(br, raw, method)
	if err != nil {
		return nil, inResponse(err)
	}
	return &Incoming{Interim: interim, Head: in.resp, Body: in.body, Close: in.close, chunk: in.chunk}, nil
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
