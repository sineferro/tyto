// SPDX-License-Identifier: BSD-3-Clause

package mctp

import (
	"bytes"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

var start = time.Unix(1000, 0)

// pkt is a packet from address 0x10, EID 8, to EID 9 with the tag owner set; flags are 's' for SOM and 'e' for EOM.
func pkt(flags string, seq, tag uint8, payload ...byte) Frame {
	return Frame{Dest: 0x1d, Src: 0x10, Packet: Packet{DestEID: 9, SrcEID: 8, SOM: strings.Contains(flags, "s"),
		EOM: strings.Contains(flags, "e"), Seq: seq, TagOwner: true, Tag: tag, Payload: payload}}
}

// fill is n bytes of payload, the first of them the message type 1.
func fill(n int) []byte {
	b := bytes.Repeat([]byte{0xab}, n)
	b[0] = 1
	return b
}

type step struct {
	f     Frame
	after time.Duration // since the start
	want  []error
	body  int // the length of the message's body it completes, -1 for none
}

// classes are the drops the reassembler reports, each counted apart.
var classes = []error{ErrNoStart, ErrSequence, ErrRestart, ErrIdle, ErrBusy, ErrPacketSize, ErrTooLong, ErrTooMany,
	ErrIntegrity}

// stale reports whether the reassembler still refers to an assembly it dropped.
func stale(r *Reassembler) bool {
	return slices.ContainsFunc(r.open[len(r.open):cap(r.open)], func(a *assembly) bool { return a != nil })
}

func run(t *testing.T, r *Reassembler, steps []step) {
	t.Helper()
	for i, s := range steps {
		m, done, err := r.Add(s.f, start.Add(s.after))
		if len(s.want) == 0 && err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		for _, c := range classes {
			if errors.Is(err, c) != slices.Contains(s.want, c) {
				t.Fatalf("step %d: %v, want %v", i, err, s.want)
			}
		}
		if stale(r) {
			t.Fatalf("step %d: a dropped assembly is still referred to", i)
		}
		if done != (s.body >= 0) || done && len(m.Body) != s.body {
			t.Fatalf("step %d: done %v with %d bytes, want %d", i, done, len(m.Body), s.body)
		}
	}
}

// whole is a message of n bytes, type and all, in packets of size bytes.
func whole(n, size int) []step {
	var out []step
	for at, seq := 0, 0; at < n; at, seq = at+size, seq+1 {
		flags := ""
		if at == 0 {
			flags = "s"
		}
		if at+size >= n {
			flags += "e"
		}
		out = append(out, step{f: pkt(flags, uint8(seq%4), 1, fill(min(size, n-at))...), body: -1})
	}
	return out
}

func TestReassembly(t *testing.T) {
	t.Run("T-EMUC-134", func(t *testing.T) {
		t.Run("three packets across a sequence wrap", func(t *testing.T) {
			var r Reassembler
			first := append([]byte{1}, bytes.Repeat([]byte{2}, 63)...)
			run(t, &r, []step{
				{f: pkt("s", 2, 4, first...), body: -1},
				{f: pkt("", 3, 4, bytes.Repeat([]byte{3}, 64)...), body: -1},
			})
			m, done, err := r.Add(pkt("e", 0, 4, 4, 4), start)
			want := Message{Src: 0x10, SrcEID: 8, DestEID: 9, TagOwner: true, Tag: 4, Type: 1,
				Body: append(append(bytes.Repeat([]byte{2}, 63), bytes.Repeat([]byte{3}, 64)...), 4, 4)}
			if err != nil || !done || !reflect.DeepEqual(m, want) {
				t.Fatalf("got %+v, %v, %v", m, done, err)
			}
			if n, held := r.held(); n != 0 || held != 0 {
				t.Fatalf("still holds %d of %d bytes", n, held)
			}
		})
		t.Run("payload is copied", func(t *testing.T) {
			var r Reassembler
			buf := fill(64)
			run(t, &r, []step{{f: pkt("s", 0, 1, buf...), body: -1}})
			f := pkt("s", 0, 1, buf...)
			_, _, _ = r.Add(f, start)
			clear(f.Packet.Payload)
			m, done, err := r.Add(pkt("e", 1, 1, 9), start)
			if err != nil || !done || m.Type != 1 || m.Body[0] != 0xab {
				t.Fatalf("got %+v, %v, %v", m, done, err)
			}
		})
		cases := []struct {
			name  string
			steps []step
		}{
			{"sequence gap", []step{
				{f: pkt("s", 0, 1, fill(64)...), body: -1},
				{f: pkt("", 2, 1, fill(64)...), want: []error{ErrSequence}, body: -1},
				{f: pkt("e", 3, 1, 1), want: []error{ErrNoStart}, body: -1},
			}},
			{"repeated packet", []step{
				{f: pkt("s", 0, 1, fill(64)...), body: -1},
				{f: pkt("", 1, 1, fill(64)...), body: -1},
				{f: pkt("", 1, 1, fill(64)...), want: []error{ErrSequence}, body: -1},
			}},
			{"restart", []step{
				{f: pkt("s", 0, 1, fill(64)...), body: -1},
				{f: pkt("s", 2, 1, fill(64)...), want: []error{ErrRestart}, body: -1},
				{f: pkt("e", 3, 1, 1, 2), body: 65},
			}},
			{"restart by a whole message", []step{
				{f: pkt("s", 0, 1, fill(64)...), body: -1},
				{f: pkt("se", 0, 1, 1, 2), want: []error{ErrRestart}, body: 1},
				{f: pkt("e", 1, 1, 1), want: []error{ErrNoStart}, body: -1},
			}},
			{"middle without a start", []step{{f: pkt("", 1, 1, fill(64)...), want: []error{ErrNoStart}, body: -1}}},
			{"end without a start", []step{{f: pkt("e", 1, 1, 1), want: []error{ErrNoStart}, body: -1}}},
			{"another tag", []step{
				{f: pkt("s", 0, 1, fill(64)...), body: -1},
				{f: pkt("e", 1, 2, 1), want: []error{ErrNoStart}, body: -1},
				{f: pkt("e", 1, 1, 1), body: 64},
			}},
			{"just within a second", []step{
				{f: pkt("s", 0, 1, fill(64)...), body: -1},
				{f: pkt("", 1, 1, fill(64)...), after: 999 * time.Millisecond, body: -1},
				{f: pkt("e", 2, 1, 1), after: 1998 * time.Millisecond, body: 128},
			}},
			{"a second of silence", []step{
				{f: pkt("s", 0, 1, fill(64)...), body: -1},
				{f: pkt("e", 1, 1, 1), after: time.Second, want: []error{ErrIdle, ErrNoStart}, body: -1},
			}},
			{"an idle one gives its place up", []step{
				{f: pkt("s", 0, 1, fill(64)...), body: -1},
				{f: pkt("s", 0, 2, fill(64)...), after: 500 * time.Millisecond, body: -1},
				{f: pkt("s", 0, 3, fill(64)...), after: time.Second, want: []error{ErrIdle}, body: -1},
				{f: pkt("e", 1, 3, 1), after: time.Second, body: 64},
				{f: pkt("e", 1, 2, 1), after: time.Second, body: 64},
			}},
			{"a third at once", []step{
				{f: pkt("s", 0, 1, fill(64)...), body: -1},
				{f: pkt("s", 0, 2, fill(64)...), body: -1},
				{f: pkt("s", 0, 3, fill(64)...), want: []error{ErrBusy}, body: -1},
				{f: pkt("se", 0, 4, 1, 2), body: 1},
				{f: pkt("e", 1, 3, 1), want: []error{ErrNoStart}, body: -1},
				{f: pkt("e", 1, 1, 1), body: 64},
				{f: pkt("e", 1, 2, 1), body: 64},
			}},
			{"a last packet longer than the first", []step{
				{f: pkt("s", 0, 1, fill(64)...), body: -1},
				{f: pkt("e", 1, 1, fill(65)...), want: []error{ErrPacketSize}, body: -1},
				{f: pkt("e", 1, 1, 1), want: []error{ErrNoStart}, body: -1},
			}},
			{"an empty continuation", []step{
				{f: pkt("s", 0, 1, fill(64)...), body: -1},
				{f: pkt("", 1, 1), want: []error{ErrPacketSize}, body: -1},
				{f: pkt("e", 1, 1, 1), want: []error{ErrNoStart}, body: -1},
			}},
			{"integrity check asked", []step{
				{f: pkt("se", 0, 1, 0x81, 2), want: []error{ErrIntegrity}, body: -1},
				{f: pkt("s", 0, 1, append([]byte{0x81}, fill(63)...)...), want: []error{ErrIntegrity}, body: -1},
				{f: pkt("e", 1, 1, 1), want: []error{ErrNoStart}, body: -1},
			}},
			{"no message byte", []step{{f: pkt("se", 0, 1), want: []error{ErrPacketSize}, body: -1}}},
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) { run(t, &Reassembler{}, c.steps) })
		}
		t.Run("two sources keep their own assemblies", func(t *testing.T) {
			var r Reassembler
			other := func(f Frame) Frame { f.Packet.SrcEID = 10; return f }
			owned := func(f Frame) Frame { f.Packet.TagOwner = false; return f }
			for _, second := range []func(Frame) Frame{other, owned} {
				run(t, &r, []step{
					{f: pkt("s", 0, 1, fill(64)...), body: -1},
					{f: second(pkt("s", 2, 1, fill(70)...)), body: -1},
					{f: pkt("e", 1, 1, 1), body: 64},
					{f: second(pkt("e", 3, 1, 1)), body: 70},
				})
			}
		})
		t.Run("a null source is told apart by its address", func(t *testing.T) {
			var r Reassembler
			null := func(f Frame, src uint8) Frame { f.Packet.SrcEID, f.Src = 0, src; return f }
			run(t, &r, []step{
				{f: null(pkt("s", 0, 1, fill(64)...), 0x10), body: -1},
				{f: null(pkt("e", 1, 1, 1), 0x11), want: []error{ErrNoStart}, body: -1},
				{f: null(pkt("e", 1, 1, 1), 0x10), body: 64},
			})
		})
		for _, c := range []struct {
			name    string
			n, size int
			want    error
		}{
			{"2048 bytes", 2048, 64, nil},
			{"2049 bytes", 2049, 64, ErrTooLong},
			{"40 packets", 40, 1, nil},
			{"41 packets", 41, 1, ErrTooMany},
		} {
			t.Run(c.name, func(t *testing.T) {
				var r Reassembler
				steps := whole(c.n, c.size)
				last := &steps[len(steps)-1]
				if c.want == nil {
					last.body = c.n - 1
				} else {
					last.want = []error{c.want}
				}
				run(t, &r, steps)
				run(t, &r, []step{{f: pkt("e", uint8(len(steps)%4), 1, 1), want: []error{ErrNoStart}, body: -1}})
				if n, held := r.held(); n != 0 || held != 0 {
					t.Fatalf("still holds %d of %d bytes", n, held)
				}
			})
		}
	})
}

