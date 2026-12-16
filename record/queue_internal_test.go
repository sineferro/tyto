// SPDX-License-Identifier: BSD-3-Clause

package record

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/testing/testkit"
)

// stuckLog is a debug log whose writes wait until released.
type stuckLog struct {
	entered chan struct{}
	release chan struct{}
	mu      sync.Mutex
	got     bytes.Buffer
}

func (s *stuckLog) Write(p []byte) (int, error) {
	select {
	case s.entered <- struct{}{}:
	default:
	}
	<-s.release
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.got.Write(p)
}

func TestDebugLogOffTheDataPath(t *testing.T) {
	t.Run("a line is handed to the writer while the debug log's disk holds it, and the log names it after", func(t *testing.T) {
		w, _ := testTrace(t, "q")
		log := &stuckLog{entered: make(chan struct{}, 1), release: make(chan struct{})}
		s := &server{w: w, queueMax: 4, debug: slog.New(slog.NewJSONHandler(log, nil))}
		s.q = newQueue(s)
		// On the data path, this would wait for the release below, which comes only once it has returned.
		s.q.push(trace.Line{Seq: 1, T: 1, Label: "q", Conn: 3, Method: "GET", Path: "/redfish/v1/", RawPath: "/redfish/v1/",
			Auth: "none", ReqHeaderList: []trace.Field{}, RespHeaderList: []trace.Field{}, Status: trace.Status{Code: 200}})
		<-log.entered
		close(log.release)
		s.q.finish(trace.Stop{T: 2})
		<-s.q.done
		testkit.Must(t, w.Close())
		log.mu.Lock()
		defer log.mu.Unlock()
		if got := log.got.String(); !strings.Contains(got, `"seq":1`) || !strings.Contains(got, `"status":200`) {
			t.Errorf("the debug log %q names no answer 200 to seq 1", got)
		}
	})
}

func TestLimitWarningOffTheDataPath(t *testing.T) {
	t.Run("lines the trace's limit refuses are lost and counted while the run's log holds its warning, which it then "+
		"has once", func(t *testing.T) {
		log := &stuckLog{entered: make(chan struct{}, 1), release: make(chan struct{})}
		// Room for the last records, and not for a line's bytes held.
		s, dir, end := limitedServer(t, 1<<20, &trace.Limits{Lines: 1 << 20, Bytes: 17 << 10, Cost: 1 << 30}, log, nil)
		// On the data path, these would wait for the release below, which comes only once they have returned.
		s.q.push(testLine(1))
		s.q.push(testLine(2))
		if s.q.hold() {
			t.Error("a place for bodies is held past the trace's limit")
		}
		<-log.entered
		close(log.release)
		end()
		log.mu.Lock()
		defer log.mu.Unlock()
		if got := strings.Count(log.got.String(), "the trace is at its limits"); got != 1 {
			t.Errorf("the run's log %q warns of the limit %d times, want once", log.got.String(), got)
		}
		tr, _ := readTrace(t, dir)
		if len(tr.Lines) != 0 || len(tr.Gaps) != 1 || tr.Gaps[0].Lost != 2 || tr.Stop == nil || s.gaps != 2 {
			t.Errorf("%d lines, gaps %+v, stop %v, %d counted lost; want none, one gap of both, a stop, 2",
				len(tr.Lines), tr.Gaps, tr.Stop, s.gaps)
		}
	})
}

func TestLineSize(t *testing.T) {
	hash := sha256.Sum256(nil)
	empty := hex.EncodeToString(hash[:])
	base := func(seq int) trace.Line {
		return trace.Line{Seq: seq, Label: "leveller", Method: "POST", Path: "/up", RawPath: "/up", Auth: "none",
			ReqHeaderList: []trace.Field{}, RespHeaderList: []trace.Field{}, Status: trace.Status{Code: 200}}
	}
	// The texts that cost the most written for what they hold: a byte that is not UTF-8, written as an object of
	// its base64, and a run of quotes, each escaped.
	odd, quotes := trace.Text("\xff"), trace.Text(strings.Repeat(`"`, 1<<10))
	fields := func(n int) []trace.Field {
		out := make([]trace.Field, n)
		for i := range out {
			out[i] = trace.Field{Name: odd, Value: odd}
		}
		return out
	}
	value := odd
	lines := map[string]func(seq int) trace.Line{
		"every header a run of quotes": func(seq int) trace.Line {
			l := base(seq)
			for range trace.MaxFields {
				l.ReqHeaderList = append(l.ReqHeaderList, trace.Field{Name: "a", Value: quotes})
			}
			return l
		},
		"every header list full of the shortest headers": func(seq int) trace.Line {
			l := base(seq)
			l.ReqHeaderList, l.RespHeaderList, l.Trailers = fields(trace.MaxFields), fields(trace.MaxFields),
				fields(trace.MaxFields)
			for range trace.MaxInterim {
				l.Interim = append(l.Interim, trace.Interim{Status: 100, Headers: fields(trace.MaxFields)})
			}
			return l
		},
		"the query full of the shortest parameters": func(seq int) trace.Line {
			l := base(seq)
			for range trace.MaxParams {
				l.Query = append(l.Query, trace.Param{Name: odd, Value: &value})
			}
			return l
		},
		"a label of control characters": func(seq int) trace.Line {
			l := base(seq)
			l.Label = strings.Repeat("\x01", 1<<10)
			return l
		},
		"an upload's parts, each with the shortest headers": func(seq int) trace.Line {
			l := base(seq)
			l.ReqBody = &trace.Body{SHA256: empty, Reason: trace.ReasonUpload, Type: "multipart/form-data; boundary=b"}
			for i := range trace.MaxParts {
				l.ReqBody.Parts = append(l.ReqBody.Parts, trace.Part{Headers: fields(trace.MaxFields), SHA256: empty,
					Len: 1 << 40, File: "bodies/" + strconv.Itoa(seq) + ".req." + strconv.Itoa(i+1)})
			}
			return l
		},
	}
	// The writer may write a gap before a line, and the role, after its bytes were held.
	before := func() int64 {
		w, dir := testTrace(t, "records")
		defer w.Close()
		path := filepath.Join(dir, trace.File)
		start, err := os.Stat(path)
		testkit.Must(t, err)
		testkit.Must(t, w.Role(strings.Repeat(`"`, trace.MaxRole)))
		testkit.Must(t, w.Gap(trace.Gap{Lost: math.MaxInt, From: math.MaxFloat64, To: math.MaxFloat64}))
		end, err := os.Stat(path)
		testkit.Must(t, err)
		return end.Size() - start.Size()
	}()
	t.Run("what a line counts is no less than what it writes and the longest gap and role written before it", func(t *testing.T) {
		w, dir := testTrace(t, "leveller")
		defer w.Close()
		path := filepath.Join(dir, trace.File)
		seq := 0
		for name, build := range lines {
			seq++
			at, err := os.Stat(path)
			testkit.Must(t, err)
			l := build(seq)
			if err := w.Add(l); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			after, err := os.Stat(path)
			testkit.Must(t, err)
			if written := after.Size() - at.Size(); size(&l) < written+before {
				t.Errorf("%s: counted %d bytes, wrote %d after %d of records", name, size(&l), written, before)
			}
		}
	})
}
