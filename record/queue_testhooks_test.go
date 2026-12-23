// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package record

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/testing/hooks"
)

func TestHeldLinesLost(t *testing.T) {
	t.Run("a line the trace's limit refuses loses the lines held after it, and what was held for them is given back",
		func(t *testing.T) {
			log := &stuckLog{entered: make(chan struct{}, 1), release: make(chan struct{})}
			s, dir, end := limitedServer(t, 1<<20, &trace.Limits{Lines: 1 << 20, Bytes: 1 << 30, Cost: 8 << 10}, log, nil)
			dear, cheap := testLine(1), testLine(2)
			for range 100 {
				dear.ReqHeaderList = append(dear.ReqHeaderList, trace.Field{Name: "a", Value: "b"})
			}
			first, second := s.q.reserve(1, size(&dear), false), s.q.reserve(1, size(&cheap), false)
			s.q.fill(first, dear)
			s.q.fill(second, cheap)
			<-log.entered
			if s.q.hold() {
				t.Error("a place for bodies is held once the trace refused a line")
			}
			close(log.release)
			end()
			tr, disk := readTrace(t, dir)
			if len(tr.Lines) != 0 || len(tr.Gaps) != 1 || tr.Gaps[0].Lost != 2 || tr.Stop == nil {
				t.Errorf("%d lines, gaps %+v, stop %v; want none, one gap of both, a stop", len(tr.Lines), tr.Gaps, tr.Stop)
			}
			if spent := s.w.Spent(); spent != disk {
				t.Errorf("%d bytes spent of the limit, %d on the disk", spent, disk)
			}
		})
	t.Run("a line lost with the gap before it to a disk fault gives back what was held for it", func(t *testing.T) {
		s, dir, end := limitedServer(t, 1<<20, nil, io.Discard, nil)
		s.q.mu.Lock()
		s.q.bytes = maxQueueBytes
		s.q.mu.Unlock()
		s.q.push(testLine(1))
		s.q.mu.Lock()
		s.q.bytes = 0
		s.q.mu.Unlock()
		var fail atomic.Bool
		fail.Store(true)
		hooks.OnTraceWrite(func(file string, n int) (int, error) {
			if file == trace.File && fail.CompareAndSwap(true, false) {
				return 0, errors.New("the disk refused it")
			}
			return n, nil
		})
		t.Cleanup(func() { hooks.OnTraceWrite(nil) })
		s.q.push(testLine(2))
		end()
		tr, disk := readTrace(t, dir)
		if len(tr.Lines) != 0 || len(tr.Gaps) != 1 || tr.Gaps[0].Lost != 2 || tr.Stop == nil {
			t.Errorf("%d lines, gaps %+v, stop %v; want none, one gap of both, a stop", len(tr.Lines), tr.Gaps, tr.Stop)
		}
		if spent := s.w.Spent(); spent != disk {
			t.Errorf("%d bytes spent of the limit, %d on the disk", spent, disk)
		}
	})
}

func TestPlaceSize(t *testing.T) {
	t.Run("an upload's place, with its parts and its answer's body, is sized for the line put in it", func(t *testing.T) {
		s, _, _ := limitedServer(t, 1<<20, nil, io.Discard, nil)
		sized := make(chan bool, 1)
		hooks.OnRecordWrite(func(int) {
			it := s.q.current()
			sized <- it.size == size(it.line)
		})
		t.Cleanup(func() { hooks.OnRecordWrite(nil) })
		const ct = "multipart/form-data; boundary=b"
		body := "--b\r\nContent-Disposition: form-data; name=\"p\"\r\nContent-Type: application/json\r\n\r\n{}\r\n" +
			"--b\r\nContent-Disposition: form-data; name=\"f\"; filename=\"f.bin\"\r\n\r\nfirmware\r\n--b--\r\n"
		x := &exch{s: s, seq: 1, line: testLine(1), path: "/up", cl: int64(len(body))}
		s.uploads = []string{"/up"}
		x.reqRec = x.requestRecorder(ct)
		fzFeed(t, x.reqRec, []byte(body), 7)
		resp := x.store("bodies/1.resp", MaxBodyStored)
		fzFeed(t, resp, []byte(`{"a":1}`), 7)
		x.complete(resp, "application/json", ct)
		if !<-sized {
			t.Error("the line put in the place is not the size the place was taken for")
		}
	})
}

// storedAnswer is the exchange seq answered with a body stored, completed: its line goes to the queue once the body
// reaches the disk.
func storedAnswer(t *testing.T, s *server, seq int) {
	t.Helper()
	x := &exch{s: s, seq: seq, line: testLine(seq)}
	resp := x.store("bodies/"+strconv.Itoa(seq)+".resp", MaxBodyStored)
	fzFeed(t, resp, []byte(`{"a":"`+strings.Repeat("b", 4<<10)+`"}`), 512)
	x.complete(resp, "application/json", "")
}