func TestPackets(t *testing.T) {
	t.Run("packets", func(t *testing.T) {
		m := Message{SrcEID: 9, DestEID: 8, Tag: 3, Type: 1, Body: bytes.Repeat([]byte{7}, 129)}
		got, err := m.Packets()
		head := Packet{DestEID: 8, SrcEID: 9, Tag: 3}
		a, b, c := head, head, head
		a.SOM, a.Payload = true, append([]byte{1}, bytes.Repeat([]byte{7}, 63)...)
		b.Seq, b.Payload = 1, bytes.Repeat([]byte{7}, 64)
		c.Seq, c.EOM, c.Payload = 2, true, []byte{7, 7}
		if err != nil || !reflect.DeepEqual(got, []Packet{a, b, c}) {
			t.Fatalf("got %+v, %v", got, err)
		}
		typed := Message{Type: 0x81}
		if got, err = typed.Packets(); err != nil || got[0].Payload[0] != 1 {
			t.Fatalf("the type byte: %+v, %v", got, err)
		}
		m.Body = make([]byte, 2047)
		got, err = m.Packets()
		if err != nil || len(got) != 32 || got[4].Seq != 0 || !got[31].EOM {
			t.Fatalf("%d packets, %v", len(got), err)
		}
		m.Body = make([]byte, 2048)
		if _, err = m.Packets(); !errors.Is(err, ErrTooLong) {
			t.Fatalf("err = %v", err)
		}
	})
}

