// SPDX-License-Identifier: BSD-3-Clause

package trace

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func limitsHeader() Header {
	return Header{Format: Format, Proxy: "tyto record 0.5.0", Mode: "local", Label: "leveller",
		Start: time.Date(2030, 6, 3, 9, 0, 0, 0, time.UTC), Upstream: "bmc.example:443"}
}

func bare(seq int) Line {
	return Line{Seq: seq, Label: "leveller", Method: "GET", Path: "/redfish/v1/", RawPath: "/redfish/v1/", Auth: "none",
		ReqHeaderList: []Field{}, RespHeaderList: []Field{}, Status: Status{Code: 200}}
}

// newWriter is a writer, its sidecars held to 1 MiB, in an output directory of its own.
func writerUnder(t testing.TB) (*Writer, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "out")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	w, err := Create(dir, limitsHeader(), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	return w, dir
}

func empties(n int) []Field { return make([]Field, n) }

// shapes are lines of the kinds a hostile peer can make dense: many list entries, or long texts.
var shapes = map[string]struct {
	lines int
	make  func(seq int) Line
}{
	"bare": {40_000, bare},
	"empty headers on every list": {300, func(seq int) Line {
		l := bare(seq)
		l.ReqHeaderList, l.RespHeaderList, l.Trailers = empties(MaxFields), empties(MaxFields), empties(MaxFields)
		return l
	}},
	"empty query parameters": {300, func(seq int) Line {
		l := bare(seq)
		l.RawQuery = Text(strings.Repeat("&", MaxParams-1))
		l.Query = make([]Param, MaxParams)
		return l
	}},
	"interim answers": {40, func(seq int) Line {
		l := bare(seq)
		for range MaxInterim {
			l.Interim = append(l.Interim, Interim{Status: 102, Headers: empties(MaxFields)})
		}
		return l
	}},
	"multipart bodies": {300, func(seq int) Line {
		l := bare(seq)
		l.ReqBody = &Body{Len: 1, SHA256: strings.Repeat("0", 64), Type: "multipart/form-data", Reason: ReasonUpload}
		for range MaxParts {
			l.ReqBody.Parts = append(l.ReqBody.Parts, Part{Headers: empties(4), SHA256: strings.Repeat("0", 64),
				Reason: ReasonUpload})
		}
		return l
	}},
	// Just past the allocator's largest size class, where its rounding wastes the most.
	"headers just over 32 KiB": {300, func(seq int) Line {
		l := bare(seq)
		l.RespHeaderList = []Field{{Name: "X", Value: Text(strings.Repeat("v", 32<<10+1))}}
		return l
	}},
	"long path": {20, func(seq int) Line {
		l := bare(seq)
		l.Path = Text("/" + strings.Repeat("a", 1<<20) + strconv.Itoa(seq))
		return l
	}},
}

// written is the trace file of lines, as an unbounded writer writes it.
func written(t *testing.T, lines []Line) []byte {
	t.Helper()
	w, dir := writerUnder(t)
	for _, l := range lines {
		if err := w.Add(l); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, File))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func records(b []byte, lim Limits) ([]Record, error) {
	rd, err := NewReader(bytes.NewReader(b), lim)
	if err != nil {
		return nil, err
	}
	var out []Record
	for {
		rec, err := rd.Record()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		out = append(out, rec)
	}
}

func roomy(cost int64) Limits { return Limits{Lines: 1 << 20, Bytes: 1 << 40, Cost: cost} }

