// SPDX-License-Identifier: BSD-3-Clause

package emutest

import (
	"bufio"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sineferro/tyto/emulated/gdbport"
)

// Port is the debug port of an emulated machine as a test plays it: it takes each command and keeps the words written.
type Port struct {
	// Writes are the words of each connection that detached, in the order they were written.
	Writes chan []gdbport.Word
	// Muted is sent to when a packet was taken and not answered.
	Muted chan struct{}
	// Closed is sent to when a connection has ended.
	Closed chan struct{}

	mu   sync.Mutex
	mute bool
	held chan struct{} // closed once a connection is held before the answer to its first write
	free chan struct{} // closed to let it go on
}

// NewPort listens at the socket at path until the test ends.
func NewPort(t testing.TB, path string) *Port {
	t.Helper()
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	p := &Port{Writes: make(chan []gdbport.Word, 64), Muted: make(chan struct{}, 64), Closed: make(chan struct{}, 64)}
	var conns sync.Map
	t.Cleanup(func() {
		ln.Close()
		conns.Range(func(c, _ any) bool { c.(net.Conn).Close(); return true })
	})
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			conns.Store(c, nil)
			go p.serve(c)
		}
	}()
	return p
}

// Mute has every connection from now on answered nothing.
func (p *Port) Mute() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.mute = true
}

// Hold has the next connection wait before its first write is answered: held is closed once one does, and release lets it go.
func (p *Port) Hold() (held <-chan struct{}, release func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	h, f := make(chan struct{}), make(chan struct{})
	p.held, p.free = h, f
	return h, func() { close(f) }
}

func (p *Port) serve(c net.Conn) {
	defer func() {
		c.Close()
		select {
		case p.Closed <- struct{}{}:
		default:
		}
	}()
	r := bufio.NewReader(c)
	var words []gdbport.Word
	for {
		if b, err := r.ReadByte(); err != nil {
			return
		} else if b != '$' {
			continue
		}
		body, err := r.ReadString('#')
		if err != nil {
			return
		}
		sum := make([]byte, 2)
		if _, err := r.Read(sum); err != nil {
			return
		}
		body = strings.TrimSuffix(body, "#")
		if got, err := strconv.ParseUint(string(sum), 16, 8); err != nil || byte(got) != checksum(body) {
			return
		}
		p.mu.Lock()
		mute, held, free := p.mute, p.held, p.free
		if strings.HasPrefix(body, "M") {
			p.held, p.free = nil, nil
		}
		p.mu.Unlock()
		if mute {
			p.Muted <- struct{}{}
			continue
		}
		reply := "OK"
		switch {
		case body == "?":
			reply = "T05thread:01;"
		case strings.HasPrefix(body, "M"):
			if held != nil {
				close(held)
				<-free
			}
			w, ok := word(body)
			if !ok {
				reply = "E01"
			}
			words = append(words, w)
		}
		if _, err := fmt.Fprintf(c, "+$%s#%02x", reply, checksum(reply)); err != nil {
			return
		}
		if body == "D" {
			p.Writes <- words
			words = nil
		}
	}
}

// word is the write an M command of four bytes asks for.
func word(body string) (gdbport.Word, bool) {
	at, data, ok := strings.Cut(strings.TrimPrefix(body, "M"), ",4:")
	a, err := strconv.ParseUint(at, 16, 32)
	b, herr := hex.DecodeString(data)
	if !ok || err != nil || herr != nil || len(b) != 4 {
		return gdbport.Word{}, false
	}
	return gdbport.Word{At: uint32(a), Value: binary.LittleEndian.Uint32(b)}, true
}

func checksum(s string) (sum byte) {
	for i := range len(s) {
		sum += s[i]
	}
	return sum
}
