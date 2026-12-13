// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/internal/marker"
	"github.com/sineferro/tyto/testing/testkit"
)

// handRow is one line of a hand-written trace, with the bytes of its bodies' sidecars.
type handRow struct {
	line      trace.Line
	req, resp []byte
}

// handUpstream is the upstream of every hand trace: a documentation address, which no scan finds.
const handUpstream = "192.0.2.10:443"

// penned writes a local trace of rows into a new directory as the proxy's writer writes one: the marker first,
// each body's sidecar whole, the stop last. A row's zero seq is its place from 1, a zero conn 1, no method GET, a
// zero status 200, no auth none and no path its raw path; a body is typed application/json unless the line's
// headers type it.
func penned(t *testing.T, intent string, rows ...handRow) string {
	t.Helper()
	return pennedAs(t, intent, label, rows...)
}

// pennedAs is penned with the trace's label, in its header and every line, name.
func pennedAs(t *testing.T, intent, name string, rows ...handRow) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "hand")
	testkit.Must(t, os.Mkdir(dir, 0o700))
	h := trace.Header{Format: trace.Format, Proxy: "tyto record test", Mode: "local", Label: name, Start: epoch,
		DownstreamSHA256: strings.Repeat("ab", 32), Upstream: handUpstream, Intent: intent}
	w, err := trace.Create(dir, h, 1<<30)
	testkit.Must(t, err)
	stored := func(seq int, side string, data []byte) *trace.Body {
		b, err := w.Put("bodies/"+strconv.Itoa(seq)+"."+side, data)
		testkit.Must(t, err)
		b.Type = "application/json"
		return &b
	}
	end := 0.0
	for i, row := range rows {
		l := row.line
		if l.Seq == 0 {
			l.Seq = i + 1
		}
		if l.Conn == 0 {
			l.Conn = 1
		}
		l.Label = name
		if l.Method == "" {
			l.Method = "GET"
		}
		if l.Path == "" {
			l.Path = l.RawPath
		}
		if l.Status == (trace.Status{}) {
			l.Status.Code = 200
		}
		if l.Auth == "" {
			l.Auth = "none"
		}
		if row.req != nil {
			typ := l.ReqHeaders.ContentType
			l.ReqBody, l.ReqBytes = stored(l.Seq, "req", row.req), int64(len(row.req))
			if typ != "" {
				l.ReqBody.Type = typ
			}
		}
		if row.resp != nil {
			l.RespBody, l.RespBytes = stored(l.Seq, "resp", row.resp), int64(len(row.resp))
			for _, f := range l.RespHeaderList {
				if strings.EqualFold(string(f.Name), "Content-Type") {
					l.RespBody.Type = f.Value
				}
			}
		}
		if err := w.Add(l); err != nil {
			t.Fatalf("row %d: %v", i, err)
		}
		end = max(end, l.T+l.DurMs/1000)
	}
	testkit.Must(t, w.Stop(trace.Stop{T: end + 1}))
	testkit.Must(t, w.Close())
	return dir
}

// row is a hand line of method and raw path answered status, with a response body when resp is not empty.
func row(method, rawPath string, status int, resp string) handRow {
	r := handRow{line: trace.Line{Method: trace.Text(method), RawPath: trace.Text(rawPath),
		Status: trace.Status{Code: status}}}
	if resp != "" {
		r.resp = []byte(resp)
	}
	return r
}

// wordsFile writes a list of words, one a line, and returns its path.
func wordsFile(t *testing.T, words ...string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "words.txt")
	testkit.Must(t, os.WriteFile(p, []byte(strings.Join(words, "\n")+"\n"), 0o600))
	return p
}

// vetted runs tyto record verify with args and returns its exit code and standard error.
func vetted(t *testing.T, args ...string) (int, string) {
	t.Helper()
	inv := invoke(t, append([]string{"verify"}, args...)...)
	code := inv.ended(t)
	return code, inv.stderr.String()
}

