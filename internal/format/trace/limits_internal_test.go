// SPDX-License-Identifier: BSD-3-Clause

package trace

import (
	"bytes"
	"errors"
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

// FuzzWriterLimit holds a writer to any limits and lines of any shapes and lengths: what it takes, with the last
// records at their longest, reads whole under the same limits.
func FuzzWriterLimit(f *testing.F) {
	f.Add(100, int64(1<<30), int64(1<<30), []byte{0, 0, 0})
	f.Add(1<<20, int64(200<<10), int64(1<<30), []byte{1, 9, 1})
	f.Add(1<<20, int64(1<<30), int64(2<<20), []byte{2, 0, 2})
	f.Add(1<<20, int64(64<<10), int64(1<<30), []byte{0, 3, 2, 1})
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
			if err := w.Add(l); errors.Is(err, ErrOver) {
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
}
