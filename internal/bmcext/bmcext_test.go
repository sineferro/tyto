// SPDX-License-Identifier: BSD-3-Clause

package bmcext

import (
	"bytes"
	"errors"
	"io"
	"testing"
)

// streams are byte streams and the frames, or the error, that each reads as, in order.
var streams = []struct {
	name string
	in   []byte
	want []Frame
	errs []error
}{
	{"message", []byte{1, 2, 3, endMessage}, []Frame{{Data: []byte{1, 2, 3}}}, []error{nil}},
	{"command", []byte{0xff, 1, endCommand}, []Frame{{Command: true, Data: []byte{0xff, 1}}}, []error{nil}},
	{"two frames", []byte{1, endMessage, 2, endCommand}, []Frame{{Data: []byte{1}}, {Command: true, Data: []byte{2}}},
		[]error{nil, nil}},
	{"escaped markers", []byte{escape, endMessage | escaped, escape, endCommand | escaped, escape, escape | escaped, endMessage},
		[]Frame{{Data: []byte{endMessage, endCommand, escape}}}, []error{nil}},
	{"empty frame", []byte{endMessage}, []Frame{{}}, []error{nil}},
	{"ends in an escape", []byte{1, escape, endMessage, 2, endMessage}, []Frame{{}, {Data: []byte{2}}},
		[]error{ErrFrame, nil}},
}

func TestReader(t *testing.T) {
	for _, c := range streams {
		t.Run(c.name, func(t *testing.T) {
			r := NewReader(bytes.NewReader(c.in))
			for i, want := range c.want {
				got, err := r.Next()
				if !errors.Is(err, c.errs[i]) {
					t.Fatalf("frame %d: error %v, want %v", i, err, c.errs[i])
				}
				if c.errs[i] == nil && (got.Command != want.Command || !bytes.Equal(got.Data, want.Data)) {
					t.Errorf("frame %d: %+v, want %+v", i, got, want)
				}
			}
			if _, err := r.Next(); !errors.Is(err, io.EOF) {
				t.Errorf("after the frames: %v", err)
			}
		})
	}
}

func TestReaderBound(t *testing.T) {
	in := append(bytes.Repeat([]byte{7}, MaxFrame+1), endMessage, 9, endMessage)
	r := NewReader(bytes.NewReader(in))
	if _, err := r.Next(); !errors.Is(err, ErrTooLong) {
		t.Fatalf("a frame over the bound: %v", err)
	}
	if f, err := r.Next(); err != nil || !bytes.Equal(f.Data, []byte{9}) {
		t.Errorf("the frame after it: %+v, %v", f, err)
	}
	at := append(bytes.Repeat([]byte{7}, MaxFrame), endMessage)
	if f, err := NewReader(bytes.NewReader(at)).Next(); err != nil || len(f.Data) != MaxFrame {
		t.Errorf("a frame at the bound: %d bytes, %v", len(f.Data), err)
	}
}

func TestMessage(t *testing.T) {
	for _, body := range [][]byte{{0x18, 1}, {0x1c, 1, 0, 0xa0, 0xa1, 0xaa}, bytes.Repeat([]byte{0xaa}, MaxMessage)} {
		m := Message{ID: 0xa0, Body: body}
		raw := Append(nil, m.Frame())
		f, err := NewReader(bytes.NewReader(raw)).Next()
		if err != nil {
			t.Fatalf("read back: %v", err)
		}
		got, err := Parse(f.Data)
		if err != nil || got.ID != m.ID || !bytes.Equal(got.Body, m.Body) {
			t.Errorf("round trip of %x: %+v, %v", body, got, err)
		}
	}
}

func TestParse(t *testing.T) {
	good := Message{ID: 3, Body: []byte{0x18, 1}}.Frame().Data
	bad := append(bytes.Clone(good[:len(good)-1]), good[len(good)-1]+1)
	for _, c := range []struct {
		name string
		in   []byte
		want error
	}{{"sound", good, nil}, {"checksum", bad, ErrChecksum}, {"short", good[:3], ErrShort}, {"empty", nil, ErrShort}} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := Parse(c.in); !errors.Is(err, c.want) {
				t.Errorf("error %v, want %v", err, c.want)
			}
		})
	}
}

func FuzzReader(f *testing.F) {
	for _, c := range streams {
		f.Add(c.in)
	}
	f.Add(Append(nil, Message{ID: 1, Body: []byte{0x18, 1}}.Frame()))
	f.Fuzz(func(t *testing.T, in []byte) {
		r := NewReader(bytes.NewReader(in))
		for {
			fr, err := r.Next()
			switch {
			case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
				return
			case errors.Is(err, ErrFrame), errors.Is(err, ErrTooLong):
				continue
			case err != nil:
				t.Fatalf("error %v", err)
			}
			if len(fr.Data) > MaxFrame {
				t.Fatalf("a frame of %d bytes", len(fr.Data))
			}
			again, err := NewReader(bytes.NewReader(Append(nil, fr))).Next()
			if err != nil || again.Command != fr.Command || !bytes.Equal(again.Data, fr.Data) {
				t.Fatalf("frame %+v read back as %+v, %v", fr, again, err)
			}
			if m, err := Parse(fr.Data); err == nil && !bytes.Equal(m.Frame().Data, fr.Data) {
				t.Fatalf("message %+v does not frame back", m)
			}
		}
	})
}
