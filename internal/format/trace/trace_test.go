// SPDX-License-Identifier: BSD-3-Clause

package trace_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/internal/marker"
)

var epoch = time.Date(2030, 6, 3, 9, 0, 0, 0, time.UTC)

// planted is what a hostile trace carries where an error might quote it.
const planted = "QUOTED-BY-THE-TRACE"

func sum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func text(s string) *trace.Text {
	t := trace.Text(s)
	return &t
}

func newDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "out")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func header() trace.Header {
	return trace.Header{Format: trace.Format, Proxy: "tyto record 0.5.0", Mode: "local", Label: "leveller", Start: epoch,
		DownstreamSHA256: sum([]byte("leaf")), Upstream: "bmc.example:443"}
}

// line is a request line of seq with every field set, bytes JSON cannot hold as a string included.
func line(seq int) trace.Line {
	return trace.Line{
		Seq: seq, T: 1.204, Label: "leveller", Conn: 2, Method: "PATCH", Path: "/redfish/v1/Systems/{id1}",
		RawPath: "/redfish/v1/Systems/caf\xe9", RawQuery: "$select=Id&serial=S1",
		Query:      []trace.Param{{Name: "$select", Value: text("Id")}, {Name: "serial"}},
		Auth:       "session",
		ReqHeaders: trace.ReqFlags{IfMatch: true, ContentType: "application/json", ODataVersion: true},
		ReqHeaderList: []trace.Field{{Name: "X-Auth-Token", Value: "tok"}, {Name: "If-Match", Value: `"77"`},
			{Name: "x-obs", Value: "caf\xe9"}, {Name: "X-Dup", Value: "1"}, {Name: "X-Dup", Value: "2"}},
		RespHeaderList: []trace.Field{{Name: "Content-Type", Value: "application/json"}, {Name: "X-Raw", Value: "\xff\xfe"}},
		Interim:        []trace.Interim{{Status: 102, Headers: []trace.Field{{Name: "X-Progress", Value: "1"}}}},
		Trailers:       []trace.Field{{Name: "X-Trailer", Value: "t"}},
		ReqBody: &trace.Body{File: bodyName(seq, "req"), Len: 58, SHA256: sum([]byte("req")), Type: "application/json",
			Stored: 58},
		RespBody: &trace.Body{File: bodyName(seq, "resp"), Len: 412, SHA256: sum([]byte("resp")), Type: "application/json",
			Stored: 100, Truncated: true},
		ReqBytes: 58, RespBytes: 412, Status: trace.Status{Code: 412},
		RespHeaders: trace.RespFlags{ETag: true, Location: "/redfish/v1/TaskService/Tasks/{id2}", RetryAfter: "30"},
		TTFBMs:      180, DurMs: 183, ProxyMs: 0.4, AbsIDs: 3, Rewrites: 1, TaskOf: seq - 1,
	}
}

func bodyName(seq int, side string) string { return "bodies/" + strconv.Itoa(seq) + "." + side }

// upload is a line whose request body was not stored: its parts' headers and hashes, a part that is not a
// file kept whole.
func upload(seq int) trace.Line {
	l := line(seq)
	l.Status = trace.Status{Failure: trace.Reset}
	l.ReqBody = &trace.Body{Len: 4 << 20, SHA256: sum([]byte("upload")), Type: "multipart/form-data; boundary=b",
		Reason: trace.ReasonUpload,
		Parts: []trace.Part{
			{Headers: []trace.Field{{Name: "Content-Disposition", Value: `form-data; name="UpdateParameters"`}}, Len: 20,
				SHA256: sum([]byte("params")), File: bodyName(seq, "req") + ".1"},
			{Headers: []trace.Field{{Name: "Content-Disposition", Value: `form-data; name="UpdateFile"; filename="fw.bin"`}},
				Len: 4<<20 - 300, SHA256: sum([]byte("file")), Reason: trace.ReasonUpload},
		}}
	l.RespBody = nil
	l.Status = trace.Status{Code: 799}
	return l
}

