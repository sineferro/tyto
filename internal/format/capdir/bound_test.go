// SPDX-License-Identifier: BSD-3-Clause

package capdir_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/marker"
)

// padded is a crawl line of seq whose URL holds n bytes past the service root's.
func padded(seq, n int) capdir.Request {
	return capdir.Request{Seq: seq, Phase: "crawl", Method: "GET", URL: "/redfish/v1/" + strings.Repeat("x", n),
		ReqHeaders: [][2]string{}}
}

func TestRequestsBound(t *testing.T) {
	t.Run("the writer fills requests.jsonl to MaxLines bytes and refuses a line past them", func(t *testing.T) {
		dir, w := started(t)
		p := filepath.Join(dir, "requests.jsonl")
		size := func() int64 {
			info, err := os.Stat(p)
			if err != nil {
				t.Fatal(err)
			}
			return info.Size()
		}
		const pad = capdir.MaxLine - 1024
		seq, over := 0, int64(0) // over is a line's bytes besides its pad, as the last one written took
		for size()+pad+over+16 <= capdir.MaxLines {
			seq++
			before := size()
			if err := w.Add(padded(seq, pad)); err != nil {
				t.Fatalf("line %d: %v", seq, err)
			}
			over = size() - before - pad
		}
		seq++
		if err := w.Add(padded(seq, int(capdir.MaxLines-size()-over))); err != nil || size() != capdir.MaxLines {
			t.Fatalf("the line that fills it: %v, requests.jsonl %d bytes; want taken, %d", err, size(), capdir.MaxLines)
		}
		if err := w.Add(padded(seq+1, 0)); err == nil || size() != capdir.MaxLines {
			t.Errorf("a line past %d bytes: %v, requests.jsonl %d bytes; want refused, nothing written", capdir.MaxLines,
				err, size())
		}
	})
}

func TestCheckBodies(t *testing.T) {
	t.Run("Check hashes a body as it reads it, never holding it whole", func(t *testing.T) {
		dir, w := started(t)
		const size = 32 << 20
		headers := [][2]string{{"Content-Type", "application/octet-stream"}}
		body, err := w.Body(1, headers, bytes.NewReader(make([]byte, size)))
		if err != nil {
			t.Fatal(err)
		}
		line := capdir.Request{Seq: 1, Phase: "crawl", Method: "GET", URL: "/redfish/v1/", ReqHeaders: [][2]string{},
			Status: 200, Reason: "OK", RespHeaders: headers, Body: body}
		if err := w.Add(line); err != nil {
			t.Fatal(err)
		}
		var before, grownTo runtime.MemStats
		runtime.ReadMemStats(&before)
		_, err = capdir.Check(dir, 2, size)
		runtime.ReadMemStats(&grownTo)
		if err != nil {
			t.Fatalf("Check: %v", err)
		}
		if grown := grownTo.TotalAlloc - before.TotalAlloc; grown > 8<<20 {
			t.Errorf("checking a body of 32 MiB took %d MiB", grown>>20)
		}
	})
}

func TestCaptureStops(t *testing.T) {
	t.Run("capture.json takes a stop a run gives, max-log among them, and refuses any other", func(t *testing.T) {
		for stop, taken := range map[capdir.Stop]bool{"": true, "complete": true, "max-log": true, "write-error": true,
			"later": false} {
			c := startCapture()
			c.Stop = stop
			if _, err := capdir.Create(newDir(t), marker.Capture, c); (err == nil) != taken {
				t.Errorf("stop %q: %v, want taken %v", stop, err, taken)
			}
		}
	})
}