// noBodies fails the test when the trace in dir keeps a sidecar, or holds of its limit other than what it has on the
// disk.
func noBodies(t *testing.T, s *server, dir string) {
	t.Helper()
	_, disk := readTrace(t, dir)
	if left, _ := os.ReadDir(filepath.Join(dir, "bodies")); len(left) != 0 {
		t.Errorf("%d sidecars left that no line names", len(left))
	}
	if spent := s.w.Spent(); spent != disk {
		t.Errorf("%d bytes spent of the limit, %d on the disk", spent, disk)
	}
}

func TestLostLineBodies(t *testing.T) {
	failTrace := func(t *testing.T) {
		var fail atomic.Bool
		fail.Store(true)
		hooks.OnTraceWrite(func(file string, n int) (int, error) {
			if file == trace.File && fail.CompareAndSwap(true, false) {
				return 0, errors.New("the disk refused it")
			}
			return n, nil
		})
		t.Cleanup(func() { hooks.OnTraceWrite(nil) })
	}
	t.Run("a line lost with the gap before it to a disk fault removes its stored body and gives back its bytes",
		func(t *testing.T) {
			s, dir, end := limitedServer(t, 1<<20, nil, io.Discard, nil)
			s.q.mu.Lock()
			s.q.bytes = maxQueueBytes
			s.q.mu.Unlock()
			s.q.push(testLine(1))
			s.q.mu.Lock()
			s.q.bytes = 0
			s.q.mu.Unlock()
			failTrace(t)
			storedAnswer(t, s, 2)
			end()
			if tr, _ := readTrace(t, dir); len(tr.Lines) != 0 || len(tr.Gaps) != 1 || tr.Gaps[0].Lost != 2 {
				t.Errorf("%d lines, gaps %+v; want none, one gap of both", len(tr.Lines), tr.Gaps)
			}
			noBodies(t, s, dir)
		})
	t.Run("a line the disk refuses removes its stored body and gives back its bytes", func(t *testing.T) {
		s, dir, end := limitedServer(t, 1<<20, nil, io.Discard, nil)
		failTrace(t)
		storedAnswer(t, s, 1)
		end()
		if tr, _ := readTrace(t, dir); len(tr.Lines) != 0 || len(tr.Gaps) != 1 || tr.Gaps[0].Lost != 1 {
			t.Errorf("%d lines, gaps %+v; want none, one gap of it", len(tr.Lines), tr.Gaps)
		}
		noBodies(t, s, dir)
	})
	t.Run("an upload's line the disk refuses removes its parts' stored bodies and gives back their bytes", func(t *testing.T) {
		s, dir, end := limitedServer(t, 1<<20, nil, io.Discard, nil)
		failTrace(t)
		const ct = "multipart/form-data; boundary=b"
		body := "--b\r\nContent-Disposition: form-data; name=\"p\"\r\nContent-Type: application/json\r\n\r\n{}\r\n--b--\r\n"
		x := &exch{s: s, seq: 1, line: testLine(1), path: "/up", cl: int64(len(body))}
		s.uploads = []string{"/up"}
		x.reqRec = x.requestRecorder(ct)
		fzFeed(t, x.reqRec, []byte(body), 7)
		x.complete(nil, "", ct)
		end()
		if tr, _ := readTrace(t, dir); len(tr.Lines) != 0 || len(tr.Gaps) != 1 {
			t.Errorf("%d lines, gaps %+v; want none, one gap of it", len(tr.Lines), tr.Gaps)
		}
		noBodies(t, s, dir)
	})
	for _, c := range []struct {
		name string
		lim  *trace.Limits
		full bool
	}{
		{"a line whose body is stored, and which finds the queue full, removes its body and gives back its bytes", nil, true},
		{"a line whose body is stored, and which the trace's limit refuses a place, removes its body and gives back its bytes",
			&trace.Limits{Lines: 1 << 20, Bytes: 17 << 10, Cost: 1 << 30}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, dir, end := limitedServer(t, 1<<20, c.lim, io.Discard, nil)
			rec := s.store("bodies/1.resp", MaxBodyStored, "")
			fzFeed(t, rec, []byte(`{"a":"`+strings.Repeat("b", 4<<10)+`"}`), 512)
			l := testLine(1)
			l.RespBody = rec.body("application/json")
			if l.RespBody.Stored == 0 {
				t.Fatal("the body was not stored")
			}
			if c.full {
				s.q.mu.Lock()
				s.q.bytes = maxQueueBytes
				s.q.mu.Unlock()
			}
			s.write(l, sidecars(rec)...)
			end()
			if tr, _ := readTrace(t, dir); len(tr.Lines) != 0 || len(tr.Gaps) != 1 || tr.Gaps[0].Lost != 1 {
				t.Errorf("%d lines, gaps %+v; want none, one gap of it", len(tr.Lines), tr.Gaps)
			}
			noBodies(t, s, dir)
		})
	}
}
