// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package record

import (
	"errors"
	"io"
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
