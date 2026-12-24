// SPDX-License-Identifier: BSD-3-Clause

package https

import (
	"bufio"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/tyto/controller"
)

// written is a connection that notes each write deadline set on it.
type written struct{ set []time.Time }

func (w *written) SetWriteDeadline(t time.Time) error { w.set = append(w.set, t); return nil }

func TestWriteDeadlines(t *testing.T) {
	const guard = time.Minute
	// last fails the test unless w's nth deadline is its last, a guard from an instant between before and now.
	last := func(t *testing.T, w *written, n int, before time.Time) {
		t.Helper()
		if len(w.set) != n || w.set[n-1].Before(before.Add(guard)) || w.set[n-1].After(time.Now().Add(guard)) {
			t.Fatalf("the deadlines are %v, want %d, the last a guard from now", w.set, n)
		}
	}
	t.Run("each part renews the guard until the answer is hurried, and none after", func(t *testing.T) {
		w := &written{}
		wr := &writing{conn: w, guard: guard}
		for i := range 3 {
			before := time.Now()
			if err := wr.renew(); err != nil {
				t.Fatal(err)
			}
			last(t, w, i+1, before)
		}
		before := time.Now()
		wr.hurry()
		last(t, w, 4, before)
		if err := wr.renew(); err != nil {
			t.Fatal(err)
		}
		last(t, w, 4, before)
	})
	t.Run("a renewal that races with the hurry never undoes its deadline", func(t *testing.T) {
		w := &written{}
		wr := &writing{conn: w, guard: guard}
		renewing, hurried := make(chan struct{}), make(chan struct{})
		var wg sync.WaitGroup
		wg.Go(func() {
			for i := 0; ; i++ {
				_ = wr.renew()
				if i == 0 {
					close(renewing)
				}
				select {
				case <-hurried:
					_ = wr.renew()
					return
				default:
				}
			}
		})
		<-renewing
		wr.hurry()
		wr.mu.Lock()
		n := len(w.set)
		wr.mu.Unlock()
		close(hurried)
		wg.Wait()
		if len(w.set) != n {
			t.Errorf("%d deadlines were set after the hurry's, want none", len(w.set)-n)
		}
	})
}

func TestHurriedAnswers(t *testing.T) {
	const part = 1 << 20
	parts := func(n int) [][]byte {
		out, one := make([][]byte, n), make([]byte, part)
		for i := range out {
			out[i] = one
		}
		return out
	}
	// asked serves a to one client under guard and gives its answer, the head read.
	asked := func(t *testing.T, a controller.Answer, guard time.Duration) *http.Response {
		t.Helper()
		c := tlsDial(t, startedWith(t, &scripted{answer: a}, listening(t), clock.NewDriven(epoch),
			Limits{Conns: defaults.Conns, Guard: guard}))
		if err := c.SetReadDeadline(time.Now().Add(failsafe)); err != nil {
			t.Fatal(err)
		}
		send(t, c, "GET /x HTTP/1.1\r\n\r\n")
		resp, err := http.ReadResponse(bufio.NewReader(c), nil)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	t.Run("a client still reading a guard after the hurry is cut, and the answer is done", func(t *testing.T) {
		hurry, done := make(chan func(), 1), make(chan struct{})
		resp := asked(t, controller.Answer{Status: 200, Parts: parts(1 << 17), Done: func() { close(done) },
			Waited: func(f func()) { hurry <- f }}, time.Second)
		(<-hurry)()
		if n, err := io.Copy(io.Discard, resp.Body); err == nil {
			t.Errorf("the client read all %d bytes, want it cut", n)
		}
		select {
		case <-done:
		case <-time.After(failsafe):
			t.Error("the answer was never done")
		}
	})
	t.Run("an answer hurried as it begins is whole where the client reads it in time", func(t *testing.T) {
		resp := asked(t, controller.Answer{Status: 200, Parts: parts(32), Waited: func(f func()) { f() }}, failsafe)
		if n, err := io.Copy(io.Discard, resp.Body); err != nil || n != 32*part {
			t.Errorf("the client read %d bytes, %v; want all %d", n, err, 32*part)
		}
	})
}
