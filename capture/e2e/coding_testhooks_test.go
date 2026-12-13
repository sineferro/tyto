// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/credential"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/testing/stubbmc"
)

// coded is plain in coding: gzip, deflate zlib-wrapped, or deflate raw.
func coded(t *testing.T, coding string, plain []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	var w io.WriteCloser
	switch coding {
	case "gzip":
		w = gzip.NewWriter(&b)
	case "zlib":
		w = zlib.NewWriter(&b)
	default:
		w, _ = flate.NewWriter(&b, flate.DefaultCompression)
	}
	if _, err := w.Write(plain); err != nil || w.Close() != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// TestCodedBodies pins that a body in gzip or deflate is decoded before the scrub, written decoded with its coding
// on its record and none in its head, and crawled for its links; that one the run cannot decode, or that does not
// decode from its start, writes none of its bytes; that one cut short keeps what decoded; and that a body
// decoding past the cap ends there.
func TestCodedBodies(t *testing.T) {
	const echo, child = "/redfish/v1/Echo", "/redfish/v1/Echo/Child"
	plain := `{"@odata.id":"` + echo + `","Description":"` + password + `","Next":` + odata(child) + `}`
	scrubbed := strings.Replace(plain, password, credential.Redaction(len(password)), 1)
	run := func(t *testing.T, encoding string, body []byte, maxBody int64) (*bmc, string) {
		t.Helper()
		headers := []wire.Header{{Name: "Content-Type", Value: "application/json"},
			{Name: "Content-Encoding", Value: encoding}, {Name: "Content-Length", Value: strconv.Itoa(len(body))}}
		b := serveTree(t, at("/redfish/v1/", rootLinking(echo)), answer("GET", echo, 0, http.StatusOK, headers,
			string(body)), at(child, odata(child)))
		r, _ := newRun(t, b)
		if maxBody > 0 {
			r.Limits.MaxBody = maxBody
		}
		complete(t, r)
		return b, r.Out.Path
	}
	lineOf := func(t *testing.T, dir string) (string, []byte, string, [][2]string) {
		t.Helper()
		for _, l := range readOut(t, atrest.Dir{Path: dir}).Requests {
			if l.URL != echo {
				continue
			}
			if l.Body == nil {
				return l.Error, nil, "", l.RespHeaders // no file: nil, as an empty file's is not
			}
			data, err := os.ReadFile(filepath.Join(dir, l.Body.File))
			if err != nil {
				t.Fatal(err)
			}
			return l.Error, data, l.Body.Coding, l.RespHeaders
		}
		t.Fatalf("no line of %s", echo)
		return "", nil, "", nil
	}
	for _, c := range []struct{ name, encoding, coder, coding string }{
		{"gzip", "gzip", "gzip", "gzip"}, {"deflate, zlib-wrapped", "deflate", "zlib", "deflate"},
		{"deflate, raw", "deflate", "flate", "deflate"}, {"x-gzip", "X-Gzip", "gzip", "gzip"},
	} {
		t.Run(c.name+" is written decoded and scrubbed, and crawled", func(t *testing.T) {
			b, dir := run(t, c.encoding, coded(t, c.coder, []byte(plain)), 0)
			words, data, coding, headers := lineOf(t, dir)
			if words != "" || string(data) != scrubbed || coding != c.coding {
				t.Errorf("the line has error %q, coding %q and body %q; want none, %q and %q", words, coding, data,
					c.coding, scrubbed)
			}
			if slices.ContainsFunc(headers, func(h [2]string) bool { return strings.EqualFold(h[0], "Content-Encoding") }) {
				t.Errorf("the line's head %v names a coding", headers)
			}
			if !slices.ContainsFunc(b.Log(), func(e stubbmc.Entry) bool { return e.Target == child }) {
				t.Errorf("the run never read %s, which the decoded body links", child)
			}
			if _, _, err := importer.Import(sanitizedInto(t, dir), importer.Options{}); err != nil {
				t.Errorf("the sanitized capture does not import: %v", err)
			}
		})
	}
	t.Run("identity is no coding", func(t *testing.T) {
		_, dir := run(t, "identity", []byte(plain), 0)
		if words, data, coding, _ := lineOf(t, dir); words != "" || string(data) != scrubbed || coding != "" {
			t.Errorf("the line has error %q, coding %q and body %q", words, coding, data)
		}
	})
	for _, c := range []struct {
		name, encoding string
		body           []byte
	}{
		{"a coding the run cannot decode", "br", []byte(plain)},
		{"two codings", "gzip, gzip", coded(t, "gzip", coded(t, "gzip", []byte(plain)))},
		{"a gzip broken in its header", "gzip", append(coded(t, "gzip", []byte(plain))[:5], "garbage"...)},
	} {
		t.Run(c.name+" writes none of its bytes", func(t *testing.T) {
			_, dir := run(t, c.encoding, c.body, 0)
			if words, data, _, _ := lineOf(t, dir); words != "a content coding not read" || data != nil {
				t.Errorf("the line has error %q and a body file of %q", words, data)
			}
			holdsNone(t, "the capture", dir, forms(password))
		})
	}
	t.Run("no bytes are an empty body, whatever the coding", func(t *testing.T) {
		_, dir := run(t, "gzip", nil, 0)
		if words, data, coding, _ := lineOf(t, dir); words != "" || data == nil || len(data) != 0 || coding != "gzip" {
			t.Errorf("the line has error %q, coding %q and body %q; want none, gzip and an empty file", words, coding,
				data)
		}
	})
	t.Run("a gzip breaking within the password redacts what of it came", func(t *testing.T) {
		// Stored, not compressed, so a cut in the stream is a cut at the same place in the body.
		var z bytes.Buffer
		w, _ := gzip.NewWriterLevel(&z, gzip.NoCompression)
		at := strings.Index(plain, password) + 5
		_, _ = w.Write([]byte(plain))
		_ = w.Close()
		_, dir := run(t, "gzip", z.Bytes()[:10+5+at], 0)
		words, data, _, _ := lineOf(t, dir)
		if words != "a content coding not read" || !bytes.HasSuffix(data, []byte(credential.Redaction(5))) ||
			bytes.Contains(data, []byte(password[:5])) {
			t.Errorf("the line has error %q and body %q; want the password's first 5 bytes redacted", words, data)
		}
	})
	t.Run("a gzip cut short keeps what decoded before the fault, scrubbed, and says why", func(t *testing.T) {
		whole := coded(t, "gzip", []byte(plain))
		_, dir := run(t, "gzip", whole[:len(whole)-4], 0)
		if words, data, coding, _ := lineOf(t, dir); words != "a content coding not read" || string(data) != scrubbed ||
			coding != "gzip" {
			t.Errorf("the line has error %q, coding %q and body %q; want the fault, gzip and %q", words, coding, data,
				scrubbed)
		}
		holdsNone(t, "the capture", dir, forms(password))
	})
	t.Run("a body decoding past the cap ends at it", func(t *testing.T) {
		bomb := coded(t, "gzip", bytes.Repeat([]byte("a"), 1<<20))
		_, dir := run(t, "gzip", bomb, 64<<10)
		if words, data, _, _ := lineOf(t, dir); words != "body over 65536 bytes" || len(data) > 64<<10 {
			t.Errorf("the line has error %q and a body of %d bytes", words, len(data))
		}
	})
}