func TestLinksStreamBound(t *testing.T) {
	t.Run("a streamed links.jsonl line past MaxLine is refused as one, a line within it read", func(t *testing.T) {
		dir, w := started(t)
		link := capdir.Link{From: "/redfish/v1", Pointer: "/Systems", Raw: "/redfish/v1/Systems", Key: "/redfish/v1/Systems",
			Action: "unfetched"}
		if err := w.AddLink(link); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(startCapture()); err != nil {
			t.Fatal(err)
		}
		d, err := capdir.OpenCapture(dir, capdir.DefaultTotal)
		if err != nil {
			t.Fatal(err)
		}
		var got []capdir.Link
		if err := d.EachLink(func(l capdir.Link) error { got = append(got, l); return nil }); err != nil || len(got) != 1 ||
			got[0] != link {
			t.Errorf("read %+v, %v; want the one link", got, err)
		}
		d.Close()
		long := bytes.Repeat([]byte("x"), capdir.MaxLine+1)
		if err := os.WriteFile(filepath.Join(dir, "links.jsonl"), long, 0o600); err != nil {
			t.Fatal(err)
		}
		if d, err = capdir.OpenCapture(dir, capdir.DefaultTotal); err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		if err := d.EachLink(func(capdir.Link) error { return nil }); !errors.Is(err, capdir.ErrLong) {
			t.Errorf("a line of MaxLine+1 bytes with no newline: %v, want ErrLong", err)
		}
	})
}

// openUnder opens dir through a root under b.
func openUnder(t *testing.T, dir string, b capdir.Bounds) error {
	t.Helper()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	d, err := capdir.OpenRoot(root, b)
	if err == nil {
		d.Close()
	}
	return err
}

// heldBy is what the lines of dir's requests.jsonl hold once decoded, as a read charges them.
func heldBy(t *testing.T, dir string) int64 {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "requests.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var n int64
	for line := range bytes.Lines(data) {
		var r capdir.Request
		if err := json.Unmarshal(line, &r); err != nil {
			t.Fatal(err)
		}
		n += int64(len(line)) + capdir.LineCost + capdir.HeaderCost*int64(len(r.ReqHeaders)+len(r.RespHeaders))
	}
	return n
}

// The decoded lines of requests.jsonl are charged their bytes and a fixed cost a line and a header, so many small
// lines inside every count bound are refused before they hold far more memory than the file takes.
func TestHeldBound(t *testing.T) {
	dir := listed(t, 0, 40, 3, 5)
	held := heldBy(t, dir)
	if err := openUnder(t, dir, capdir.Bounds{Bytes: 1 << 30, Held: held}); err != nil {
		t.Errorf("lines holding exactly the bound: %v", err)
	}
	if err := openUnder(t, dir, capdir.Bounds{Bytes: 1 << 30, Held: held - 1}); !errors.Is(err, capdir.ErrLimit) {
		t.Errorf("lines holding one byte past the bound: %v, want ErrLimit", err)
	}
}

