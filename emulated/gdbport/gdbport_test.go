// SPDX-License-Identifier: BSD-3-Clause

package gdbport

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
)

// stub is a port that has its answers ready and keeps what it is sent.
type stub struct {
	answers *strings.Reader
	sent    bytes.Buffer
}

func (s *stub) Read(b []byte) (int, error)  { return s.answers.Read(b) }
func (s *stub) Write(b []byte) (int, error) { return s.sent.Write(b) }

const stop, ok = "+$T05thread:01;#07", "+$OK#9a"

func TestPoke(t *testing.T) {
	words := []Word{{At: 0x1e781010, Value: 2}, {At: 0x1e781000, Value: 0x14090a0b}}
	t.Run("the packets, in order, each acknowledged", func(t *testing.T) {
		s := &stub{answers: strings.NewReader(stop + ok + ok + ok + ok)}
		if err := Poke(s, words); err != nil {
			t.Fatal(err)
		}
		const want = "$?#3f+$Qqemu.PhyMemMode:1#77+$M1e781010,4:02000000#30+$M1e781000,4:0b0a0914#9e+$D#44+"
		if got := s.sent.String(); got != want {
			t.Errorf("sent %q, want %q", got, want)
		}
	})
	long := "+$" + strings.Repeat("a", maxReply+1) + "#00"
	for _, c := range []struct {
		name, answers string
		want          error
	}{
		{"a command the port refuses", stop + ok + "+$E01#a6" + ok + ok, ErrReply},
		{"a port that does not take physical addresses", stop + "+$#00" + ok + ok + ok, ErrReply},
		{"a checksum that does not hold", stop + "+$OK#9b" + ok + ok + ok, ErrReply},
		{"a packet asked to be sent again", "-" + stop + ok + ok + ok + ok, ErrReply},
		{"bytes that are no packet", "hello" + ok, ErrReply},
		{"a checksum that is no hex", stop + "+$OK#zz" + ok + ok + ok, ErrReply},
		{"a reply longer than any", stop + long, ErrReply},
		{"acknowledgements without end", strings.Repeat("+", maxReply+1) + stop + ok + ok + ok + ok, ErrReply},
		{"a port that answers nothing", "", io.EOF},
		{"a port that stops in a reply", stop + "+$OK", io.EOF},
		{"a port that does not answer the detach", stop + ok + ok + ok, io.EOF},
	} {
		t.Run(c.name+" fails", func(t *testing.T) {
			if err := Poke(&stub{answers: strings.NewReader(c.answers)}, words); !errors.Is(err, c.want) {
				t.Errorf("Poke = %v, want %v", err, c.want)
			}
		})
	}
}

func FuzzReply(f *testing.F) {
	for _, s := range []string{stop, ok, "+$#00", "+$OK#9b", "-", "hello", "+$OK#zz", "+$OK", strings.Repeat("+", maxReply+1)} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		got, err := reply(bufio.NewReader(bytes.NewReader(b)))
		if err != nil {
			if got != "" {
				t.Fatalf("a reply with its error %v", err)
			}
			return
		}
		framed := "$" + got + "#"
		if len(got) > maxReply || !strings.Contains(string(b), framed) || slices.Contains([]byte(got), '#') {
			t.Fatalf("a reply of %d bytes that the stream does not frame", len(got))
		}
	})
}