// FuzzReassembly feeds packets cut from the input: a byte of flags, sequence and tag; a length; a byte whose top bit is the
// source EID and whose rest is the time since the last in hundredths of a second; then the payload.
func FuzzReassembly(f *testing.F) {
	record := func(frames ...Frame) []byte {
		var out []byte
		for _, fr := range frames {
			p := fr.Packet
			flags := p.Seq<<4 | 8 | p.Tag
			if p.SOM {
				flags |= 0x80
			}
			if p.EOM {
				flags |= 0x40
			}
			out = append(append(out, flags, byte(len(p.Payload)), 0x80), p.Payload...)
		}
		return out
	}
	all := func(steps []step) []byte {
		var frames []Frame
		for _, s := range steps {
			frames = append(frames, s.f)
		}
		return record(frames...)
	}
	f.Add(record(pkt("s", 2, 4, fill(64)...), pkt("", 3, 4, fill(64)...), pkt("e", 0, 4, 4)))
	f.Add(record(pkt("s", 0, 1, fill(64)...), pkt("", 2, 1, fill(64)...), pkt("e", 3, 1, 1)))
	f.Add(record(pkt("s", 0, 1, fill(64)...), pkt("s", 2, 1, fill(64)...), pkt("e", 3, 1, 1)))
	f.Add(record(pkt("s", 0, 1, fill(64)...), pkt("s", 0, 2, fill(64)...), pkt("s", 0, 3, fill(64)...), pkt("e", 1, 1, 1)))
	f.Add(all(whole(MaxMessage+1, unit)))
	f.Add(all(whole(MaxPackets+2, 1)))
	f.Fuzz(func(t *testing.T, in []byte) {
		var r Reassembler
		now := start
		for len(in) >= 3 {
			flags, n := in[0], min(int(in[1]), len(in)-3)
			now = now.Add(time.Duration(in[2]&0x7f) * 10 * time.Millisecond)
			p := Packet{SOM: flags&0x80 != 0, EOM: flags&0x40 != 0, Seq: flags >> 4 & 3, TagOwner: flags&8 != 0,
				Tag: flags & 7, SrcEID: in[2] >> 7, Payload: in[3 : 3+n]}
			in = in[3+n:]
			m, done, _ := r.Add(Frame{Src: 0x10, Packet: p}, now)
			if done && len(m.Body) >= MaxMessage {
				t.Fatalf("a message of %d bytes", len(m.Body)+1)
			}
			if stale(&r) {
				t.Fatal("a dropped assembly is still referred to")
			}
			if k, held := r.held(); k > assemblies || held > k*MaxMessage {
				t.Fatalf("holds %d of %d bytes", k, held)
			}
			for _, a := range r.open {
				if a.packets > MaxPackets {
					t.Fatalf("holds %d packets", a.packets)
				}
			}
			if !done {
				continue
			}
			ps, err := m.Packets()
			if err != nil {
				t.Fatal(err)
			}
			var again Reassembler
			for i, p := range ps {
				got, ok, err := again.Add(Frame{Src: m.Src, Packet: p}, now)
				if err != nil || ok != (i == len(ps)-1) || ok && !reflect.DeepEqual(got, m) {
					t.Fatalf("packet %d of %d: %+v, %v, %v", i, len(ps), got, ok, err)
				}
			}
		}
	})
}

// held is the messages under way and the bytes they hold.
func (r *Reassembler) held() (n, size int) {
	for _, a := range r.open {
		size += len(a.data)
	}
	return len(r.open), size
}