func TestCost(t *testing.T) {
	for name, sh := range shapes {
		t.Run("a line's cost bounds what a reader holds of it, and is not far over it: "+name, func(t *testing.T) {
			if RaceDetector {
				t.Skip("one reader on one goroutine")
			}
			lines := make([]Line, sh.lines)
			for i := range lines {
				lines[i] = sh.make(i + 1)
			}
			b := written(t, lines)
			lines = nil
			var before, after runtime.MemStats
			// Twice on each side, so the buffers pooled for decoding are let go too.
			runtime.GC()
			runtime.GC()
			runtime.ReadMemStats(&before)
			held, err := records(b, roomy(1<<40))
			if err != nil || len(held) != sh.lines {
				t.Fatalf("%d records read: %v", len(held), err)
			}
			runtime.GC()
			runtime.GC()
			runtime.ReadMemStats(&after)
			runtime.KeepAlive(b)
			heap := int64(after.HeapAlloc) - int64(before.HeapAlloc)
			var sum int64
			for _, rec := range held {
				sum += rec.cost()
			}
			if heap > sum || sum > 2*heap {
				t.Errorf("%d lines hold %d bytes and cost %d; want a cost at least what they hold and at most twice it",
					len(held), heap, sum)
			}
		})
	}
	t.Run("records past the reader's cost are refused; at it they read", func(t *testing.T) {
		var lines []Line
		var sum int64
		for name, sh := range shapes {
			if name != "long path" {
				l := sh.make(len(lines) + 1)
				lines = append(lines, l)
				sum += Record{Line: &l}.cost()
			}
		}
		b := written(t, lines)
		got, err := records(b, roomy(sum))
		if err != nil || len(got) != len(lines) {
			t.Fatalf("%d lines at a cost of %d: %d read, %v", len(lines), sum, len(got), err)
		}
		if _, err := records(b, roomy(sum-1)); !errors.Is(err, ErrOver) {
			t.Errorf("%d lines at a cost of %d: %v, want ErrOver", len(lines), sum-1, err)
		}
	})
	t.Run("a role, a gap and a stop are charged too", func(t *testing.T) {
		for _, rec := range []Record{{Role: "Administrator"}, {Gap: &Gap{Lost: 1}}, {Stop: &Stop{Cut: []int{}}}} {
			if rec.cost() <= 0 {
				t.Errorf("%+v costs %d", rec, rec.cost())
			}
		}
	})
}

// fill adds lines like l, from seq 1, until w refuses one, and returns the seq refused.
func fill(t *testing.T, w *Writer, l func(int) Line) int {
	t.Helper()
	for seq := 1; ; seq++ {
		err := w.Add(l(seq))
		if errors.Is(err, ErrOver) {
			return seq
		}
		if err != nil {
			t.Fatalf("seq %d: %v", seq, err)
		}
		if seq > 1<<16 {
			t.Fatal("the writer took every line")
		}
	}
}

// lastRecords are the most a run writes after its last line: the gap before the line refused, the role, the gap of
// what came after, and the stop, each as long as it can be.
func lastRecords(t *testing.T, w *Writer, at int) {
	t.Helper()
	cut := make([]int, MaxCut)
	for i := range cut {
		cut[i] = 1<<62 + i
	}
	big := 1.0e300 / 3
	if err := w.Gap(Gap{Lost: 1 << 62, From: big, To: big * 2}); err != nil {
		t.Fatalf("the gap before line %d: %v", at, err)
	}
	if err := w.Role(strings.Repeat("<", MaxRole)); err != nil {
		t.Fatalf("the role: %v", err)
	}
	if err := w.Gap(Gap{Lost: 1 << 62, From: big, To: big * 2}); err != nil {
		t.Fatalf("the last gap: %v", err)
	}
	if err := w.Stop(Stop{T: big, Cut: cut, CutMore: 1 << 62}); err != nil {
		t.Fatalf("the stop: %v", err)
	}
}

func TestWriterLimit(t *testing.T) {
	path := func(seq int) Line {
		l := bare(seq)
		l.Path = Text("/" + strings.Repeat("a", 4<<10))
		return l
	}
	headers := func(seq int) Line {
		l := bare(seq)
		l.ReqHeaderList = empties(MaxFields)
		return l
	}
	for name, c := range map[string]struct {
		lim  Limits
		line func(int) Line
	}{
		"lines":         {Limits{Lines: 100, Bytes: 1 << 30, Cost: 1 << 30}, bare},
		"bytes":         {Limits{Lines: 1 << 20, Bytes: 200 << 10, Cost: 1 << 30}, path},
		"decoded cost":  {Limits{Lines: 1 << 20, Bytes: 1 << 30, Cost: 2 << 20}, headers},
		"bytes, barely": {Limits{Lines: 1 << 20, Bytes: 64 << 10, Cost: 1 << 30}, bare},
	} {
		t.Run("a trace held to its "+name+" refuses a line, and every one after; what it took reads under them",
			func(t *testing.T) {
				w, dir := writerUnder(t)
				w.Limit(c.lim)
				at := fill(t, w, c.line)
				if at < 3 {
					t.Fatalf("the writer refused line %d", at)
				}
				if err := w.Add(bare(at + 1)); !errors.Is(err, ErrOver) {
					t.Errorf("a small line after the refusal: %v, want ErrOver", err)
				}
				lastRecords(t, w, at)
				if err := w.Close(); err != nil {
					t.Fatal(err)
				}
				b, err := os.ReadFile(filepath.Join(dir, File))
				if err != nil {
					t.Fatal(err)
				}
				got, err := records(b, c.lim)
				if err != nil || len(got) != at-1+4 {
					t.Fatalf("read back under its limits: %d records, %v; want %d", len(got), err, at-1+4)
				}
			})
	}
	t.Run("a writer with no limit set takes lines past any of them", func(t *testing.T) {
		w, _ := writerUnder(t)
		defer w.Close()
		for seq := 1; seq <= 200; seq++ {
			if err := w.Add(headers(seq)); err != nil {
				t.Fatalf("seq %d: %v", seq, err)
			}
		}
	})
}

