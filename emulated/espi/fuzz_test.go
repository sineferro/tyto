// SPDX-License-Identifier: BSD-3-Clause

package espi

import (
	"bytes"
	"testing"
	"time"
)

// FuzzHost has the host read what an emulator writes, a byte before each message saying what happens before it: the computer
// changes, time passes or the connection is made anew.
func FuzzHost(f *testing.F) {
	join := func(parts ...frame) (out []byte) {
		for i, p := range parts {
			out = p.append(append(out, byte(i)))
		}
		return out
	}
	hi := hello{version: version, id: 7}.frame()
	f.Add(join(hi, upState(1), oobAsk(1, askTemperature), oobAsk(2, askClock), taken(oobChannel, 1), taken(oobChannel, 2)))
	f.Add(join(hi, upState(1), frame{typeWires, []byte{groupFirmware, 0x88}}, upState(2), oobAsk(1, 9)))
	f.Add(join(hi, upState(1), hi, upState(1), taken(flashChannel, 1)))
	f.Add(join(hi, upState(1), flashFrame(1, flashAsk(0, 3, 0, 0x1000)), taken(flashChannel, 1),
		flashFrame(2, flashAsk(1, 4, 2, 0x10, 0x55, 0xaa)), taken(flashChannel, 2)))
	f.Add(join(hi, upState(1), flashFrame(1, flashAsk(2, 0, 2, 0x4321)), upState(2), flashFrame(2, flashAsk(0, 0, 9, 1<<32-1))))
	f.Add(join(hi, upState(1), flashFrame(1, flashAsk(0x0f, 0, 1, 0))))
	f.Fuzz(func(t *testing.T, script []byte) {
		w, rom := newFar(40), numbered()
		w.h.cfg.Flash = &Flash{Chip: rom, Size: chipSize}
		w.h.begin()
		in, waiting := bytes.NewReader(script), [channels]int{}
		for range 256 {
			act, err := in.ReadByte()
			if err != nil {
				return
			}
			switch act & 7 {
			case 0, 1, 2:
				w.h.Set(Computer{Power: Power(act & 3), Resets: uint64(act >> 4), Cycles: uint64(act >> 6)})
			case 3:
				w.now = w.now.Add(time.Duration(act) * 10 * time.Millisecond)
			case 4:
				w.h.end()
				w.h.begin()
				waiting = [channels]int{}
			}
			m, err := readFrame(in)
			if err == nil {
				err = w.h.take(m)
			}
			if err != nil {
				w.h.end()
				w.h.begin()
				waiting = [channels]int{}
			} else if m.kind == typeTaken {
				waiting[m.body[0]-2]--
			}
			w.h.access()
			out := w.step(t)
			waiting[oobChannel] += len(of(out, typeOOB))
			waiting[flashChannel] += len(of(out, typeFlash))
			if max(waiting[0], waiting[1]) > 1 || len(w.h.answers) > maxAnswers {
				t.Fatalf("%d messages not taken, and %d answers waiting", waiting, len(w.h.answers))
			}
			for _, body := range of(out, typeFlash) {
				if len(body) > maxFlash {
					t.Fatalf("a completion of %d bytes", len(body))
				}
			}
			if _, due := w.h.step(w.now); !due.IsZero() && (!due.After(w.now) || due.After(w.now.Add(stepBound))) {
				t.Fatalf("it waits from %v until %v", w.now, due)
			}
		}
	})
}