// broken is a directory of lines lines whose second line is not JSON.
func broken(t *testing.T, lines int) string {
	t.Helper()
	dir := listed(t, 0, lines, 0, 0)
	p := filepath.Join(dir, "requests.jsonl")
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	all := strings.SplitAfter(string(data), "\n")
	all[1] = "{\n"
	if err := os.WriteFile(p, []byte(strings.Join(all, "")), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// requests.jsonl's lines are counted before any is decoded, so a file past the line bound, or past what the held
// bound takes at a line's fixed cost, is refused without decoding the lines inside the bound.
func TestLinesCountedFirst(t *testing.T) {
	dir := broken(t, 4)
	for name, b := range map[string]capdir.Bounds{
		"lines":         {Bytes: 1 << 30, Lines: 3},
		"held per line": {Bytes: 1 << 30, Held: 4*capdir.LineCost - 1},
	} {
		t.Run("past the "+name+" bound", func(t *testing.T) {
			if err := openUnder(t, dir, b); !errors.Is(err, capdir.ErrLimit) {
				t.Errorf("%v, want ErrLimit before the broken line is read", err)
			}
		})
		b.Lines, b.Held = 0, 0
		t.Run("inside the "+name+" bound", func(t *testing.T) {
			if err := openUnder(t, dir, b); err == nil || errors.Is(err, capdir.ErrLimit) {
				t.Errorf("%v, want the broken line refused as malformed", err)
			}
		})
	}
}

// headered is a capture directory of one line holding a response header of n bytes, name and value.
func headered(t *testing.T, n int) string {
	t.Helper()
	dir, w := started(t)
	r := capdir.Request{Seq: 1, Phase: "crawl", Method: "GET", URL: "/redfish/v1", Status: 200, Reason: "OK",
		RespHeaders: [][2]string{{"X-A", strings.Repeat("b", n-3)}}}
	if err := w.Add(r); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(endCapture()); err != nil {
		t.Fatal(err)
	}
	return dir
}

// A capture directory's header is bounded by the longest the capture tool writes: a wire line of 64 KiB, each byte
// escaped as four. The writer refuses a longer one, so what it writes reads back, and the reader refuses one a
// directory holds anyway.
func TestCaptureHeaderBound(t *testing.T) {
	dir := headered(t, 256<<10)
	if d, err := capdir.OpenCapture(dir, capdir.DefaultTotal); err != nil {
		t.Errorf("a header of 256 KiB: %v", err)
	} else {
		d.Close()
	}
	_, w := started(t)
	r := capdir.Request{Seq: 1, Phase: "crawl", Method: "GET", URL: "/redfish/v1", Status: 200, Reason: "OK",
		RespHeaders: [][2]string{{"X-A", strings.Repeat("b", 256<<10-3+1)}}}
	if err := w.Add(r); !errors.Is(err, capdir.ErrHeader) {
		t.Errorf("the writer given a header one byte past 256 KiB: %v, want ErrHeader", err)
	}
	p := filepath.Join(dir, "requests.jsonl")
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, bytes.Replace(data, []byte(`"X-A"`), []byte(`"X-AA"`), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := capdir.OpenCapture(dir, capdir.DefaultTotal); !errors.Is(err, capdir.ErrLimit) {
		t.Errorf("a directory holding a header one byte past 256 KiB: %v, want ErrLimit", err)
	}
}

// links.jsonl's lines are bounded by count as well as bytes, as each costs a decode however short.
func TestLinkLines(t *testing.T) {
	dir := writeSample(t)
	links := func(most int) error {
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		d, err := capdir.OpenRoot(root, capdir.Bounds{Bytes: 1 << 30, Links: most})
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		return d.EachLink(func(capdir.Link) error { return nil })
	}
	if err := links(len(sampleLinks)); err != nil {
		t.Errorf("%d links under a bound of as many: %v", len(sampleLinks), err)
	}
	if err := links(len(sampleLinks) - 1); !errors.Is(err, capdir.ErrLimit) {
		t.Errorf("%d links under a bound of one fewer: %v, want ErrLimit", len(sampleLinks), err)
	}
}

// A writer whose bodies are bounded takes bodies up to the bound in total and refuses the next past it, leaving no
// file of it; a resumed directory counts the bodies its earlier runs wrote.
func TestBodiesBound(t *testing.T) {
	body := func(w *capdir.Writer, seq, n int) error {
		r := capdir.Request{Seq: seq, Phase: "crawl", Method: "GET", URL: "/redfish/v1", Status: 200, Reason: "OK",
			ReqHeaders: [][2]string{}, RespHeaders: [][2]string{{"Content-Type", "application/json"}}}
		b, err := w.Body(seq, r.RespHeaders, strings.NewReader(strings.Repeat("x", n)))
		if err != nil {
			return err
		}
		r.Body = b
		return w.Add(r)
	}
	dir, w := started(t)
	w.LimitBodies(10)
	if err := body(w, 1, 6); err != nil {
		t.Fatal(err)
	}
	if err := body(w, 2, 4); err != nil {
		t.Errorf("bodies at the bound: %v", err)
	}
	if err := body(w, 3, 1); !errors.Is(err, capdir.ErrBodies) {
		t.Errorf("a body past the bound: %v, want ErrBodies", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "bodies", "3.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the refused body left its file: %v", err)
	}
	re, err := capdir.Check(dir, 10, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	re.LimitBodies(11)
	if err := body(re.Writer, 3, 2); !errors.Is(err, capdir.ErrBodies) {
		t.Errorf("a resumed directory's body past the bound with its earlier ones: %v, want ErrBodies", err)
	}
	if err := body(re.Writer, 3, 1); err != nil {
		t.Errorf("a resumed directory's body at the bound: %v", err)
	}
}

// A bounded open takes no more lines, held bytes or links than its bounds, however requests.jsonl and links.jsonl
// read, and never fails past them for another reason than a bound or the format.
func FuzzOpenRoot(f *testing.F) {
	dir := writeSample(f)
	read := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			f.Fatal(err)
		}
		return b
	}
	capture, requests, links := read("capture.json"), read("requests.jsonl"), read("links.jsonl")
	volatile := read("volatile.json")
	all := uint16(bytes.Count(requests, []byte("\n")))
	for _, n := range []uint16{0, 1, all - 1, all} {
		f.Add(capture, requests, links, n, int64(0))
		f.Add(capture, requests, links, n, int64(1<<20))
		f.Add(capture, requests, links, n, int64(4*capdir.LineCost-1))
		f.Add(capture, append(bytes.Repeat([]byte("\n"), 5), requests...), links, n, int64(1<<20))
	}
	f.Fuzz(func(t *testing.T, capture, requests, links []byte, lines uint16, held int64) {
		dir := placed(t, capture, requests, links, nil)
		if err := os.WriteFile(filepath.Join(dir, "volatile.json"), volatile, 0o600); err != nil {
			t.Fatal(err)
		}
		b := capdir.Bounds{Bytes: 1 << 30, Lines: int(lines), Held: max(held, 0), Links: int(lines)}
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		d, err := capdir.OpenRoot(root, b)
		if err != nil {
			return
		}
		defer d.Close()
		if b.Lines > 0 && len(d.Requests) > b.Lines {
			t.Fatalf("%d lines under a bound of %d", len(d.Requests), b.Lines)
		}
		var charged int64
		for _, r := range d.Requests {
			charged += capdir.LineCost + capdir.HeaderCost*int64(len(r.ReqHeaders)+len(r.RespHeaders))
		}
		if b.Held > 0 && charged > b.Held {
			t.Fatalf("lines charged at least %d held under a bound of %d", charged, b.Held)
		}
		n := 0
		if err := d.EachLink(func(capdir.Link) error { n++; return nil }); err == nil && b.Links > 0 && n > b.Links {
			t.Fatalf("%d links under a bound of %d", n, b.Links)
		}
	})
}

// A body read again replaces the one Body wrote, its record with it, and leaves no other file; past the bound, or
// failing, it leaves no body at all. A resume takes the file a kill left part way through as a stray of the next
// request, and no other.
func TestRescrub(t *testing.T) {
	head := [][2]string{{"Content-Type", "application/json"}}
	line := func(seq int, b *capdir.Body) capdir.Request {
		return capdir.Request{Seq: seq, Phase: "crawl", Method: "GET", URL: "/redfish/v1", Status: 200, Reason: "OK",
			ReqHeaders: [][2]string{}, RespHeaders: head, Body: b}
	}
	doubled := func(r io.Reader) io.Reader {
		data, err := io.ReadAll(r)
		if err != nil {
			return iotest.ErrReader(err)
		}
		return bytes.NewReader(bytes.ReplaceAll(data, []byte("x"), []byte("yy")))
	}
	exists := func(dir, name string) bool {
		_, err := os.Stat(filepath.Join(dir, "bodies", name))
		return err == nil
	}
	t.Run("in place, its record with it", func(t *testing.T) {
		dir, w := started(t)
		first, err := w.Body(1, head, strings.NewReader("axb"))
		if err != nil {
			t.Fatal(err)
		}
		b, err := w.Rescrub(1, doubled)
		data, _ := os.ReadFile(filepath.Join(dir, "bodies", "1.json"))
		if err != nil || string(data) != "ayyb" || b.Len != 4 || b.SHA256 == first.SHA256 || exists(dir, ".1.json.tmp") {
			t.Fatalf("read again: %+v (%v), the file %q", b, err, data)
		}
		if err := w.Add(line(1, first)); err == nil {
			t.Error("the line took the body's first record")
		}
	})
	t.Run("its record on the line", func(t *testing.T) {
		_, w := started(t)
		if _, err := w.Body(1, head, strings.NewReader("axb")); err != nil {
			t.Fatal(err)
		}
		b, err := w.Rescrub(1, doubled)
		if err != nil {
			t.Fatal(err)
		}
		if err := w.Add(line(1, b)); err != nil {
			t.Errorf("the line refused the body read again: %v", err)
		}
	})
	t.Run("only the body Body last wrote", func(t *testing.T) {
		dir, w := started(t)
		if _, err := w.Body(1, head, strings.NewReader("axb")); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Rescrub(2, doubled); err == nil || !exists(dir, "1.json") {
			t.Errorf("another request's body read again: %v", err)
		}
	})
	t.Run("past the bound or failing, none", func(t *testing.T) {
		for name, again := range map[string]func(io.Reader) io.Reader{
			"past the bound": doubled,
			"failing":        func(io.Reader) io.Reader { return iotest.ErrReader(errors.New("cut")) },
		} {
			dir, w := started(t)
			w.LimitBodies(3)
			if _, err := w.Body(1, head, strings.NewReader("axb")); err != nil {
				t.Fatal(err)
			}
			b, err := w.Rescrub(1, again)
			if err == nil || name == "past the bound" && !errors.Is(err, capdir.ErrBodies) || b != nil ||
				exists(dir, "1.json") || exists(dir, ".1.json.tmp") {
				t.Errorf("%s: %+v (%v), want an error and no file", name, b, err)
			}
		}
	})
	t.Run("a resume takes what a kill left of the next as strays, and nothing else", func(t *testing.T) {
		for _, c := range []struct {
			name string
			ok   bool
		}{{".2.json.tmp", true}, {".3.json.tmp", false}, {".2.json", false}} {
			dir, w := started(t)
			b, err := w.Body(1, head, strings.NewReader("axb"))
			if err != nil || w.Add(line(1, b)) != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"2.json", c.name} {
				if err := os.WriteFile(filepath.Join(dir, "bodies", name), []byte("x"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			re, err := capdir.Check(dir, 10, 1<<20)
			if (err == nil) != c.ok {
				t.Errorf("%s: %v", c.name, err)
				continue
			}
			if c.ok && (re.Repair() != nil || exists(dir, "2.json") || exists(dir, c.name)) {
				t.Errorf("%s: the strays are not removed", c.name)
			}
		}
	})
}

// A body is read into the room its record says it takes, and no more is spent on the way there.
func TestBodyReadOnce(t *testing.T) {
	dir, w := started(t)
	const size = 8 << 20
	b, err := w.Body(1, nil, strings.NewReader(strings.Repeat("x", size)))
	if err != nil {
		t.Fatal(err)
	}
	r := padded(1, 0)
	r.Status, r.Body = 200, b
	if err := errors.Join(w.Add(r), w.Close(startCapture())); err != nil {
		t.Fatal(err)
	}
	d, err := capdir.OpenCapture(dir, capdir.DefaultTotal)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	got, err := d.Body(r)
	runtime.ReadMemStats(&after)
	if err != nil || len(got) != size {
		t.Fatalf("Body = %d bytes, %v", len(got), err)
	}
	if spent := after.TotalAlloc - before.TotalAlloc; spent > size+size/4 {
		t.Errorf("reading a body of %d bytes allocated %d", size, spent)
	}
}