// FuzzWriterLimit holds a writer to any limits and lines of any shapes and lengths, some held, to more or less than
// they write, before they are added or given back, and some after bodies: what it takes, with the last records at
// their longest, reads whole under the same limits, and with its sidecars is within the limit's bytes.
func FuzzWriterLimit(f *testing.F) {
	f.Add(100, int64(1<<30), int64(1<<30), []byte{0, 0, 0})
	f.Add(1<<20, int64(200<<10), int64(1<<30), []byte{1, 9, 1})
	f.Add(1<<20, int64(1<<30), int64(2<<20), []byte{2, 0, 2})
	f.Add(1<<20, int64(64<<10), int64(1<<30), []byte{0, 3, 2, 1})
	f.Add(1<<20, int64(32<<10), int64(1<<30), []byte{12, 4, 13, 8})
	f.Add(1<<20, int64(48<<10), int64(1<<30), []byte{0x8c, 0x16, 0x44, 0x2d})
	f.Fuzz(func(t *testing.T, lines int, bytes, cost int64, shape []byte) {
		lines, bytes, cost = min(max(lines, 0), 1<<10), min(max(bytes, 0), 1<<22), min(max(cost, 0), 1<<24)
		if len(shape) == 0 {
			t.Skip()
		}
		w, dir := writerUnder(t)
		lim := Limits{Lines: lines, Bytes: bytes, Cost: cost}
		w.Limit(lim)
		for seq := 1; seq <= 1<<12; seq++ {
			l := bare(seq)
			k := shape[seq%len(shape)]
			switch k % 3 {
			case 1:
				l.Path = Text("/" + strings.Repeat("\x01", int(k)*64))
			case 2:
				l.ReqHeaderList = empties(int(k) % (MaxFields + 1))
			}
			if k&8 != 0 {
				_, _ = w.Put(fmt.Sprintf("bodies/%d.resp", seq), make([]byte, int(k)*16))
			}
			add := w.Add
			if k&4 != 0 {
				line, err := encodeLine(l)
				if err != nil {
					t.Fatal(err)
				}
				held := int64(len(line)) + int64(k>>4) - 8
				if !w.Hold(held) {
					break
				}
				add = func(l Line) error { return w.AddHeld(l, held) }
				if k&2 != 0 {
					w.Unhold(held)
					add = w.Add
				}
			}
			if err := add(l); errors.Is(err, ErrOver) {
				break
			} else if err != nil {
				t.Fatal(err)
			}
		}
		head, err := encodeHeader(limitsHeader())
		if err != nil {
			t.Fatal(err)
		}
		if int64(len(head))+lastRoom.Bytes > bytes || lastRoom.Lines > lines || lastRoom.Cost > cost {
			// No room for the last records past the header: they may be refused, and nothing is promised.
			t.Skip()
		}
		lastRecords(t, w, 0)
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(dir, File))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := records(b, lim); err != nil {
			t.Fatalf("what the writer took reads under its limits %+v: %v", lim, err)
		}
		total := int64(len(b))
		sides, err := os.ReadDir(filepath.Join(dir, "bodies"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		for _, side := range sides {
			info, err := side.Info()
			if err != nil {
				t.Fatal(err)
			}
			total += info.Size()
		}
		if total > bytes {
			t.Errorf("the trace and its sidecars hold %d bytes, past the limit's %d", total, bytes)
		}
	})
}

// stored makes a writer held to bytes for the trace and its sidecars together, room for a body of exactly body bytes
// past its header and last records, plus extra.
func stored(t *testing.T, body, extra int64) (*Writer, string) {
	t.Helper()
	w, dir := writerUnder(t)
	t.Cleanup(func() { w.Close() })
	head, err := encodeHeader(limitsHeader())
	if err != nil {
		t.Fatal(err)
	}
	w.Limit(Limits{Lines: 100, Bytes: int64(len(head)) + lastRoom.Bytes + body + extra, Cost: 1 << 30})
	return w, dir
}

func TestWriterLimitStored(t *testing.T) {
	t.Run("a body that brings the trace and its sidecars to the limit's bytes is stored whole; one byte past it is refused, "+
		"and no line is taken after", func(t *testing.T) {
		w, _ := stored(t, 100, 0)
		if _, err := w.Put("bodies/1.resp", make([]byte, 100)); err != nil {
			t.Fatalf("Put at the bound: %v", err)
		}
		w, _ = stored(t, 100, -1)
		if _, err := w.Put("bodies/1.resp", make([]byte, 100)); !errors.Is(err, ErrOver) {
			t.Fatalf("Put a byte past the bound: %v, want ErrOver", err)
		}
		if err := w.Add(bare(1)); !errors.Is(err, ErrOver) {
			t.Errorf("a line after the refusal: %v, want ErrOver", err)
		}
	})
	t.Run("a streamed body is stored to the limit, cut there, and no line is taken after; the trace reads", func(t *testing.T) {
		w, dir := stored(t, 100, 0)
		s, err := w.Sidecar("bodies/1.resp", 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Write(make([]byte, 60)); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Write(make([]byte, 60)); err != nil {
			t.Fatal(err)
		}
		b, err := s.Close()
		if err != nil || b.Stored > 100 || !b.Truncated || b.Len != 120 {
			t.Fatalf("the body %+v (%v), want at most 100 of 120 stored, cut", b, err)
		}
		if err := w.Add(bare(1)); !errors.Is(err, ErrOver) {
			t.Errorf("a line after the cut: %v, want ErrOver", err)
		}
		lastRecords(t, w, 1)
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(dir, File))
		if err != nil {
			t.Fatal(err)
		}
		side, err := os.Stat(filepath.Join(dir, "bodies/1.resp"))
		if err != nil {
			t.Fatal(err)
		}
		head, _ := encodeHeader(limitsHeader())
		if most := int64(len(head)) + lastRoom.Bytes + 100; int64(len(data))+side.Size() > most {
			t.Errorf("the trace and its sidecar hold %d bytes, past the limit's %d", int64(len(data))+side.Size(), most)
		}
	})
	t.Run("a body dropped once closed is removed, and what it held of the limit and the sidecars' cap given back",
		func(t *testing.T) {
			w, dir := stored(t, 100, 0)
			spent, room := w.spent, w.room
			s, err := w.Sidecar("bodies/1.resp", 1<<20)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.Write(make([]byte, 100)); err != nil {
				t.Fatal(err)
			}
			if b, err := s.Close(); err != nil || b.Stored != 100 {
				t.Fatalf("the body %+v (%v), want 100 stored", b, err)
			}
			s.Drop()
			if _, err := os.Stat(filepath.Join(dir, "bodies/1.resp")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the sidecar dropped: %v, want it removed", err)
			}
			if w.spent != spent || w.room != room {
				t.Errorf("%d of the limit spent and %d of the cap left, want %d and %d as before", w.spent, w.room, spent, room)
			}
		})
}

func TestWriterHold(t *testing.T) {
	line, err := encodeLine(bare(1))
	if err != nil {
		t.Fatal(err)
	}
	n := int64(len(line))
	t.Run("a line whose bytes were held is taken once a body has spent the rest; one not held is refused", func(t *testing.T) {
		w, _ := stored(t, 100, n)
		if !w.Hold(n) {
			t.Fatal("a hold within the limit was refused")
		}
		if _, err := w.Put("bodies/2.resp", make([]byte, 101)); !errors.Is(err, ErrOver) {
			t.Fatalf("Put past what the hold left: %v, want ErrOver", err)
		}
		if err := w.AddHeld(bare(1), n); err != nil {
			t.Errorf("the line held, after the refusal: %v, want it taken", err)
		}
		if err := w.Add(bare(2)); !errors.Is(err, ErrOver) {
			t.Errorf("a line not held, after the refusal: %v, want ErrOver", err)
		}
	})
	long := bare(9)
	long.Path = Text("/" + strings.Repeat("p", 3*int(n)))
	latches := map[string]func(w *Writer) bool{
		"a hold refused": func(w *Writer) bool { return !w.Hold(3 * n) },
		"a line refused": func(w *Writer) bool { return errors.Is(w.Add(long), ErrOver) },
		"a body refused": func(w *Writer) bool {
			_, err := w.Put("bodies/1.resp", make([]byte, 3*n))
			return errors.Is(err, ErrOver)
		},
	}
	for name, latch := range latches {
		t.Run(name+" takes the writer past its limit: no hold is granted after, and no line taken that fits",
			func(t *testing.T) {
				w, _ := stored(t, 2*n, 0)
				if !latch(w) {
					t.Fatal("what goes past the room left was taken")
				}
				if w.Hold(1) {
					t.Error("a hold within the room left was granted after")
				}
				if err := w.Add(bare(1)); !errors.Is(err, ErrOver) {
					t.Errorf("a line within the room left after: %v, want ErrOver", err)
				}
			})
	}
	gap := Gap{Lost: 1, From: 1, To: 1}
	rec, err := encodeRecord(record{Gap: &gap})
	if err != nil {
		t.Fatal(err)
	}
	g := int64(len(rec))
	t.Run("a line held with room for a gap written before it is taken once a body spent the rest; one held to its "+
		"length alone is not", func(t *testing.T) {
		for _, c := range []struct {
			held int64
			want error
		}{{n + g, nil}, {n, ErrOver}} {
			w, _ := stored(t, 100, c.held)
			if !w.Hold(c.held) {
				t.Fatal("a hold within the limit was refused")
			}
			if _, err := w.Put("bodies/1.resp", make([]byte, 100)); err != nil {
				t.Fatalf("Put of the room the hold left: %v", err)
			}
			if err := w.Gap(gap); err != nil {
				t.Fatalf("the gap: %v", err)
			}
			if err := w.AddHeld(bare(1), c.held); !errors.Is(err, c.want) {
				t.Errorf("the line held to %d of its %d after a gap of %d: %v, want %v", c.held, n, g, err, c.want)
			}
		}
	})
	unencodable := bare(1)
	unencodable.Auth = "token"
	refusals := map[string]struct {
		room  int64
		setup func(t *testing.T, w *Writer)
		line  Line
	}{
		"its line does not encode": {n, func(*testing.T, *Writer) {}, unencodable},
		"its seq is written": {2 * n, func(t *testing.T, w *Writer) {
			if err := w.Add(bare(1)); err != nil {
				t.Fatal(err)
			}
		}, bare(1)},
		"the writer is closed": {n, func(t *testing.T, w *Writer) {
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
		}, bare(1)},
		"its line is past what it held and the room left": {n - 1, func(*testing.T, *Writer) {}, bare(1)},
	}
	for name, c := range refusals {
		t.Run("a held line refused where "+name+" gives back what it held", func(t *testing.T) {
			w, _ := stored(t, 0, c.room)
			c.setup(t, w)
			before := w.spent
			if !w.Hold(1) {
				t.Fatal("a hold within the limit was refused")
			}
			if err := w.AddHeld(c.line, 1); err == nil {
				t.Fatal("the held line was taken")
			}
			if w.spent != before {
				t.Errorf("the writer has %d bytes spent, %d before the hold", w.spent, before)
			}
		})
	}
	t.Run("what a hold spends is a body's again once given back", func(t *testing.T) {
		w, _ := stored(t, 100, 0)
		if !w.Hold(50) {
			t.Fatal("a hold within the limit was refused")
		}
		if _, err := w.Put("bodies/1.resp", make([]byte, 100)); !errors.Is(err, ErrOver) {
			t.Fatalf("Put with the room held: %v, want ErrOver", err)
		}
		w, _ = stored(t, 100, 0)
		w.Hold(50)
		w.Unhold(50)
		if _, err := w.Put("bodies/1.resp", make([]byte, 100)); err != nil {
			t.Errorf("Put with the hold given back: %v, want it stored", err)
		}
	})
}
