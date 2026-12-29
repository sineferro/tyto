// SPDX-License-Identifier: BSD-3-Clause

package espi

import (
	"bytes"
	"encoding/binary"
	"errors"
	"testing"
	"time"
)

// far is the other end of a link as a test plays it, by hand.
type far struct {
	h   *Host
	now time.Time
}

func newFar(celsius int) *far {
	f := &far{now: epoch}
	id := uint64(100)
	f.h = New(Config{Now: func() time.Time { return f.now }, Temperature: func() (int, bool) { return celsius, true },
		Log: func(string) {}, identity: func() uint64 { id++; return id }})
	return f
}

// step is what the host sends now, message by message.
func (f *far) step(t testing.TB) (out []frame) {
	t.Helper()
	b, _ := f.h.step(f.now)
	for len(b) > 0 {
		n := int(binary.LittleEndian.Uint16(b[2:]))
		out = append(out, frame{b[0], b[headerSize : headerSize+n]})
		b = b[headerSize+n:]
	}
	return out
}

func of(frames []frame, kind byte) (out [][]byte) {
	for _, f := range frames {
		if f.kind == kind {
			out = append(out, f.body)
		}
	}
	return out
}

// upState is the state of a controller whose channels are all enabled and ready.
func upState(controllers uint32) frame {
	var b []byte
	for _, v := range []uint32{1, 0x030c000f, 0x1133, 0x3f3f03, 0x333, 0x31167, 0x4407, controllers} {
		b = binary.LittleEndian.AppendUint32(b, v)
	}
	return frame{typeState, b}
}

// connect begins a connection by the end id, which knows the host as knows and has taken so many of its OOB messages.
func (f *far) connect(t testing.TB, id, knows uint64, took uint32) (hello, []frame, error) {
	t.Helper()
	return f.connectAt(t, id, knows, took, 1)
}

// connectAt is connect where the controller was reset so many times.
func (f *far) connectAt(t testing.TB, id, knows uint64, took, controllers uint32) (hello, []frame, error) {
	t.Helper()
	f.h.begin()
	mine, err := parseHello(of(f.step(t), typeHello)[0])
	if err != nil {
		t.Fatal(err)
	}
	err = f.h.take(hello{version: version, id: id, knows: knows, taken: [channels]uint32{took}}.frame())
	if err == nil {
		err = f.h.take(upState(controllers))
	}
	return mine, f.step(t), err
}

func oobAsk(number uint32, command byte) frame {
	return frame{typeOOB, append(binary.LittleEndian.AppendUint32(nil, number), 0x21, 0, 4, 2, command, 1, 0x0f)}
}