// flagged is one finding verify lists: its matcher and the file it is in, relative to the trace's directory; or a
// write in a read-only trace, matcher "write", at seq.
type flagged struct {
	matcher, file, pointer string
	seq                    int
}

var (
	scanLine  = regexp.MustCompile(`^tyto record verify: ([a-z0-9-]+) finding in "([^"]+)" at "([^"]*)"$`)
	writeLine = regexp.MustCompile(`^tyto record verify: write finding at seq ([0-9]+)$`)
)

// findings are the findings verify listed on stderr, in order.
func findings(stderr string) []flagged {
	var out []flagged
	sc := bufio.NewScanner(strings.NewReader(stderr))
	for sc.Scan() {
		if m := scanLine.FindStringSubmatch(sc.Text()); m != nil {
			out = append(out, flagged{matcher: m[1], file: m[2], pointer: m[3]})
		}
		if m := writeLine.FindStringSubmatch(sc.Text()); m != nil {
			n, _ := strconv.Atoi(m[1])
			out = append(out, flagged{matcher: "write", seq: n})
		}
	}
	return out
}

// holds says whether got holds a finding of matcher in file.
func holds(got []flagged, matcher, file string) bool {
	for _, f := range got {
		if f.matcher == matcher && f.file == file {
			return true
		}
	}
	return false
}

// writesAt are the seqs of the writes got lists.
func writesAt(got []flagged) []int {
	var out []int
	for _, f := range got {
		if f.matcher == "write" {
			out = append(out, f.seq)
		}
	}
	return out
}

// marked says whether the marker stands at dir's root.
func marked(t *testing.T, dir string) bool {
	t.Helper()
	info, err := os.Lstat(filepath.Join(dir, marker.Name))
	if errors.Is(err, fs.ErrNotExist) {
		return false
	}
	if err != nil {
		t.Fatal(err)
	}
	return !info.IsDir()
}

// reheaded rewrites the trace's first line at dir with member, a JSON member written as the writer would write
// it, added last.
func reheaded(t *testing.T, dir, member string) {
	t.Helper()
	p := filepath.Join(dir, trace.File)
	data, err := os.ReadFile(p)
	testkit.Must(t, err)
	first, rest, _ := strings.Cut(string(data), "\n")
	first = strings.TrimSuffix(first, "}") + "," + member + "}"
	testkit.Must(t, os.WriteFile(p, []byte(first+"\n"+rest), 0o600))
}

// headerMembers is the trace's first line at dir, decoded.
func headerMembers(t *testing.T, dir string) map[string]json.RawMessage {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, trace.File))
	testkit.Must(t, err)
	first, _, _ := strings.Cut(string(data), "\n")
	var h map[string]json.RawMessage
	testkit.Must(t, json.Unmarshal([]byte(first), &h))
	return h
}

// treeSum is the hash of the directory at dir as the sanitizer's report defines an output's: the sha256 of one line
// per file but the root marker, sorted by path, of its path, a NUL, its sha256 in hex and a newline.
func treeSum(t *testing.T, dir string) string {
	t.Helper()
	sums := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || p == filepath.Join(dir, marker.Name) {
			return err
		}
		data, err := os.ReadFile(p)
		rel, _ := filepath.Rel(dir, p)
		s := sha256.Sum256(data)
		sums[filepath.ToSlash(rel)] = hex.EncodeToString(s[:])
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, name := range slices.Sorted(maps.Keys(sums)) {
		b.WriteString(name + "\x00" + sums[name] + "\n")
	}
	s := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(s[:])
}

// stampOf is a stamp member naming the sanitizer as sanitizer, one rule file named rule, and output as the hash of
// the output it was written on.
func stampOf(sanitizer, rule, output string) string {
	return `"sanitized":{"sanitizer":"` + sanitizer + `","rules":[{"name":"` + rule + `","version":1,"sha256":"` +
		strings.Repeat("0123456789abcdef", 4) + `"}],"output":"` + output + `","report":"` +
		strings.Repeat("fedcba9876543210", 4) + `"}`
}
