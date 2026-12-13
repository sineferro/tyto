// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package trace_test

import (
	"bytes"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/testing/hooks"
)

// failsafe bounds every wait on an event, so a writer that never delivers fails rather than hangs.
const failsafe = 10 * time.Second

// stall holds each write to a file whose name starts with prefix until the test ends or release is called,
// reporting each one held.
type stall struct {
	held    chan string
	release func()
}

func onStall(t *testing.T, prefix string) *stall {
	t.Helper()
	gate := make(chan struct{})
	var once sync.Once
	s := &stall{held: make(chan string, 1024), release: func() { once.Do(func() { close(gate) }) }}
	hooks.OnTraceWrite(func(file string, n int) (int, error) {
		if strings.HasPrefix(file, prefix) {
			select {
			case s.held <- file:
			default:
			}
			<-gate
		}
		return n, nil
	})
	t.Cleanup(func() {
		s.release()
		hooks.OnTraceWrite(nil)
	})
	return s
}

func (s *stall) await(t *testing.T) {
	t.Helper()
	select {
	case <-s.held:
	case <-time.After(failsafe):
		t.Fatal("no write was held")
	}
}

func within[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(failsafe):
		t.Fatalf("%s never came", what)
		var zero T
		return zero
	}
}

func TestStalledTrace(t *testing.T) {
	t.Run("a line's write held by the disk holds neither the making of a sidecar nor its storing", func(t *testing.T) {
		dir := newDir(t)
		w := create(t, dir)
		path := filepath.Join(dir, trace.File)
		before := size(t, path)
		s := onStall(t, trace.File)
		added := make(chan error, 1)
		go func() { added <- w.Add(line(1)) }()
		s.await(t)
		type made struct {
			b   trace.Body
			err error
		}
		done := make(chan made, 1)
		go func() {
			side, err := w.Sidecar("bodies/2.resp", 1<<20)
			if err != nil {
				done <- made{err: err}
				return
			}
			_, _ = side.Write([]byte("answer"))
			b, err := side.Close()
			done <- made{b, err}
		}()
		got := within(t, done, "the sidecar made and closed while the line's write is held")
		if got.err != nil || got.b.Stored != 6 || got.b.Truncated {
			t.Errorf("the sidecar: %+v (%v), want its 6 bytes stored", got.b, got.err)
		}
		if size(t, path) != before {
			t.Error("the held line reached the trace before the disk let it")
		}
		s.release()
		if err := within(t, added, "the held line"); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		if tr := read(t, path); len(tr.Lines) != 1 {
			t.Errorf("%d lines once the disk let the write go, want 1", len(tr.Lines))
		}
	})
	t.Run("Close does not wait for a line's held write, and the trace ends at its last whole line", func(t *testing.T) {
		dir := newDir(t)
		w := create(t, dir)
		if err := w.Add(line(1)); err != nil {
			t.Fatal(err)
		}
		s := onStall(t, trace.File)
		added := make(chan error, 1)
		go func() { added <- w.Add(line(2)) }()
		s.await(t)
		closed := make(chan error, 1)
		go func() { closed <- w.Close() }()
		if err := within(t, closed, "Close with a write held"); err != nil {
			t.Errorf("Close: %v", err)
		}
		s.release()
		if err := within(t, added, "the held line"); err == nil {
			t.Error("the line held across Close was taken")
		}
		tr := read(t, filepath.Join(dir, trace.File))
		if len(tr.Lines) != 1 || tr.Lines[0].Seq != 1 {
			t.Errorf("%d lines, want the first alone", len(tr.Lines))
		}
	})
}

func TestSidecarBacklog(t *testing.T) {
	const perBody, total = 8 << 20, 128 << 20
	chunk := bytes.Repeat([]byte("b"), 1<<20)
	// fill writes n bytes to a sidecar in chunks.
	fill := func(t *testing.T, s *trace.Sidecar, n int) {
		t.Helper()
		for n > 0 {
			k := min(n, len(chunk))
			if _, err := s.Write(chunk[:k]); err != nil {
				t.Fatal(err)
			}
			n -= k
		}
	}
	// closed closes a sidecar, whose error says a byte was lost to the backlog.
	closed := func(t *testing.T, s *trace.Sidecar) trace.Body {
		t.Helper()
		b, err := s.Close()
		if (err != nil) != b.Truncated {
			t.Errorf("Close: %v with the body truncated %v; an error is a body cut short", err, b.Truncated)
		}
		return b
	}
	t.Run("a body waiting on a held disk is kept to 8 MiB: at it stored whole, a byte past it not stored", func(t *testing.T) {
		for _, n := range []int{perBody, perBody + 1} {
			dir := newDir(t)
			w := create(t, dir)
			s := onStall(t, "bodies/")
			side, err := w.Sidecar("bodies/1.resp", 1<<30)
			if err != nil {
				t.Fatal(err)
			}
			fill(t, side, n)
			s.release()
			b := closed(t, side)
			if b.Len != int64(n) || b.Stored != perBody || b.Truncated != (n > perBody) {
				t.Errorf("%d bytes: stored %d of %d, truncated %v; want %d stored", n, b.Stored, b.Len, b.Truncated, perBody)
			}
		}
	})
	t.Run("bodies waiting on a held disk are kept to 128 MiB together: the next body stores nothing", func(t *testing.T) {
		dir := newDir(t)
		w := create(t, dir)
		s := onStall(t, "bodies/")
		var sides []*trace.Sidecar
		for i := range total/perBody + 1 {
			side, err := w.Sidecar(bodyName(i+1, "resp"), 1<<30)
			if err != nil {
				t.Fatal(err)
			}
			fill(t, side, perBody)
			sides = append(sides, side)
		}
		s.release()
		for i, side := range sides {
			b := closed(t, side)
			want := int64(perBody)
			if i == len(sides)-1 {
				want = 0
			}
			if b.Stored != want || b.Truncated != (want < perBody) {
				t.Errorf("body %d: stored %d, truncated %v; want %d", i+1, b.Stored, b.Truncated, want)
			}
		}
	})
}