func TestLink(t *testing.T) {
	t.Run("T-EMUC-195", func(t *testing.T) {
		// answered is a host that has answered one request, the answer not yet taken.
		answered := func(t *testing.T) (*far, hello, []byte) {
			t.Helper()
			f := newFar(40)
			me, _, err := f.connect(t, 7, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			if err := f.h.take(oobAsk(1, askTemperature)); err != nil {
				t.Fatal(err)
			}
			sent := of(f.step(t), typeOOB)
			if len(sent) != 1 {
				t.Fatalf("%d answers, want 1", len(sent))
			}
			f.h.end()
			return f, me, sent[0]
		}
		t.Run("an answer that was not taken is sent again with its number, and one that was is not", func(t *testing.T) {
			f, me, sent := answered(t)
			again, out, err := f.connect(t, 7, me.id, 0)
			if err != nil {
				t.Fatal(err)
			}
			if again.id != me.id || again.knows != 7 || again.taken[oobChannel] != 1 {
				t.Errorf("the second hello is %+v", again)
			}
			if o := of(out, typeOOB); len(o) != 1 || !bytes.Equal(o[0], sent) {
				t.Errorf("sent again: % x, want % x", o, sent)
			}
			f.h.end()
			if _, out, err = f.connect(t, 7, me.id, 1); err != nil || len(of(out, typeOOB)) != 0 {
				t.Errorf("sent % x (%v) after it was taken", of(out, typeOOB), err)
			}
		})
		t.Run("an end that does not know this one counts anew, and gets no answer to what another asked", func(t *testing.T) {
			f := newFar(40)
			if _, _, err := f.connect(t, 7, 0, 0); err != nil {
				t.Fatal(err)
			}
			for i := range uint32(2) { // one answer goes out, and one waits for it to be taken
				if err := f.h.take(oobAsk(i+1, askTemperature)); err != nil {
					t.Fatal(err)
				}
			}
			f.step(t)
			f.h.end()
			_, out, err := f.connect(t, 8, 0, 0)
			if err != nil || len(of(out, typeOOB)) != 0 {
				t.Fatalf("sent % x, %v", of(out, typeOOB), err)
			}
			if err := f.h.take(oobAsk(1, askTemperature)); err != nil {
				t.Fatal(err)
			}
			if o := of(f.step(t), typeOOB); len(o) != 1 || binary.LittleEndian.Uint32(o[0]) != 1 {
				t.Errorf("the first answer to it is % x", o)
			}
		})
		t.Run("counts that cannot be have this end come as another", func(t *testing.T) {
			f, me, _ := answered(t)
			if _, _, err := f.connect(t, 7, me.id, 5); !errors.Is(err, errWrong) {
				t.Fatalf("err %v", err)
			}
			f.h.end()
			if now, _, err := f.connect(t, 7, me.id, 5); err != nil || now.id == me.id || now.knows != 0 {
				t.Errorf("it came as %+v, %v", now, err)
			}
		})
		t.Run("an end that ends the connection at the hello finds another the next time", func(t *testing.T) {
			f, me, _ := answered(t)
			f.h.begin()
			f.step(t)
			if err := f.h.take(hello{version: version, id: 7, knows: me.id, taken: [channels]uint32{1}}.frame()); err != nil {
				t.Fatal(err)
			}
			f.h.end()
			if now, _, _ := f.connect(t, 7, me.id, 1); now.id == me.id {
				t.Error("it came as the same again")
			}
		})
		t.Run("only the first message is a hello", func(t *testing.T) {
			f := newFar(40)
			f.h.begin()
			if err := f.h.take(upState(1)); !errors.Is(err, errWrong) {
				t.Errorf("a state first: %v", err)
			}
			hi := hello{version: version, id: 7}.frame()
			if err := errors.Join(f.h.take(hi), f.h.take(upState(1))); err != nil {
				t.Fatal(err)
			}
			if err := f.h.take(hi); !errors.Is(err, errWrong) {
				t.Errorf("a second hello: %v", err)
			}
		})
		t.Run("another version of the protocol ends the connection", func(t *testing.T) {
			f := newFar(40)
			f.h.begin()
			if err := f.h.take(hello{version: 2, id: 7}.frame()); !errors.Is(err, errVersion) {
				t.Errorf("err %v", err)
			}
		})
		t.Run("answers go out one at a time, and only so many wait", func(t *testing.T) {
			f := newFar(40)
			if _, _, err := f.connect(t, 7, 0, 0); err != nil {
				t.Fatal(err)
			}
			sent := 0
			for i := range uint32(maxAnswers + 5) {
				if err := f.h.take(oobAsk(i+1, askTemperature)); err != nil {
					t.Fatal(err)
				}
				sent += len(of(f.step(t), typeOOB))
			}
			if sent != 1 || len(f.h.answers) != maxAnswers {
				t.Fatalf("%d sent and %d waiting with none taken", sent, len(f.h.answers))
			}
			for i := range uint32(maxAnswers + 1) {
				if err := f.h.take(taken(oobChannel, i+1)); err != nil {
					t.Fatal(err)
				}
				sent += len(of(f.step(t), typeOOB))
			}
			if sent != maxAnswers+1 {
				t.Errorf("%d answers in all, want %d", sent, maxAnswers+1)
			}
		})
		t.Run("a firmware that restarted gets no answer to what it asked before", func(t *testing.T) {
			f := newFar(40)
			if _, _, err := f.connect(t, 7, 0, 0); err != nil {
				t.Fatal(err)
			}
			for i := range uint32(3) {
				if err := f.h.take(oobAsk(i+1, askTemperature)); err != nil {
					t.Fatal(err)
				}
			}
			f.step(t)
			if err := errors.Join(f.h.take(upState(2)), f.h.take(taken(oobChannel, 1))); err != nil {
				t.Fatal(err)
			}
			if o := of(f.step(t), typeOOB); len(o) != 0 {
				t.Errorf("sent % x", o)
			}
		})
		// awayAsked is a host that three requests came to, one answered and none of it taken, as the connection ended.
		awayAsked := func(t *testing.T) (*far, uint64) {
			t.Helper()
			f := newFar(40)
			me, _, err := f.connect(t, 7, 0, 0)
			for i := range uint32(3) {
				err = errors.Join(err, f.h.take(oobAsk(i+1, askTemperature)))
			}
			if err != nil {
				t.Fatal(err)
			}
			f.step(t)
			f.h.end()
			return f, me.id
		}
		t.Run("a firmware that restarted with no one connected gets no answer to what it asked before", func(t *testing.T) {
			f, me := awayAsked(t)
			_, out, err := f.connectAt(t, 7, me, 0, 2)
			if o := of(out, typeOOB); err != nil || len(o) != 0 {
				t.Fatalf("sent % x, %v", o, err)
			}
			if err := f.h.take(oobAsk(4, askTemperature)); err != nil {
				t.Fatal(err)
			}
			if o := of(f.step(t), typeOOB); len(o) != 1 || binary.LittleEndian.Uint32(o[0]) != 1 {
				t.Errorf("the answer to its own is % x, want one with the number that was never taken", o)
			}
		})
		t.Run("one that ran on gets every answer after the next hello", func(t *testing.T) {
			f, me := awayAsked(t)
			_, out, err := f.connectAt(t, 7, me, 0, 1)
			sent := len(of(out, typeOOB))
			for i := range uint32(3) {
				err = errors.Join(err, f.h.take(taken(oobChannel, i+1)))
				sent += len(of(f.step(t), typeOOB))
			}
			if err != nil || sent != 3 {
				t.Errorf("%d answers sent (%v), want 3", sent, err)
			}
		})
	})
}

func TestResetHeld(t *testing.T) {
	// inReset is the state of a controller that met the computer's reset, and has not met its end.
	inReset := upState(1)
	inReset.body = bytes.Clone(inReset.body)
	inReset.body[8] &^= byte(busMaster)
	out := upState(1)
	out.body[8] |= byte(busMaster)
	// down is a host whose computer is in its reset, which it began at the epoch.
	down := func(t *testing.T) *far {
		t.Helper()
		f := newFar(40)
		f.h.Set(Computer{Power: On})
		if _, _, err := f.connect(t, 7, 0, 0); err != nil {
			t.Fatal(err)
		}
		if err := f.h.take(out); err != nil {
			t.Fatal(err)
		}
		f.h.Set(Computer{Power: On, Resets: 1})
		f.step(t)
		if err := f.h.take(frame{typeWires, []byte{groupFirmware, 0x88}}); err != nil {
			t.Fatal(err)
		}
		if v := of(f.step(t), typeWires); len(v) != 1 || !bytes.Equal(v[0], []byte{groupReset, told(platformReset, 0)}) {
			t.Fatalf("the reset began with % x", v)
		}
		return f
	}
	t.Run("T-EMUC-199", func(t *testing.T) {
		t.Run("a reset lasts its time, though the emulator met it at once", func(t *testing.T) {
			f := down(t)
			if err := f.h.take(inReset); err != nil {
				t.Fatal(err)
			}
			if sent := f.step(t); len(sent) != 0 {
				t.Fatalf("sent %v within the reset's time", sent)
			}
			f.now = f.now.Add(resetHold)
			if v := of(f.step(t), typeWires); len(v) != 1 {
				t.Errorf("sent % x at its end", v)
			}
		})
		t.Run("a reset ends once the emulator says that it met that, not by its word of before", func(t *testing.T) {
			f := down(t)
			f.now = f.now.Add(stepBound) // the emulator says nothing, and is waited for no longer
			f.step(t)
			if f.h.phase != rising {
				t.Fatal("the computer is out of its reset by a word of before it")
			}
			if err := f.h.take(out); err != nil {
				t.Fatal(err)
			}
			if f.step(t); f.h.phase != still {
				t.Error("the computer is not out of its reset")
			}
		})
	})
}