func create(t *testing.T, dir string) *trace.Writer {
	t.Helper()
	w, err := trace.Create(dir, header(), 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func addAll(t *testing.T, w *trace.Writer, ls ...trace.Line) {
	t.Helper()
	for _, l := range ls {
		if err := w.Add(l); err != nil {
			t.Fatalf("Add of seq %d: %v", l.Seq, err)
		}
	}
}

// closeAndRead closes w and reads back the trace it wrote in dir.
func closeAndRead(t *testing.T, w *trace.Writer, dir string) *trace.Trace {
	t.Helper()
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return read(t, filepath.Join(dir, trace.File))
}

func read(t *testing.T, path string) *trace.Trace {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	tr, err := trace.Read(f, trace.DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

func readBytes(b []byte, lim trace.Limits) (*trace.Trace, error) {
	return trace.Read(bytes.NewReader(b), lim)
}

// costly are limits of lines and bytes whose cost is never the one reached.
func costly(lines int, bytes int64) trace.Limits {
	return trace.Limits{Lines: lines, Bytes: bytes, Cost: 1 << 30}
}

func size(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Size()
}

func TestRoundTrip(t *testing.T) {
	t.Run("every field, bytes JSON cannot hold as a string included, reads back as written", func(t *testing.T) {
		dir := newDir(t)
		w := create(t, dir)
		want := []trace.Line{line(1), upload(2), line(3)}
		want[2].Status = trace.Status{Failure: trace.Timeout}
		addAll(t, w, want...)
		got := closeAndRead(t, w, dir)
		if !got.Header.Start.Equal(epoch) {
			t.Errorf("start %v, want %v", got.Header.Start, epoch)
		}
		h := header()
		got.Header.Start, h.Start = time.Time{}, time.Time{}
		if !reflect.DeepEqual(got.Header, h) {
			t.Errorf("header %+v, want %+v", got.Header, h)
		}
		if !reflect.DeepEqual(got.Lines, want) {
			t.Errorf("lines\n%+v\nwant\n%+v", got.Lines, want)
		}
	})
	t.Run("valid UTF-8 is a JSON string, other bytes an object of their base64; statuses numbers or names", func(t *testing.T) {
		dir := newDir(t)
		w := create(t, dir)
		l := line(1)
		f := upload(2)
		f.Status = trace.Status{Failure: trace.Reset}
		addAll(t, w, l, f)
		raw, err := os.ReadFile(filepath.Join(dir, trace.File))
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{
			`["x-obs",{"base64":"Y2Fm6Q=="}]`, `["X-Auth-Token","tok"]`, `["X-Dup","1"],["X-Dup","2"]`,
			`"rawPath":{"base64":"` + base64.StdEncoding.EncodeToString([]byte(l.RawPath)) + `"}`,
			`"query":[["$select","Id"],["serial"]]`, `"status":412`, `"status":"reset"`,
		} {
			if !bytes.Contains(raw, []byte(want)) {
				t.Errorf("the trace lacks %s:\n%s", want, raw)
			}
		}
		if bytes.Contains(raw, []byte(`"base64":"dG9r"`)) {
			t.Error("a value that is valid UTF-8 was written as base64")
		}
	})
}

func TestCreate(t *testing.T) {
	t.Run("the marker is written first, then the trace with its header line, both private", func(t *testing.T) {
		dir := newDir(t)
		w := create(t, dir)
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
			info, err := e.Info()
			if err != nil {
				t.Fatal(err)
			}
			if perm := info.Mode().Perm(); !info.IsDir() && perm != 0o600 {
				t.Errorf("%s is %o, want 600", e.Name(), perm)
			}
		}
		if ok, err := marker.Present(os.DirFS(dir)); err != nil || !ok {
			t.Errorf("marker present %v (%v), want true", ok, err)
		}
		if !reflect.DeepEqual(names, []string{marker.Name, trace.File}) && !reflect.DeepEqual(names, []string{marker.Name,
			"bodies", trace.File}) {
			t.Errorf("entries %v, want the marker and the trace", names)
		}
		if got := read(t, filepath.Join(dir, trace.File)); len(got.Lines) != 0 || got.Header.Label != "leveller" {
			t.Errorf("read back %+v, want the header alone", got)
		}
	})
	t.Run("a directory that is not empty is refused and nothing is written there; an empty one is taken", func(t *testing.T) {
		dir := newDir(t)
		if err := os.WriteFile(filepath.Join(dir, "other"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := trace.Create(dir, header(), 1<<30); err == nil {
			t.Fatal("Create took a directory that is not empty")
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 1 {
			t.Errorf("the refused Create left %d entries, want the one there before", len(entries))
		}
		if _, err := trace.Create(newDir(t), header(), 1<<30); err != nil {
			t.Errorf("Create of an empty directory: %v", err)
		}
	})
	t.Run("a header Read would refuse is refused and nothing is written", func(t *testing.T) {
		dir := newDir(t)
		h := header()
		h.Format = 2
		if _, err := trace.Create(dir, h, 1<<30); !errors.Is(err, trace.ErrMalformed) {
			t.Fatalf("Create of a format 2 header: %v, want ErrMalformed", err)
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 0 {
			t.Errorf("the refused Create left %d entries", len(entries))
		}
	})
}

// refusals are edits of a valid line that Add must refuse.
var refusals = map[string]func(*trace.Line){
	"a sequence number already written": func(l *trace.Line) { l.Seq = 1 },
	"no status":                         func(l *trace.Line) { l.Status = trace.Status{} },
	"a code and a failure":              func(l *trace.Line) { l.Status = trace.Status{Code: 200, Failure: trace.Reset} },
	"a body file of no side":            func(l *trace.Line) { l.RespBody.File = "bodies/2.body" },
	"truncated with all of it stored":   func(l *trace.Line) { l.RespBody.Stored = l.RespBody.Len },
	"bytes stored with no file":         func(l *trace.Line) { l.RespBody.File = "" },
	"a reason on a stored body":         func(l *trace.Line) { l.RespBody.Reason = trace.ReasonSize },
	"an unknown reason": func(l *trace.Line) {
		l.ReqBody = &trace.Body{Len: 5, SHA256: sum([]byte("12345")), Type: "x", Reason: planted}
	},
	"a body neither stored, cut nor given a reason": func(l *trace.Line) {
		l.ReqBody = &trace.Body{Len: 5, SHA256: sum([]byte("12345")), Type: "x"}
	},
	"a body not stored by rule but flagged cut": func(l *trace.Line) {
		l.ReqBody = &trace.Body{Len: 5, SHA256: sum([]byte("12345")), Type: "x", Truncated: true, Reason: trace.ReasonSize}
	},
	"a part with a file and a reason": func(l *trace.Line) {
		u := upload(2)
		u.ReqBody.Parts[0].Reason = trace.ReasonSize
		l.ReqBody = u.ReqBody
	},
	"more parts than MaxParts": func(l *trace.Line) {
		u := upload(2)
		for len(u.ReqBody.Parts) <= trace.MaxParts {
			u.ReqBody.Parts = append(u.ReqBody.Parts, trace.Part{Headers: []trace.Field{}, Len: 0, SHA256: sum(nil),
				Reason: trace.ReasonUpload})
		}
		l.ReqBody = u.ReqBody
	},
	"a header list over MaxFields": func(l *trace.Line) {
		for len(l.ReqHeaderList) <= trace.MaxFields {
			l.ReqHeaderList = append(l.ReqHeaderList, trace.Field{Name: "X", Value: "1"})
		}
	},
	"more query parameters than MaxParams": func(l *trace.Line) {
		for len(l.Query) <= trace.MaxParams {
			l.Query = append(l.Query, trace.Param{Name: "x"})
		}
	},
	"an interim that is not 1xx": func(l *trace.Line) { l.Interim = []trace.Interim{{Status: 200, Headers: []trace.Field{}}} },
	"more interims than MaxInterim": func(l *trace.Line) {
		for len(l.Interim) <= trace.MaxInterim {
			l.Interim = append(l.Interim, trace.Interim{Status: 100, Headers: []trace.Field{}})
		}
	},
}

func TestAdd(t *testing.T) {
	for name, edit := range refusals {
		t.Run("refused, writing nothing: "+name, func(t *testing.T) {
			dir := newDir(t)
			w := create(t, dir)
			addAll(t, w, line(1))
			path := filepath.Join(dir, trace.File)
			before := size(t, path)
			l := line(2)
			edit(&l)
			err := w.Add(l)
			if !errors.Is(err, trace.ErrMalformed) && !errors.Is(err, trace.ErrOver) {
				t.Fatalf("Add: %v, want ErrMalformed or ErrOver", err)
			}
			if strings.Contains(err.Error(), planted) {
				t.Errorf("the refusal quotes the line: %v", err)
			}
			if size(t, path) != before {
				t.Error("a refused line was written")
			}
			if err := w.Add(line(2)); err != nil {
				t.Errorf("a valid line after the refusal: %v", err)
			}
		})
	}
	t.Run("a line of exactly MaxLine bytes is taken, one byte more refused, writing nothing", func(t *testing.T) {
		if trace.RaceDetector {
			t.Skip("one writer's Add on one goroutine")
		}
		dir := newDir(t)
		w := create(t, dir)
		path := filepath.Join(dir, trace.File)
		padded := func(seq, n int) trace.Line {
			l := line(seq)
			l.TaskOf = 0
			l.ReqHeaderList = append(l.ReqHeaderList, trace.Field{Name: "X-Pad", Value: trace.Text(strings.Repeat("x", n))})
			return l
		}
		before := size(t, path)
		addAll(t, w, padded(1, 1000))
		pad := trace.MaxLine - int(size(t, path)-before) + 1000
		before = size(t, path)
		if err := w.Add(padded(3, pad+1)); !errors.Is(err, trace.ErrOver) && !errors.Is(err, trace.ErrMalformed) {
			t.Fatalf("a line of MaxLine+1 bytes: %v, want refused", err)
		}
		if size(t, path) != before {
			t.Error("the refused line was written")
		}
		if err := w.Add(padded(2, pad)); err != nil {
			t.Fatalf("a line of MaxLine bytes: %v", err)
		}
		if got := size(t, path) - before; got != trace.MaxLine {
			t.Fatalf("the line took %d bytes, want %d", got, trace.MaxLine)
		}
		if got := read(t, path); len(got.Lines) != 2 {
			t.Errorf("read back %d lines, want 2", len(got.Lines))
		}
	})
	t.Run("the worst-case line, every head of an exchange at its limit in bytes JSON escapes, is taken", func(t *testing.T) {
		if trace.RaceDetector {
			t.Skip("one writer's Add on one goroutine")
		}
		dir := newDir(t)
		w := create(t, dir)
		head := func() []trace.Field {
			// About 1 MiB of quotes and backslashes in 255 header lines: each byte escapes to two.
			var f []trace.Field
			for range 255 {
				f = append(f, trace.Field{Name: "X-Q", Value: trace.Text(strings.Repeat(`"\`, 2040))})
			}
			return f
		}
		l := line(1)
		l.ReqHeaderList, l.RespHeaderList, l.Trailers = head(), head(), head()
		l.Interim = nil
		for range trace.MaxInterim {
			l.Interim = append(l.Interim, trace.Interim{Status: 100, Headers: head()})
		}
		if err := w.Add(l); err != nil {
			t.Fatalf("Add: %v", err)
		}
		if got := read(t, filepath.Join(dir, trace.File)); len(got.Lines) != 1 || !reflect.DeepEqual(got.Lines[0], l) {
			t.Error("the worst-case line does not read back as written")
		}
	})
	t.Run("a write the disk cuts short leaves no part of its line, and the next line reads", func(t *testing.T) {
		signal.Ignore(syscall.SIGXFSZ)
		dir := newDir(t)
		w := create(t, dir)
		addAll(t, w, line(1))
		path := filepath.Join(dir, trace.File)
		before := size(t, path)
		var old syscall.Rlimit
		if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &old); err != nil {
			t.Fatal(err)
		}
		short := old
		setLimit(&short.Cur, before+100)
		if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &short); err != nil {
			t.Fatal(err)
		}
		err := w.Add(line(2))
		if rerr := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &old); rerr != nil {
			t.Fatal(rerr)
		}
		if err == nil {
			t.Fatal("a line the disk had no room for was taken")
		}
		if got := size(t, path); got != before {
			t.Errorf("the trace is %d bytes after the failed write, want the %d before it", got, before)
		}
		addAll(t, w, line(3))
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		got := read(t, path)
		if len(got.Lines) != 2 || got.Lines[0].Seq != 1 || got.Lines[1].Seq != 3 {
			t.Errorf("read back %d lines, want seqs 1 and 3", len(got.Lines))
		}
	})
	t.Run("a run of lines in seq order costs the writer no memory per line", func(t *testing.T) {
		if trace.RaceDetector {
			t.Skip("one writer's Add on one goroutine")
		}
		dir := newDir(t)
		w := create(t, dir)
		l := trace.Line{Label: "l", Auth: "none", Status: trace.Status{Code: 200}}
		const n = 100_000
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		for i := 1; i <= n; i++ {
			l.Seq = i
			addAll(t, w, l)
		}
		runtime.GC()
		runtime.ReadMemStats(&after)
		if grew := int64(after.HeapInuse) - int64(before.HeapInuse); grew > 1536<<10 {
			t.Errorf("the writer's heap grew %d KiB over %d lines", grew>>10, n)
		}
		l.Seq = n / 2
		if err := w.Add(l); !errors.Is(err, trace.ErrMalformed) {
			t.Errorf("a seq from the run written again: %v, want ErrMalformed", err)
		}
	})
	t.Run("an answer with no body has a body of length 0 and no sidecar", func(t *testing.T) {
		dir := newDir(t)
		w := create(t, dir)
		l := line(1)
		l.Status = trace.Status{Code: 204}
		l.RespBody = &trace.Body{Len: 0, SHA256: sum(nil), Type: "application/json"}
		l.RespBytes = 0
		addAll(t, w, l)
		if got := read(t, filepath.Join(dir, trace.File)); len(got.Lines) != 1 || !reflect.DeepEqual(got.Lines[0], l) {
			t.Errorf("read back %+v", got.Lines)
		}
	})
	t.Run("a body whose sidecar could not be made is recorded with that reason", func(t *testing.T) {
		dir := newDir(t)
		w := create(t, dir)
		l := line(1)
		l.ReqBody = &trace.Body{Len: 58, SHA256: sum([]byte("req")), Type: "application/json", Reason: trace.ReasonError}
		addAll(t, w, l)
		got := read(t, filepath.Join(dir, trace.File))
		if len(got.Lines) != 1 || got.Lines[0].ReqBody.Reason != trace.ReasonError {
			t.Errorf("read back %+v", got.Lines)
		}
	})
	t.Run("seq is unique, not ordered: lines complete out of arrival order", func(t *testing.T) {
		dir := newDir(t)
		w := create(t, dir)
		for _, seq := range []int{3, 1, 2} {
			if err := w.Add(line(seq)); err != nil {
				t.Fatalf("seq %d: %v", seq, err)
			}
		}
		got := read(t, filepath.Join(dir, trace.File))
		if len(got.Lines) != 3 || got.Lines[0].Seq != 3 || got.Lines[1].Seq != 1 || got.Lines[2].Seq != 2 {
			t.Errorf("read back %d lines", len(got.Lines))
		}
	})
}

func TestSidecar(t *testing.T) {
	data := bytes.Repeat([]byte("0123456789"), 30)
	stream := func(t *testing.T, s *trace.Sidecar, b []byte) {
		t.Helper()
		for len(b) > 0 {
			n := min(7, len(b))
			if got, err := s.Write(b[:n]); got != n || err != nil {
				t.Fatalf("Write took %d of %d (%v); a sidecar write never fails", got, n, err)
			}
			b = b[n:]
		}
	}
	stored := func(t *testing.T, dir string, b trace.Body) []byte {
		t.Helper()
		got, err := os.ReadFile(filepath.Join(dir, b.File))
		if err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(filepath.Join(dir, b.File))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("%s is %o, want 600", b.File, info.Mode().Perm())
		}
		return got
	}
	for _, c := range []struct {
		name string
		cap  int64
		want trace.Body
	}{
		{"a body under its cap is stored whole", 1 << 20,
			trace.Body{File: "bodies/1.resp", Len: int64(len(data)), SHA256: sum(data), Stored: int64(len(data))}},
		{"past its cap a body is counted and hashed whole, stored to the cap, and flagged", 100,
			trace.Body{File: "bodies/1.resp", Len: int64(len(data)), SHA256: sum(data), Stored: 100, Truncated: true}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := newDir(t)
			w := create(t, dir)
			s, err := w.Sidecar("bodies/1.resp", c.cap)
			if err != nil {
				t.Fatal(err)
			}
			stream(t, s, data)
			b, err := s.Close()
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(b, c.want) {
				t.Errorf("body %+v, want %+v", b, c.want)
			}
			if got := stored(t, dir, b); !bytes.Equal(got, data[:c.want.Stored]) {
				t.Errorf("sidecar holds %d bytes, want the first %d", len(got), c.want.Stored)
			}
		})
	}
	t.Run("the trace's own cap bounds all sidecars together", func(t *testing.T) {
		dir := newDir(t)
		w, err := trace.Create(dir, header(), 400)
		if err != nil {
			t.Fatal(err)
		}
		var total int64
		for i, name := range []string{"bodies/1.req", "bodies/1.resp", "bodies/2.resp"} {
			s, err := w.Sidecar(name, 1<<20)
			if err != nil {
				t.Fatal(err)
			}
			stream(t, s, data)
			b, err := s.Close()
			if err != nil {
				t.Fatal(err)
			}
			if b.Len != int64(len(data)) || b.SHA256 != sum(data) {
				t.Errorf("sidecar %d: len %d hash %s, want the whole body's", i, b.Len, b.SHA256)
			}
			if b.Truncated != (b.Stored < b.Len) {
				t.Errorf("sidecar %d: stored %d of %d, truncated %v", i, b.Stored, b.Len, b.Truncated)
			}
			if b.File != "" {
				total += int64(len(stored(t, dir, b)))
			}
		}
		if total != 400 {
			t.Errorf("the sidecars hold %d bytes, want the trace's cap of 400", total)
		}
	})
	t.Run("a dropped sidecar is removed and gives its bytes back to the trace's cap", func(t *testing.T) {
		for _, drop := range []bool{true, false} {
			dir := newDir(t)
			w, err := trace.Create(dir, header(), 400)
			if err != nil {
				t.Fatal(err)
			}
			s, err := w.Sidecar("bodies/1.req.1", 1<<20)
			if err != nil {
				t.Fatal(err)
			}
			stream(t, s, data)
			if _, err := s.Close(); err != nil {
				t.Fatal(err)
			}
			if drop {
				s.Drop()
				if _, err := os.Stat(filepath.Join(dir, "bodies/1.req.1")); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("the dropped sidecar is still there: %v", err)
				}
			}
			next, err := w.Sidecar("bodies/2.req", 1<<20)
			if err != nil {
				t.Fatal(err)
			}
			stream(t, next, data)
			b, err := next.Close()
			if err != nil {
				t.Fatal(err)
			}
			want := int64(100)
			if drop {
				want = int64(len(data))
			}
			if b.Stored != want {
				t.Errorf("dropped %v: the next sidecar stored %d, want %d", drop, b.Stored, want)
			}
		}
	})
	t.Run("a name that is not a sidecar's, or one taken, is refused", func(t *testing.T) {
		dir := newDir(t)
		w := create(t, dir)
		if _, err := w.Sidecar("bodies/3.req.2", 10); err != nil {
			t.Fatalf("a part's sidecar: %v", err)
		}
		for _, name := range []string{"../x", "bodies/../../x", "/tmp/x", "bodies/1.body", "bodies/a.req", "bodies/1.req/x",
			"bodies/0.req", "bodies/-1.req", "bodies/1.req.", "bodies/1.req.x", "trace.jsonl", "bodies/3.req.2", ""} {
			if _, err := w.Sidecar(name, 10); err == nil {
				t.Errorf("Sidecar took %q", name)
			}
		}
		if _, err := os.Stat(filepath.Join(filepath.Dir(dir), "x")); !errors.Is(err, os.ErrNotExist) {
			t.Error("a refused name made a file outside the output")
		}
	})
}

// validTrace is a trace written by hand, so the reader is held to the format rather than to the writer.
func validTrace() (head, first string) {
	head = `{"format":1,"proxy":"tyto record 0.5.0","mode":"local","label":"leveller","start":"2030-06-03T09:00:00Z",` +
		`"downstreamSha256":"` + sum([]byte("leaf")) + `","upstream":"127.0.0.1:8443"}`
	first = `{"seq":1,"t":0.25,"label":"leveller","conn":1,"method":"GET","path":"/redfish/v1/Systems/{id1}",` +
		`"rawPath":"/redfish/v1/Systems/1A2B","rawQuery":"","query":[],"auth":"none",` +
		`"reqHeaders":{"ifMatch":false,"ifNoneMatch":false,"odataVersion":false},` +
		`"reqHeaderList":[["Host","127.0.0.1:8443"]],"respHeaderList":[["Content-Type","application/json"]],` +
		`"respBody":{"file":"bodies/1.resp","len":2,"sha256":"` + sum([]byte("{}")) + `","type":"application/json","stored":2},` +
		`"reqBytes":0,"respBytes":2,"status":200,"respHeaders":{"etag":false},"ttfb_ms":3,"dur_ms":4,"proxy_ms":0.5,` +
		`"absIds":0,"rewrites":0}`
	return head, first
}

// hostile are traces Read must refuse, each a valid one broken one way.
func hostile() map[string]string {
	head, first := validTrace()
	return map[string]string{
		"empty":                        "",
		"not JSON":                     planted + "\n",
		"no header":                    first + "\n",
		"format 2":                     strings.Replace(head, `"format":1`, `"format":2`, 1) + "\n" + first + "\n",
		"an unknown mode":              strings.Replace(head, `"mode":"local"`, `"mode":"`+planted+`"`, 1) + "\n",
		"an unknown header key":        strings.Replace(head, `{`, `{"`+planted+`":1,`, 1) + "\n",
		"an unknown line key":          head + "\n" + strings.Replace(first, `{`, `{"`+planted+`":1,`, 1) + "\n",
		"a key twice":                  head + "\n" + strings.Replace(first, `"conn":1`, `"conn":1,"conn":2`, 1) + "\n",
		"a null":                       head + "\n" + strings.Replace(first, `"query":[]`, `"query":null`, 1) + "\n",
		"a missing field":              head + "\n" + strings.Replace(first, `"auth":"none",`, ``, 1) + "\n",
		"a line that is not an object": head + "\n" + `["` + planted + `"]` + "\n",
		"an unknown failure":           head + "\n" + strings.Replace(first, `"status":200`, `"status":"`+planted+`"`, 1) + "\n",
		"a status below 100":           head + "\n" + strings.Replace(first, `"status":200`, `"status":99`, 1) + "\n",
		"a fractional status":          head + "\n" + strings.Replace(first, `"status":200`, `"status":200.5`, 1) + "\n",
		"a body file outside bodies/":  head + "\n" + strings.Replace(first, `bodies/1.resp`, `../`+planted, 1) + "\n",
		"a body file of another line":  head + "\n" + strings.Replace(first, `bodies/1.resp`, `bodies/2.resp`, 1) + "\n",
		"a bad hash": head + "\n" + strings.Replace(first, `"sha256":"`+sum([]byte("{}")), `"sha256":"`+planted, 1) +
			"\n",
		"more stored than its length": head + "\n" + strings.Replace(first, `"stored":2`, `"stored":3`, 1) + "\n",
		"cut short but not flagged":   head + "\n" + strings.Replace(first, `"stored":2`, `"stored":1`, 1) + "\n",
		"bad base64": head + "\n" + strings.Replace(first, `"method":"GET"`, `"method":{"base64":"`+planted+`!"}`, 1) +
			"\n",
		"base64 with another key": head + "\n" + strings.Replace(first, `"method":"GET"`,
			`"method":{"base64":"R0VU","`+planted+`":1}`, 1) + "\n",
		"a header pair of three": head + "\n" + strings.Replace(first, `["Host","127.0.0.1:8443"]`,
			`["Host","127.0.0.1:8443","`+planted+`"]`, 1) + "\n",
		"sequence 0":                 head + "\n" + strings.Replace(first, `"seq":1`, `"seq":0`, 1) + "\n",
		"a sequence number repeated": head + "\n" + first + "\n" + first + "\n",
		"a second header":            head + "\n" + head + "\n",
		"trailing data on a line":    head + "\n" + first + planted + "\n",
		"a status of 1000":           head + "\n" + strings.Replace(first, `"status":200`, `"status":1000`, 1) + "\n",
		// What follows is valid JSON a writer would never produce: a line is taken only as Add writes it.
		"invalid UTF-8 in a string": head + "\n" + strings.Replace(first, `"label":"leveller"`, "\"label\":\"lev\xffeller\"", 1) +
			"\n",
		"base64 of valid UTF-8":   head + "\n" + strings.Replace(first, `"method":"GET"`, `"method":{"base64":"R0VU"}`, 1) + "\n",
		"a blank line":            head + "\n\n" + first + "\n",
		"a CRLF line end":         head + "\r\n" + first + "\n",
		"a header without start":  strings.Replace(head, `"start":"2030-06-03T09:00:00Z",`, ``, 1) + "\n",
		"a start with a fraction": strings.Replace(head, `09:00:00Z`, `09:00:00.000Z`, 1) + "\n",
		"keys out of order":       head + "\n" + strings.Replace(first, `"seq":1,"t":0.25`, `"t":0.25,"seq":1`, 1) + "\n",
		"space between tokens":    head + "\n" + strings.Replace(first, `"seq":1`, `"seq": 1`, 1) + "\n",
		"an escape none needs": head + "\n" + strings.Replace(first, `"label":"leveller"`, `"label":"lev\u0065ller"`, 1) +
			"\n",
	}
}

func TestRead(t *testing.T) {
	head, first := validTrace()
	whole := head + "\n" + first + "\n"
	t.Run("a hand-written trace reads", func(t *testing.T) {
		tr, err := readBytes([]byte(whole), trace.DefaultLimits)
		if err != nil {
			t.Fatal(err)
		}
		if len(tr.Lines) != 1 || tr.Lines[0].Status != (trace.Status{Code: 200}) || tr.Lines[0].RespBody.Len != 2 ||
			!tr.Header.Start.Equal(epoch) || tr.Header.Upstream != "127.0.0.1:8443" {
			t.Errorf("read %+v", tr)
		}
	})
	for name, input := range hostile() {
		t.Run("refused without quoting it: "+name, func(t *testing.T) {
			_, err := readBytes([]byte(input), trace.DefaultLimits)
			if !errors.Is(err, trace.ErrMalformed) {
				t.Fatalf("Read: %v, want ErrMalformed", err)
			}
			if strings.Contains(err.Error(), planted) {
				t.Errorf("the refusal quotes the trace: %v", err)
			}
		})
	}
	t.Run("lines past the limit are refused; at it they read", func(t *testing.T) {
		second := strings.Replace(strings.Replace(first, `"seq":1`, `"seq":2`, 1), "bodies/1.resp", "bodies/2.resp", 1)
		two := head + "\n" + first + "\n" + second + "\n"
		if _, err := readBytes([]byte(two), costly(2, 1<<20)); err != nil {
			t.Fatalf("two lines at a limit of two: %v", err)
		}
		if _, err := readBytes([]byte(two), costly(1, 1<<20)); !errors.Is(err, trace.ErrOver) {
			t.Errorf("two lines at a limit of one: %v, want ErrOver", err)
		}
	})
	t.Run("bytes past the limit are refused; at it they read", func(t *testing.T) {
		n := int64(len(whole))
		if _, err := readBytes([]byte(whole), costly(10, n)); err != nil {
			t.Fatalf("%d bytes at a limit of %d: %v", n, n, err)
		}
		if _, err := readBytes([]byte(whole), costly(10, n-1)); !errors.Is(err, trace.ErrOver) {
			t.Errorf("%d bytes at a limit of %d: %v, want ErrOver", n, n-1, err)
		}
	})
	t.Run("a line over MaxLine is refused before it is held whole", func(t *testing.T) {
		long := head + "\n" + strings.Replace(first, `"label":"leveller"`, `"label":"`+strings.Repeat("x", trace.MaxLine)+`"`,
			1) + "\n"
		if _, err := readBytes([]byte(long), trace.DefaultLimits); !errors.Is(err, trace.ErrOver) {
			t.Errorf("Read: %v, want ErrOver", err)
		}
	})
	t.Run("a torn header is no trace: refused as malformed, not partial", func(t *testing.T) {
		tr, err := readBytes([]byte(head[:len(head)/2]), trace.DefaultLimits)
		if !errors.Is(err, trace.ErrMalformed) || errors.Is(err, trace.ErrPartial) || tr != nil {
			t.Errorf("Read: %+v, %v; want no trace and ErrMalformed", tr, err)
		}
		if _, err := readBytes([]byte(head+"\n"), trace.DefaultLimits); err != nil {
			t.Errorf("the same header whole: %v", err)
		}
	})
	t.Run("a last line without its newline is reported, with the lines before it", func(t *testing.T) {
		torn := whole + first[:len(first)/2]
		tr, err := readBytes([]byte(torn), trace.DefaultLimits)
		if !errors.Is(err, trace.ErrPartial) {
			t.Fatalf("Read: %v, want ErrPartial", err)
		}
		if tr == nil || len(tr.Lines) != 1 || tr.Lines[0].Seq != 1 {
			t.Errorf("read %+v, want the one complete line", tr)
		}
		if _, err := readBytes([]byte(whole), trace.DefaultLimits); err != nil {
			t.Errorf("the same trace whole: %v", err)
		}
	})
	t.Run("a whole last line without its newline is partial too", func(t *testing.T) {
		tr, err := readBytes([]byte(head+"\n"+first), trace.DefaultLimits)
		if !errors.Is(err, trace.ErrPartial) || tr == nil || len(tr.Lines) != 0 {
			t.Errorf("Read: %+v, %v; want the header alone and ErrPartial", tr, err)
		}
	})
	t.Run("lines are read one at a time, then io.EOF; seqs out of order are taken", func(t *testing.T) {
		second := strings.Replace(strings.Replace(first, `"seq":1`, `"seq":2`, 1), "bodies/1.resp", "bodies/2.resp", 1)
		r, err := trace.NewReader(strings.NewReader(head+"\n"+second+"\n"+first+"\n"), trace.DefaultLimits)
		if err != nil {
			t.Fatal(err)
		}
		if r.Header().Label != "leveller" {
			t.Errorf("header %+v", r.Header())
		}
		for _, want := range []int{2, 1} {
			l, err := r.Next()
			if err != nil || l.Seq != want {
				t.Fatalf("Next: seq %d (%v), want %d", l.Seq, err, want)
			}
		}
		if _, err := r.Next(); err != io.EOF {
			t.Errorf("Next after the last line: %v, want io.EOF", err)
		}
	})
	t.Run("a line over a list's cap is refused", func(t *testing.T) {
		many := strings.Repeat(`["X","1"],`, trace.MaxFields) + `["Host","127.0.0.1:8443"]`
		input := head + "\n" + strings.Replace(first, `["Host","127.0.0.1:8443"]`, many, 1) + "\n"
		if _, err := readBytes([]byte(input), trace.DefaultLimits); !errors.Is(err, trace.ErrOver) {
			t.Errorf("Read: %v, want ErrOver", err)
		}
		fits := strings.Repeat(`["X","1"],`, trace.MaxFields-1) + `["Host","127.0.0.1:8443"]`
		input = head + "\n" + strings.Replace(first, `["Host","127.0.0.1:8443"]`, fits, 1) + "\n"
		if _, err := readBytes([]byte(input), trace.DefaultLimits); err != nil {
			t.Errorf("MaxFields fields: %v", err)
		}
	})
	t.Run("a list over its cap is refused before its elements are made", func(t *testing.T) {
		n := (trace.MaxLine - len(head) - len(first) - 64) / 5
		input := []byte(head + "\n" + strings.Replace(first, `"query":[]`, `"query":[`+strings.Repeat(`[""],`, n-1)+`[""]]`, 1) +
			"\n")
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		_, err := readBytes(input, trace.DefaultLimits)
		runtime.ReadMemStats(&after)
		if !errors.Is(err, trace.ErrOver) {
			t.Fatalf("Read: %v, want ErrOver", err)
		}
		// Gathering the line costs up to four times it; making its elements would cost many times more.
		if got := after.TotalAlloc - before.TotalAlloc; got > 8*uint64(len(input)) {
			t.Errorf("refusing a line of %d MiB allocated %d MiB", len(input)>>20, got>>20)
		}
		params := `"query":[` + strings.Repeat(`[""],`, trace.MaxParams-1) + `[""]]`
		fits := head + "\n" + strings.Replace(first, `"query":[]`, params, 1) + "\n"
		if _, err := readBytes([]byte(fits), trace.DefaultLimits); err != nil {
			t.Errorf("MaxParams parameters: %v", err)
		}
	})
	t.Run("an endless line is refused having read at most MaxLine and one buffer more", func(t *testing.T) {
		prefixes := map[string]string{"header": `{"format":1,"proxy":"`, "line": head + "\n" + `{"seq":1,"label":"`}
		for name, prefix := range prefixes {
			c := &endless{prefix: prefix}
			_, err := trace.Read(c, trace.DefaultLimits)
			if !errors.Is(err, trace.ErrOver) {
				t.Errorf("%s: Read: %v, want ErrOver", name, err)
			}
			if c.n > int64(len(prefix))+trace.MaxLine+1<<20 {
				t.Errorf("%s: read %d bytes before refusing", name, c.n)
			}
		}
	})
}

// endless is prefix, then x without end, counting what is read of it.
type endless struct {
	prefix string
	n      int64
}

func (e *endless) Read(p []byte) (int, error) {
	for i := range p {
		if e.n < int64(len(e.prefix)) {
			p[i] = e.prefix[e.n]
		} else {
			p[i] = 'x'
		}
		e.n++
	}
	return len(p), nil
}

// setLimit sets a resource limit, whose type is signed on some systems and unsigned on others.
func setLimit[T int64 | uint64](limit *T, v int64) { *limit = T(v) }
