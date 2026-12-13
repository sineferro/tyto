// SPDX-License-Identifier: BSD-3-Clause

package trace_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/format/trace"
)

// fuzzLimits keep a fuzzed read small.
var fuzzLimits = trace.Limits{Lines: 64, Bytes: 1 << 20, Cost: 1 << 30}

// rewrite writes tr anew and returns the trace file's bytes, so what Read takes is what Add writes.
func rewrite(t *testing.T, tr *trace.Trace) []byte {
	t.Helper()
	dir := newDir(t)
	w, err := trace.Create(dir, tr.Header, 1<<30)
	if err != nil {
		t.Fatalf("Create refused a header Read took: %v", err)
	}
	for _, l := range tr.Lines {
		if err := w.Add(l); err != nil {
			t.Fatalf("Add refused line %d Read took: %v", l.Seq, err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, trace.File))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func sameTrace(t *testing.T, got, want *trace.Trace) {
	t.Helper()
	if !got.Header.Start.Equal(want.Header.Start) {
		t.Fatalf("start %v, want %v", got.Header.Start, want.Header.Start)
	}
	g, w := got.Header, want.Header
	g.Start, w.Start = time.Time{}, time.Time{}
	if !reflect.DeepEqual(g, w) || !reflect.DeepEqual(got.Lines, want.Lines) || got.Role != want.Role ||
		!reflect.DeepEqual(got.Stop, want.Stop) || !reflect.DeepEqual(got.Gaps, want.Gaps) {
		t.Fatalf("written again it reads\n%+v\nwant\n%+v", got, want)
	}
}

func readOK(t *testing.T, b []byte) *trace.Trace {
	t.Helper()
	tr, err := readBytes(b, fuzzLimits)
	if err != nil {
		t.Fatalf("reading what was taken: %v", err)
	}
	return tr
}

func FuzzRead(f *testing.F) {
	head, first := validTrace()
	valid := head + "\n" + first + "\n"
	f.Add([]byte(valid))
	f.Add([]byte(valid + first[:20]))
	f.Add([]byte(head + "\n"))
	f.Add([]byte(""))
	f.Add([]byte(planted + "\n"))
	f.Add([]byte(head + "\n" + strings.Replace(first, `"method":"GET"`, `"method":{"base64":"/w=="}`, 1) + "\n"))
	f.Add([]byte(head + "\n" + strings.Replace(first, `"status":200`, `"status":"`+planted+`"`, 1) + "\n"))
	f.Add([]byte(head + "\n" + strings.Replace(first, `bodies/1.resp`, `../`+planted, 1) + "\n"))
	f.Add([]byte(head + "\n" + strings.Replace(first, `"query":[]`, `"query":[["$top","3"],["`+planted+`"]]`, 1) + "\n"))
	f.Add([]byte(head + "\n" + strings.Replace(first, `"file":"bodies/1.resp","len":2,"sha256":"`+sum([]byte("{}")),
		`"len":0,"sha256":"`+sum(nil), 1) + "\n"))
	over := `"query":[` + strings.Repeat(`[""],`, trace.MaxParams) + `[""]]`
	f.Add([]byte(head + "\n" + strings.Replace(first, `"query":[]`, over, 1) + "\n"))
	for _, input := range hostile() {
		f.Add([]byte(input))
	}
	kinds := head + "\n" + roleLine + "\n" + first + "\n" + gapLine + "\n" + second() + "\n" + stopLine + "\n"
	f.Add([]byte(kinds))
	f.Add([]byte(head + "\n" + gapLine + "\n" + gapLine + "\n" + `{"stop":{"t":0,"cut":[],"cutMore":0}}` + "\n"))
	f.Add([]byte(head + "\n" + stopLine + "\n" + roleLine + "\n"))
	f.Add([]byte(head + "\n" + `{"role":"` + planted + `","gap":{"lost":1,"from":0,"to":0}}` + "\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		tr, err := readBytes(data, fuzzLimits)
		if (string(data) == valid || string(data) == kinds) && err != nil {
			t.Fatalf("a valid seed: %v", err)
		}
		if err != nil {
			if !errors.Is(err, trace.ErrMalformed) && !errors.Is(err, trace.ErrOver) && !errors.Is(err, trace.ErrPartial) {
				t.Fatalf("Read failed outside its vocabulary: %v", err)
			}
			if bytes.Contains(data, []byte(planted)) && strings.Contains(err.Error(), planted) {
				t.Fatalf("the refusal quotes the trace: %v", err)
			}
			if !errors.Is(err, trace.ErrPartial) {
				return
			}
			if tr == nil {
				t.Fatal("ErrPartial without the header and the lines before it")
			}
		}
		// A record is taken only as the writer writes it, so what was taken, replayed in the order read, is byte for
		// byte what was read.
		whole := data
		if err != nil {
			whole = data[:bytes.LastIndexByte(data, '\n')+1]
		}
		h, recs, rerr := records(whole, fuzzLimits)
		if rerr != nil {
			t.Fatalf("Record refused what Read took: %v", rerr)
		}
		if got := replay(t, h, recs); !bytes.Equal(got, whole) {
			t.Fatalf("written again\n%q\nwant\n%q", got, whole)
		}
		if got := rewrite(t, tr); tr.Role == "" && tr.Stop == nil && len(tr.Gaps) == 0 && !bytes.Equal(got, whole) {
			t.Fatalf("its lines written again\n%q\nwant\n%q", got, whole)
		}
		sameTrace(t, readOK(t, whole), tr)
		if string(data) == kinds && kindsOf(recs) != "role ReadOnly, line 1, gap, line 2, stop" {
			t.Fatalf("the seed of every kind read as %q", kindsOf(recs))
		}
	})
}
