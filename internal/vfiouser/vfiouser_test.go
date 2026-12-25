// SPDX-License-Identifier: BSD-3-Clause

package vfiouser

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"syscall"
	"testing"

	"github.com/sineferro/roost/testing/testkit"
)

// message is one of the protocol's, as a client sends it.
func message(command uint16, flags uint32, body ...uint32) []byte {
	le := binary.LittleEndian
	b := le.AppendUint16(le.AppendUint16(nil, 7), command)
	b = le.AppendUint32(b, uint32(headSize+4*len(body))) //nolint:gosec // a test's few words
	b = le.AppendUint32(le.AppendUint32(b, flags), 0)
	return append(b, words(body...)...)
}

// answered is the error and the body that d answers the one message with.
func answered(t *testing.T, d *Device, m []byte) (uint32, []byte) {
	t.Helper()
	ours, theirs := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- d.Serve(theirs) }()
	go func() { _, _ = ours.Write(m) }()
	var head [headSize]byte
	_, err := io.ReadFull(ours, head[:])
	testkit.Must(t, err)
	le := binary.LittleEndian
	body := make([]byte, le.Uint32(head[4:])-headSize)
	_, err = io.ReadFull(ours, body)
	testkit.Must(t, err)
	ours.Close()
	testkit.Must(t, <-done)
	fault := le.Uint32(head[12:])
	if !bytes.Equal(head[:4], m[:4]) || le.Uint32(head[8:]) != map[bool]uint32{true: 1, false: 0x21}[fault == 0] {
		t.Errorf("the answer to % x is headed % x", m, head)
	}
	return fault, body
}

func TestServe(t *testing.T) {
	d := Endpoint(0xfff1, 1, 0xff0000)
	d.Memory = 1 << 12
	ones := []uint32{0xffffffff, 0xffffffff}
	for name, c := range map[string]struct {
		message []byte
		fault   uint32
		want    []uint32
	}{
		"the device":                  {message(4, 0, 16, 0, 0, 0), 0, []uint32{16, 3, 9, 3}},
		"the configuration space":     {message(5, 0, 32, 0, 7, 0, 0, 0, 0, 0), 0, []uint32{32, 3, 7, 0, 4096, 0, 0, 0}},
		"the memory":                  {message(5, 0, 32, 0, 0, 0, 0, 0, 0, 0), 0, []uint32{32, 3, 0, 0, 4096, 0, 0, 0}},
		"a range that it lacks":       {message(5, 0, 32, 0, 1, 0, 0, 0, 0, 0), 0, []uint32{32, 0, 1, 0, 0, 0, 0, 0}},
		"a region that no device has": {message(5, 0, 32, 0, 9, 0, 0, 0, 0, 0), 95, nil},
		"a read of the numbers":       {message(9, 0, 0, 0, 7, 4), 0, []uint32{0, 0, 7, 4, 0x0001fff1}},
		"a read of the class":         {message(9, 0, 8, 0, 7, 4), 0, []uint32{8, 0, 7, 4, 0xff000000}},
		"a read of the memory":        {message(9, 0, 0, 0, 0, 4), 0, []uint32{0, 0, 0, 4, 0}},
		"a read past the end":         {message(9, 0, 4094, 0, 7, 4), 95, nil},
		"a read far past the end":     {message(9, 0, ones[0], ones[1], 7, 4), 95, nil},
		"a read of the status":        {message(9, 0, 4, 0, 7, 4), 0, []uint32{4, 0, 7, 4, 0x00100000}},
		"a read of the capability":    {message(9, 0, 0x40, 0, 7, 4), 0, []uint32{0x40, 0, 7, 4, 0x00020010}},
		"a write":                     {message(10, 0, 4, 0, 7, 4, 6), 0, []uint32{4, 0, 7, 4}},
		"a map of the guest's memory": {message(2, 0), 0, nil},
		"a reset":                     {message(13, 0), 0, nil},
		"a command that it has not":   {message(16, 0), 95, nil},
		"a read that says too little": {message(9, 0, 0), 95, nil},
		"a region that is not said":   {message(5, 0, 32), 95, nil},
	} {
		if fault, body := answered(t, d, c.message); fault != c.fault || !bytes.Equal(body, words(c.want...)) {
			t.Errorf("%s: fault %d and % x, want %d and % x", name, fault, body, c.fault, words(c.want...))
		}
	}
}

