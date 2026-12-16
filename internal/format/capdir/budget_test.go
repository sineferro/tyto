// SPDX-License-Identifier: BSD-3-Clause

package capdir_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/marker"
)

// filesTotal is the bytes of every regular file under dir but the marker, which a read never takes.
func filesTotal(t *testing.T, dir string) int64 {
	t.Helper()
	var n int64
	err := filepath.WalkDir(dir, func(_ string, e fs.DirEntry, err error) error {
		if err != nil || !e.Type().IsRegular() || e.Name() == marker.Name {
			return err
		}
		info, err := e.Info()
		n += info.Size()
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// openBytes opens dir under a budget of most bytes and no other bound, as an importer does a directory. The root it
// reads through is closed as the test ends, as an importer's is when it is done.
func openBytes(t *testing.T, dir string, most int64) (*capdir.Dir, error) {
	t.Helper()
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	t.Cleanup(func() { root.Close() })
	return capdir.OpenRoot(root, capdir.Bounds{Bytes: most})
}

// readAll opens dir bounded to most bytes and reads every file and body, as an import does.
func readAll(t *testing.T, dir string, most int64) error {
	t.Helper()
	d, err := openBytes(t, dir, most)
	if err != nil {
		return err
	}
	defer d.Close()
	if err := d.EachLink(func(capdir.Link) error { return nil }); err != nil {
		return err
	}
	for _, r := range d.Requests {
		if r.Body != nil {
			if _, err := d.Body(r); err != nil {
				return err
			}
		}
	}
	return nil
}

func TestOpenRootBudget(t *testing.T) {
	dir := writeSample(t)
	total := filesTotal(t, dir)
	t.Run("a budget of the files' total reads them all", func(t *testing.T) {
		if err := readAll(t, dir, total); err != nil {
			t.Errorf("at %d bytes: %v", total, err)
		}
	})
	t.Run("a budget one short refuses with ErrLimit", func(t *testing.T) {
		if err := readAll(t, dir, total-1); !errors.Is(err, capdir.ErrLimit) {
			t.Errorf("at %d bytes: %v, want ErrLimit", total-1, err)
		}
	})
	t.Run("a budget of nothing refuses before the first file is read", func(t *testing.T) {
		if _, err := openBytes(t, dir, 0); !errors.Is(err, capdir.ErrLimit) {
			t.Errorf("at 0 bytes: %v, want ErrLimit", err)
		}
	})
	t.Run("a links.jsonl grown past the budget is refused by its size", func(t *testing.T) {
		grown := writeSample(t)
		if err := os.Truncate(filepath.Join(grown, "links.jsonl"), 1<<28); err != nil {
			t.Fatal(err)
		}
		if _, err := openBytes(t, grown, 1<<20); !errors.Is(err, capdir.ErrLimit) {
			t.Errorf("a links.jsonl of 256 MiB under 1 MiB: %v, want ErrLimit", err)
		}
	})
}

func TestRequestLineBound(t *testing.T) {
	dir := writeSample(t)
	p := filepath.Join(dir, "requests.jsonl")
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	long := append(bytes.Clone(data), bytes.Repeat([]byte("x"), capdir.MaxLine+1)...)
	if err := os.WriteFile(p, long, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := capdir.Open(dir); !errors.Is(err, capdir.ErrLong) {
		t.Errorf("a request line past MaxLine: %v, want ErrLong", err)
	}
}

func TestFormatSentinel(t *testing.T) {
	for _, c := range []struct {
		name   string
		format string
		want   error
	}{
		{"format 1", `1`, nil},
		{"format 2", `2`, capdir.ErrFormat},
		{"format as a string", `"1"`, capdir.ErrFormat},
		{"format as a float", `1.0`, capdir.ErrFormat},
		{"format 2 beside an unknown key", `2,"extra":1`, capdir.ErrFormat},
		{"format 1 beside an unknown key", `1,"extra":1`, nil},
		{"no format", ``, capdir.ErrFormat},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := writeSample(t)
			p := filepath.Join(dir, "capture.json")
			data, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			with := []byte(`"format":` + c.format)
			old := []byte(`"format":1`)
			if c.format == "" {
				with, old = nil, []byte(`"format":1,`)
			}
			out := bytes.Replace(data, old, with, 1)
			if bytes.Equal(out, data) && c.format != "1" {
				t.Fatal("capture.json has no format field to rewrite")
			}
			if err := os.WriteFile(p, out, 0o600); err != nil {
				t.Fatal(err)
			}
			d, err := capdir.Open(dir)
			if c.want == nil {
				// A format of 1 with an extra key is still refused, but as no other format.
				if errors.Is(err, capdir.ErrFormat) {
					t.Errorf("format 1 refused as another format: %v", err)
				}
			} else if !errors.Is(err, c.want) {
				t.Errorf("%v, want %v", err, c.want)
			}
			if err == nil {
				d.Close()
			}
		})
	}
	t.Run("a capture.json that is no object is no other format", func(t *testing.T) {
		dir := writeSample(t)
		if err := os.WriteFile(filepath.Join(dir, "capture.json"), []byte("[1]\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := capdir.Open(dir); err == nil || errors.Is(err, capdir.ErrFormat) {
			t.Errorf("%v, want a refusal that is not ErrFormat", err)
		}
	})
}

// sampleStats are the sample's request lines, the most request or response headers on one, the bytes of its longest
// header's name and value, and its headers in all, of both kinds.
func sampleStats(t *testing.T, dir string) (lines, most, longest, all int) {
	t.Helper()
	d, err := capdir.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for _, r := range d.Requests {
		lines++
		for _, l := range [][][2]string{r.ReqHeaders, r.RespHeaders} {
			most, all = max(most, len(l)), all+len(l)
			for _, h := range l {
				longest = max(longest, len(h[0])+len(h[1]))
			}
		}
	}
	return lines, most, longest, all
}

// OpenRoot reads the directory, its bodies included, through the root it is given, under each bound, and leaves the
// root open.
func TestOpenRoot(t *testing.T) {
	dir := writeSample(t)
	total := filesTotal(t, dir)
	lines, most, longest, all := sampleStats(t, dir)
	if most < 2 || all <= most {
		t.Fatalf("the sample has %d headers at most on a line and %d in all; want lines with several", most, all)
	}
	volatile, err := os.Stat(filepath.Join(dir, "volatile.json"))
	if err != nil {
		t.Fatal(err)
	}
	at := capdir.Bounds{Bytes: total, Lines: lines, Headers: most, Header: longest, AllHeaders: all,
		Volatile: volatile.Size()}
	openAt := func(b capdir.Bounds) error {
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		d, err := capdir.OpenRoot(root, b)
		if err != nil {
			return err
		}
		defer d.Close()
		if err := d.EachLink(func(capdir.Link) error { return nil }); err != nil {
			return err
		}
		for _, r := range d.Requests {
			if r.Body != nil {
				if _, err := d.Body(r); err != nil {
					return err
				}
			}
		}
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := root.Stat("capture.json"); err != nil {
			t.Errorf("the root was closed with the directory: %v", err)
		}
		return nil
	}
	if err := openAt(at); err != nil {
		t.Fatalf("at every bound: %v", err)
	}
	for name, lower := range map[string]func(*capdir.Bounds){
		"bytes":          func(b *capdir.Bounds) { b.Bytes-- },
		"lines":          func(b *capdir.Bounds) { b.Lines-- },
		"headers":        func(b *capdir.Bounds) { b.Headers-- },
		"header bytes":   func(b *capdir.Bounds) { b.Header-- },
		"headers in all": func(b *capdir.Bounds) { b.AllHeaders-- },
		"volatile bytes": func(b *capdir.Bounds) { b.Volatile-- },
	} {
		t.Run("one under its "+name, func(t *testing.T) {
			b := at
			lower(&b)
			if err := openAt(b); !errors.Is(err, capdir.ErrLimit) {
				t.Errorf("%v, want ErrLimit", err)
			}
		})
	}
	t.Run("the directory the root holds, whatever is at its path", func(t *testing.T) {
		moved := writeSample(t)
		root, err := os.OpenRoot(moved)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		if err := os.Rename(moved, moved+".gone"); err != nil {
			t.Fatal(err)
		}
		d, err := capdir.OpenRoot(root, capdir.Bounds{Bytes: 1 << 30})
		if err != nil {
			t.Fatalf("the directory moved from its path: %v", err)
		}
		d.Close()
	})
}

// A request line past a bound is refused as it is read, before the lines after it are decoded.
func TestOpenRootStreams(t *testing.T) {
	dir := writeSample(t)
	_, most, _, _ := sampleStats(t, dir)
	p := filepath.Join(dir, "requests.jsonl")
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, append(data, "not json\n"...), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if _, err := capdir.OpenRoot(root, capdir.Bounds{Bytes: 1 << 30}); err == nil || errors.Is(err, capdir.ErrLimit) {
		t.Fatalf("a line that is not JSON: %v, want a refusal that is no limit", err)
	}
	if _, err := capdir.OpenRoot(root, capdir.Bounds{Bytes: 1 << 30, Headers: most - 1}); !errors.Is(err, capdir.ErrLimit) {
		t.Errorf("a line past its headers before one that is not JSON: %v, want ErrLimit", err)
	}
}

// EachLink reads links.jsonl no further than the size its open charged.
func TestEachLinkCharged(t *testing.T) {
	for _, grown := range []bool{false, true} {
		dir := writeSample(t)
		d, err := openBytes(t, dir, 1<<30)
		if err != nil {
			t.Fatal(err)
		}
		if grown {
			f, err := os.OpenFile(filepath.Join(dir, "links.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.WriteString(`{"from":"/redfish/v1","pointer":"/a","raw":"/b","key":"/b","action":"unfetched"}` +
				"\n"); err != nil {
				t.Fatal(err)
			}
			f.Close()
		}
		err = d.EachLink(func(capdir.Link) error { return nil })
		if grown && !errors.Is(err, capdir.ErrLimit) || !grown && err != nil {
			t.Errorf("grown %v after the open: %v", grown, err)
		}
		d.Close()
	}
}

// appendRequest adds the request line r to dir's requests.jsonl, as a line the writer would write.
func appendRequest(t *testing.T, dir string, r capdir.Request) {
	t.Helper()
	line, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(dir, "requests.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(append(line, '\n')); err != nil {
		t.Fatal(err)
	}
}

// A line's request headers count toward the bounds as its response headers do.
func TestOpenRootRequestHeaders(t *testing.T) {
	dir := writeSample(t)
	_, most, longest, all := sampleStats(t, dir)
	sent := make([][2]string, most+1)
	for i := range sent {
		sent[i] = [2]string{"X-Sent", strings.Repeat("v", longest)}
	}
	appendRequest(t, dir, capdir.Request{Seq: 1 << 20, Phase: "health", Method: "GET", URL: "/redfish/v1",
		ReqHeaders: sent, RespHeaders: [][2]string{}, Error: "connection reset"})
	open := func(b capdir.Bounds) error {
		b.Bytes = 1 << 30
		return openUnder(t, dir, b)
	}
	if err := open(capdir.Bounds{Headers: most + 1, Header: longest + 6, AllHeaders: all + most + 1}); err != nil {
		t.Fatalf("at every bound with the request headers counted: %v", err)
	}
	for name, b := range map[string]capdir.Bounds{
		"headers":        {Headers: most},
		"header bytes":   {Header: longest + 5},
		"headers in all": {AllHeaders: all + most},
	} {
		if err := open(b); !errors.Is(err, capdir.ErrLimit) {
			t.Errorf("one under its %s: %v, want ErrLimit", name, err)
		}
	}
}

// The indexes of escaped values rise strictly, so each value is listed once.
func TestRawHeadersRise(t *testing.T) {
	values := [][2]string{{"X-A", `a\x80`}, {"X-B", `b\x80`}}
	for _, c := range []struct {
		raw []int
		ok  bool
	}{{[]int{0, 1}, true}, {[]int{1, 0}, false}, {[]int{0, 0}, false}} {
		dir := writeSample(t)
		appendRequest(t, dir, capdir.Request{Seq: 1 << 20, Phase: "crawl", Method: "GET", URL: "/redfish/v1/X",
			ReqHeaders: [][2]string{}, Status: 200, Reason: "OK", RespHeaders: values, RawHeaders: c.raw})
		d, err := capdir.Open(dir)
		if err == nil {
			d.Close()
		}
		if (err == nil) != c.ok {
			t.Errorf("rawHeaders %v: %v, want accepted %v", c.raw, err, c.ok)
		}
	}
}

// A bounded directory charges each line's body once, so a reader that goes over its bodies again reads them within the
// files' total; a body not yet read is charged as ever.
func TestBodyChargedOnce(t *testing.T) {
	dir := writeSample(t)
	total := filesTotal(t, dir)
	twice := func(most int64) error {
		d, err := openBytes(t, dir, most)
		if err != nil {
			return err
		}
		defer d.Close()
		bodies := 0
		for range 2 {
			for _, r := range d.Requests {
				if r.Body == nil {
					continue
				}
				bodies++
				if _, err := d.Body(r); err != nil {
					return err
				}
			}
		}
		if bodies < 4 {
			t.Fatalf("%d body reads, want two bodies read twice at least", bodies)
		}
		return nil
	}
	if err := twice(total); err != nil {
		t.Errorf("every body read twice at the files' total: %v", err)
	}
	if err := twice(total - 1); !errors.Is(err, capdir.ErrLimit) {
		t.Errorf("one byte short of the total: %v, want ErrLimit", err)
	}
}

// Lines that name one body file each pay for it, so a body named over and over is read no more than the total allows.
func TestBodyNamedAgain(t *testing.T) {
	dir := writeSample(t)
	p := filepath.Join(dir, "requests.jsonl")
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var last, named map[string]any
	for line := range bytes.Lines(data) {
		var m map[string]any
		if err := json.Unmarshal(line, &m); err != nil {
			t.Fatal(err)
		}
		if m["body"] != nil && named == nil {
			named = m
		}
		last = m
	}
	if named == nil {
		t.Fatal("the sample has no body")
	}
	named["seq"] = last["seq"].(float64) + 1
	again, err := json.Marshal(named)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, append(append(data, again...), '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	extra := int64(named["body"].(map[string]any)["len"].(float64))
	total := filesTotal(t, dir)
	if err := readAll(t, dir, total); !errors.Is(err, capdir.ErrLimit) {
		t.Errorf("at the files' total: %v, want ErrLimit for the body named twice", err)
	}
	if err := readAll(t, dir, total+extra); err != nil {
		t.Errorf("at the total with the body counted twice: %v", err)
	}
}

// A directory OpenCapture opened is released whole by its Close.
func TestOpenCaptureReleases(t *testing.T) {
	dir := writeSample(t)
	open := func() int {
		fds, err := os.ReadDir("/dev/fd")
		if err != nil {
			t.Fatal(err)
		}
		return len(fds)
	}
	before := open()
	// Each directory is kept reachable, so no cleanup closes what Close left open.
	var kept []*capdir.Dir
	for range 20 {
		d, err := capdir.OpenCapture(dir, capdir.DefaultTotal)
		if err != nil {
			t.Fatal(err)
		}
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
		kept = append(kept, d)
	}
	if after := open(); after >= before+20 {
		t.Errorf("%d descriptors open after 20 opens and closes, %d before", after, before)
	}
	runtime.KeepAlive(kept)
}
