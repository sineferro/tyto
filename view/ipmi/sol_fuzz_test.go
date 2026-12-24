// SPDX-License-Identifier: BSD-3-Clause

package ipmi_test

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/rmcp"
	"github.com/sineferro/tyto/testing/ipmiclient"
	view "github.com/sineferro/tyto/view/ipmi"
)

// follows is what is left of text once the bytes of part were found in it in their order, and whether they all were.
func follows(text, part []byte) ([]byte, bool) {
	for _, c := range part {
		i := bytes.IndexByte(text, c)
		if i < 0 {
			return nil, false
		}
		text = text[i+1:]
	}
	return text, true
}

// FuzzSOL has a console send any payloads to one that is active, as its host writes, goes off and loses output and as time
// passes. What comes keeps to the bounds of a packet and to the order of the output, one number always stands for the same
// characters, no more is typed than was sent, and the engine never waits for a time that has passed. Each step is four bytes,
// the milliseconds, what the host does, and the lengths of what it writes and of the payload that follows.
func FuzzSOL(f *testing.F) {
	f.Add([]byte{100, 0, 10, 5, 1, 0, 0, 0, 'a', 0, 0, 0, 4, 0, 1, 10, 0, 100, 0, 5, 0})
	f.Add([]byte{0, 0, 20, 0, 50, 0, 0, 4, 0, 1, 4, 0, 0, 1, 20, 4, 0, 1, 0, 0x40, 255, 0, 0,
		4, 0, 1, 0, 0, 50, 2, 0, 5, 2, 0, 0, 1, 'b'})
	f.Add([]byte{0, 3, 200, 3, 1, 1, 1, 0, 2, 200, 6, 3, 0, 0, 1, 'a', 'b'})
	f.Fuzz(func(t *testing.T, steps []byte) {
		r := serialOf(t, view.Config{Timeout: time.Hour, SOLNotices: len(steps)%2 != 0})
		_, p := r.active(1)
		var number byte
		var last, left []byte
		counter, given := 0, 0
		for len(steps) >= 4 {
			r.clk.Advance(time.Duration(steps[0]) * time.Millisecond)
			r.host.off = steps[1]&1 != 0
			r.host.room = int(steps[1] >> 2)
			text := make([]byte, steps[2])
			for i := range text {
				text[i] = byte('!' + counter%94)
				counter++
			}
			r.host.writes(string(text))
			left = append(left, text...)
			if steps[1]&2 != 0 {
				r.host.kept = r.host.kept[len(r.host.kept)/2:]
			}
			n := min(int(steps[3]), len(steps)-4)
			payload := steps[4 : 4+n]
			steps = steps[4+n:]
			if m, err := rmcp.ParseSOL(payload); err == nil {
				given += len(m.Data)
				if err := p.Send(r.ctx, m); err != nil {
					t.Fatal(err)
				}
			}
			next, _ := r.engine.Stream()
			if !next.IsZero() && !next.After(r.clk.Now()) {
				t.Fatalf("it waits until %v at %v", next, r.clk.Now())
			}
			for {
				m, err := p.Next(r.ctx)
				if errors.Is(err, ipmiclient.ErrSilent) {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				switch {
				case len(m.Data) > fullPacket || len(m.Data) != 0 && m.Sequence == 0:
					t.Fatalf("a packet of the number %d has %d characters", m.Sequence, len(m.Data))
				case m.Sequence == 0:
				case m.Sequence == number:
					if !bytes.Equal(m.Data, last) {
						t.Fatalf("the number %d stands for %q and for %q", number, last, m.Data)
					}
				default:
					if m.Sequence != number%15+1 {
						t.Fatalf("the number %d follows %d", m.Sequence, number)
					}
					var ok bool
					if left, ok = follows(left, m.Data); !ok {
						t.Fatalf("%q does not follow in the output", m.Data)
					}
					number, last = m.Sequence, m.Data
				}
			}
		}
		if len(r.host.typed) > given || r.engine.Counts().Lost > uint64(counter) {
			t.Fatalf("typed %d of %d, and lost %d of %d", len(r.host.typed), given, r.engine.Counts().Lost, counter)
		}
	})
}