// A device with more memory than a message holds is read a message at a time.
func TestReadTooLong(t *testing.T) {
	d := &Device{Memory: 1 << 30}
	if fault, body := answered(t, d, message(9, 0, 0, 0, 0, 1<<21)); fault != 95 || len(body) != 0 {
		t.Errorf("fault %d and %d bytes", fault, len(body))
	}
}

// A client hears nothing of what it wants no answer to, and one that sends no message of the protocol is left.
func TestStream(t *testing.T) {
	d := Endpoint(0xfff1, 1, 0xff0000)
	if fault, body := answered(t, d, message(1, 0, 0)); fault != 0 || string(body) != "\x00\x00\x00\x00{}\x00" {
		t.Errorf("the version: fault %d and %q", fault, body)
	}
	var out bytes.Buffer
	posted, reset := message(10, 0x10, 4, 0, 7, 4, 6), message(13, 0)
	err := d.Serve(&stream{in: bytes.NewReader(append(posted, reset...)), out: &out})
	if err != nil || out.Len() != headSize || !bytes.Equal(out.Bytes()[:4], reset[:4]) {
		t.Errorf("a posted write and a reset are answered with % x, %v; want the reset's answer alone", out.Bytes(), err)
	}
	for name, c := range map[string]struct {
		in   []byte
		want error
	}{
		"a size below the head's":      {[]byte{0, 0, 1, 0, 15, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}, ErrMessage},
		"a size above any":             {[]byte{0, 0, 1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0}, ErrMessage},
		"a head that breaks off":       {reset[:9], io.ErrUnexpectedEOF},
		"a message that ends too soon": {posted[:20], io.ErrUnexpectedEOF},
		"a head without its body":      {posted[:headSize], io.ErrUnexpectedEOF},
	} {
		if err := d.Serve(&stream{in: bytes.NewReader(c.in), out: io.Discard}); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
}

type stream struct {
	net.Conn
	in  io.Reader
	out io.Writer
}

func (s *stream) Read(b []byte) (int, error)  { return s.in.Read(b) }
func (s *stream) Write(b []byte) (int, error) { return s.out.Write(b) }

// What comes with a message, such as the guest's memory, is let go as the message is read: the system counts what waits against
// all of the user's programs.
func TestDescriptorsLetGo(t *testing.T) {
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	testkit.Must(t, err)
	f := os.NewFile(uintptr(fds[0]), "server")
	c, err := net.FileConn(f)
	testkit.Must(t, err)
	f.Close()
	go func() { _ = new(Device).Serve(c); c.Close() }()
	r, w, err := os.Pipe()
	testkit.Must(t, err)
	defer r.Close()
	testkit.Must(t, syscall.Sendmsg(fds[1], message(2, 0), syscall.UnixRights(int(w.Fd())), nil, 0))
	w.Close()
	if b, err := io.ReadAll(r); err != nil || len(b) != 0 { // which ends once nobody has the other end
		t.Errorf("read %q, %v", b, err)
	}
	syscall.Close(fds[1])
}

func FuzzServe(f *testing.F) {
	for _, m := range [][]byte{message(1, 0, 0), message(5, 0, 32, 0, 7, 0, 0, 0, 0, 0), message(9, 0, 0, 0, 7, 4),
		message(9, 0, 0xffffffff, 0xffffffff, 7, 0xffffffff), message(10, 0x10, 4, 0, 7, 4, 6)} {
		f.Add(m)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		s := &stream{in: bytes.NewReader(b), out: io.Discard}
		if err := Endpoint(0xfff1, 1, 0xff0000).Serve(s); err != nil && !errors.Is(err, ErrMessage) &&
			!errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("Serve = %v", err)
		}
	})
}
