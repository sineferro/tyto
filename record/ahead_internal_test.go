// SPDX-License-Identifier: BSD-3-Clause

package record

import (
	"bytes"
	"io"
	"testing"
	"time"

	"github.com/sineferro/tyto/testing/testkit"
)

// patience bounds every wait on an event, so a reader that never delivers fails rather than hangs.
const patience = 10 * time.Second

// paced is a source that tells the test how much each read asks for, and gives what the test hands it.
type paced struct {
	asks  chan int
	gives chan []byte
	quit  chan struct{}
}

func newPaced() *paced {
	return &paced{asks: make(chan int), gives: make(chan []byte), quit: make(chan struct{})}
}

func (p *paced) Read(b []byte) (int, error) {
	select {
	case p.asks <- len(b):
	case <-p.quit:
		return 0, io.EOF
	}
	select {
	case d := <-p.gives:
		return copy(b, d), nil
	case <-p.quit:
		return 0, io.EOF
	}
}

func (p *paced) ask(t *testing.T) int {
	t.Helper()
	select {
	case n := <-p.asks:
		return n
	case <-time.After(patience):
		t.Fatal("the source was never read")
	}
	return 0
}

func TestAhead(t *testing.T) {
	t.Run("the end is seen while nobody reads, and the bytes before it still come first", func(t *testing.T) {
		pr, pw := io.Pipe()
		ended := make(chan struct{})
		a := newAhead(pr, func() { close(ended) })
		defer a.abort()
		if _, err := pw.Write([]byte("abc")); err != nil {
			t.Fatal(err)
		}
		select {
		case <-ended:
			t.Fatal("the end was reported before the source ended")
		default:
		}
		testkit.Must(t, pw.Close())
		select {
		case <-ended:
		case <-time.After(patience):
			t.Fatal("the source's end was not seen")
		}
		if got, err := io.ReadAll(a); err != nil || string(got) != "abc" {
			t.Errorf("read %q (%v), want the bytes before the end", got, err)
		}
	})
	t.Run("a full buffer stops the reading of the source until its consumer takes some", func(t *testing.T) {
		src := newPaced()
		defer close(src.quit)
		a := newAhead(src, func() {})
		defer a.abort()
		for filled := 0; filled < aheadSize; {
			n := src.ask(t)
			give := min(n, aheadSize-filled)
			src.gives <- bytes.Repeat([]byte{'x'}, give)
			filled += give
		}
		if n, err := a.Read(make([]byte, 10)); n != 10 || err != nil {
			t.Fatalf("Read: %d, %v", n, err)
		}
		if n := src.ask(t); n != 10 {
			t.Errorf("with the buffer full and 10 bytes taken, the source was asked for %d", n)
		}
	})
	t.Run("abort ends a read that waits, and what is buffered is dropped", func(t *testing.T) {
		pr, pw := io.Pipe()
		defer pw.Close()
		a := newAhead(pr, func() {})
		got := make(chan error, 1)
		go func() {
			_, err := a.Read(make([]byte, 1))
			got <- err
		}()
		a.abort()
		select {
		case err := <-got:
			if err == nil {
				t.Error("an aborted read took no error")
			}
		case <-time.After(patience):
			t.Fatal("abort did not end the read")
		}
		b := newAhead(bytes.NewReader([]byte("abc")), func() {})
		b.abort()
		if n, err := b.Read(make([]byte, 8)); n != 0 || err == nil {
			t.Errorf("a read after abort: %d, %v; want nothing and an error", n, err)
		}
	})
}
