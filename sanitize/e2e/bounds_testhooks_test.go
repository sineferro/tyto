// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/internal/marker"
	"github.com/sineferro/tyto/testing/hooks"
)

func init() {
	hookChecks["bounds"] = append(hookChecks["bounds"], func(t *testing.T) {
		t.Run("a run that fails while reading or writing leaves nothing behind and prints no detail", func(t *testing.T) {
			in := small(t, nil, jsonAt(sys, classify("SerialNumber", "RVSER21799")), jsonAt(sys+"/Bios", `{"a": "b"}`))
			for _, at := range []string{"read", "write", ""} {
				bodies := 0
				hooks.OnSanitizeStep(func(step, _ string) {
					if step == "write" {
						bodies++
					}
					if step == at && (at == "read" || bodies == 2) {
						panic("injected fault RVSER21799")
					}
				})
				parent := t.TempDir()
				out := filepath.Join(parent, "sanitized")
				r := runSanitize(t, "--in", in, "--out", out, "--key", keyFile(t, testKey))
				hooks.OnSanitizeStep(nil)
				left, _ := os.ReadDir(parent)
				switch {
				case at != "" && (r.code != 5 || len(left) != 0 || strings.Contains(r.text(), "RVSER21799")):
					t.Errorf("a fault while %s: exit %d, left %d entries, said %q; want 5, none and no detail", at, r.code,
						len(left), r.text())
				case at == "" && (r.code != 0 || bodies != 2 || len(left) != 2):
					t.Errorf("no fault: exit %d after %d bodies, %d entries; want 0, both bodies, output and report", r.code,
						bodies, len(left))
				}
			}
		})
	})
}

// charged is the bytes of every regular file under dir but the marker, which is what a read of it charges.
func charged(t *testing.T, dir string) int64 {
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

// totalOf makes every capture directory a run opens bounded to n bytes in all.
func totalOf(n int64) {
	hooks.OnSanitizeBounds(func(_, _ string, b *capdir.Bounds) { b.Bytes = n })
}

// sweptTotal is the bytes charged of in or of what sanitize makes of it, whichever is more: the output is read back
// under the same bound.
func sweptTotal(t *testing.T, in string, extra ...string) int64 {
	t.Helper()
	hooks.OnSanitizeBounds(nil)
	out, _ := sanitized(t, in, testKey, extra...)
	return max(charged(t, in), charged(t, out))
}

// refusedFor runs sanitize on in and requires exit 2 with line as the last it prints.
func refusedFor(t *testing.T, in, line string) {
	t.Helper()
	r := runSanitize(t, "--in", in, "--out", filepath.Join(t.TempDir(), "sanitized"), "--key", keyFile(t, testKey))
	if r.code != 2 || lastLine(r.stderr) != line {
		t.Errorf("exit %d (%q), want 2 and %q", r.code, r.stderr, line)
	}
}

// A capture directory's files and bodies are bounded in all, links.jsonl charged by its size before it is read. Each
// body is charged once, however often the run reads it. The output is read back under the same bound, so verify
// reads whatever sanitize writes.
func TestDirInputBytes(t *testing.T) {
	t.Cleanup(func() { hooks.OnSanitizeBounds(nil) })
	in := amplifier{links: 2000}.write(t)
	total := charged(t, in)
	if links := fileSize(t, in, "links.jsonl"); 2*links < total {
		t.Fatalf("links.jsonl is %d of %d bytes, want the most of them", links, total)
	}
	swept := sweptTotal(t, in)
	t.Run("at the total", func(t *testing.T) {
		totalOf(swept)
		wantSanitized(t, in)
	})
	t.Run("at the total, its bodies read again for every round of dropped tags", func(t *testing.T) {
		tagged := small(t, nil, served{"/redfish/v1/Systems/" + amplifiedSerial,
			`{"@odata.etag":"\"rv-tag-1\"","SerialNumber":"` + amplifiedSerial + `"}`,
			[][2]string{{"Content-Type", "application/json"}, {"ETag", `"rv-tag-1"`}}},
			jsonAt("/redfish/v1/Chassis/1", `{"@odata.etag":"\"rv-tag-2\"","Note":"rv-tag-1"}`))
		totalOf(sweptTotal(t, tagged, "--drop-etags"))
		wantSanitized(t, tagged, "--drop-etags")
	})
	t.Run("one byte past the total", func(t *testing.T) {
		totalOf(total - 1)
		wantBoundedRefusal(t, in, 4<<20)
	})
	t.Run("an output the sweep takes past the total", func(t *testing.T) {
		if swept == total {
			t.Fatalf("the output is no larger than the input's %d bytes", total)
		}
		totalOf(total)
		refusedFor(t, in, "tyto capture sanitize: what the sweep made passes a limit")
	})
}

// Each line that names a body pays for it, so lines naming one body over and over pass the total as copies of it would.
func TestDirBodyNamedAgain(t *testing.T) {
	t.Cleanup(func() { hooks.OnSanitizeBounds(nil) })
	in := amplifier{}.write(t)
	p := filepath.Join(in, "requests.jsonl")
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSuffix(string(data), "\n")
	var b strings.Builder
	b.WriteString(string(data))
	for seq := 2; seq <= 50; seq++ {
		b.WriteString(strings.Replace(line, `"seq":1,`, fmt.Sprintf(`"seq":%d,`, seq), 1) + "\n")
	}
	writtenFile(t, p, []byte(b.String()))
	every := charged(t, in) + 49*fileSize(t, in, "bodies/1.json")
	t.Run("the body paid for by every line", func(t *testing.T) {
		totalOf(max(every, sweptTotal(t, in)))
		wantSanitized(t, in)
	})
	t.Run("the body paid for by every line but one", func(t *testing.T) {
		totalOf(every - 1)
		refusedFor(t, in, "tyto capture sanitize: the input passes a limit")
	})
}

// The operator's ceiling on the total reaches every directory a run opens.
func TestDirMaxInput(t *testing.T) {
	t.Cleanup(func() { hooks.OnSanitizeBounds(nil) })
	var seen []int64
	hooks.OnSanitizeBounds(func(_, _ string, b *capdir.Bounds) { seen = append(seen, b.Bytes) })
	in := amplifier{}.write(t)
	sanitized(t, in, testKey, "--max-input", fmt.Sprint(int64(5)<<30))
	if len(seen) < 2 || slices.ContainsFunc(seen, func(n int64) bool { return n != 5<<30 }) {
		t.Errorf("totals %v, want 5 GiB at each open", seen)
	}
	seen = nil
	if v := runVerify(t, "--in", in, "--max-input", fmt.Sprint(int64(6)<<30)); v.code != 0 && v.code != 1 {
		t.Errorf("verify: exit %d", v.code)
	}
	if len(seen) != 1 || seen[0] != 6<<30 {
		t.Errorf("verify's totals %v, want 6 GiB", seen)
	}
}

// The request headers of every line are bounded together and the response headers apart, not summed: here under a
// bound of 20 a list, the body's line holding one response header.
func TestDirListHeaders(t *testing.T) {
	t.Cleanup(func() { hooks.OnSanitizeBounds(nil) })
	hooks.OnSanitizeBounds(func(_, _ string, b *capdir.Bounds) { b.ListHeaders = 20 })
	t.Run("19 request and 20 response headers", func(t *testing.T) {
		wantSanitized(t, amplifier{lines: 19, req: 1, resp: 1}.write(t))
	})
	for name, a := range map[string]amplifier{"21 request headers": {lines: 3, req: 7},
		"21 response headers": {lines: 4, resp: 5}} {
		t.Run(name, func(t *testing.T) {
			wantBoundedRefusal(t, a.write(t), 32<<20)
		})
	}
}

// What a capture directory's lines hold once decoded is bounded, here at 64 KiB: 40 small lines fit, 100 do not.
func TestDirHeld(t *testing.T) {
	t.Cleanup(func() { hooks.OnSanitizeBounds(nil) })
	hooks.OnSanitizeBounds(func(_, _ string, b *capdir.Bounds) { b.Held = 64 << 10 })
	t.Run("40 lines", func(t *testing.T) {
		wantSanitized(t, amplifier{lines: 40}.write(t))
	})
	t.Run("100 lines", func(t *testing.T) {
		wantBoundedRefusal(t, amplifier{lines: 100}.write(t), 32<<20)
	})
}

// A trace's output is held to twice what its input was read under, and a little room: an input at its bounds whose
// pseudonyms more than triple it is refused, and taken when the bounds leave the output room.
func TestTraceOutputBound(t *testing.T) {
	t.Cleanup(func() { hooks.OnSanitizeTraceBounds(nil) })
	body := `{"HostName": "rvh1", "Description": "` + strings.Repeat("rvh1 ", 300000) + `"}`
	dir := handTrace(t, handHost, []handLine{{line: trace.Line{RawPath: "/redfish/v1/Managers/1/NetworkProtocol",
		Path: "/redfish/v1/Managers/1/NetworkProtocol", RespHeaderList: fields("Content-Type", "application/json")},
		resp: []byte(body), respType: "application/json"}}, "", nil)
	total, one := traceBytes(t, dir)
	for _, c := range []struct {
		name  string
		total int64
		want  int
	}{{"the input at its bounds", total, 2}, {"room for the output", 4 * total, 0}} {
		t.Run(c.name, func(t *testing.T) {
			hooks.OnSanitizeTraceBounds(func(lines *int, tot, b *int64) { *tot, *b = c.total, max(one, 8*one) })
			r, out := sanitizeHand(t, dir, testKey)
			// A run with room exits 0 or 1, its findings aside.
			if r.code != c.want && (c.want != 0 || r.code != 1) {
				t.Errorf("exit %d (%q), want %d", r.code, r.stderr, c.want)
			}
			if c.want != 2 {
				if got := string(files(t, out)["bodies/1.resp"]); strings.Contains(got, "rvh1 ") {
					t.Errorf("the host name is left in the output: %.80q", got)
				}
			}
		})
	}
}

// A trace is bounded by its records after the header, by the bytes of the trace and its sidecars together, and
// by the bytes of each sidecar: a trace at each bound is taken, one past it refused before anything is written.
func TestTraceBounds(t *testing.T) {
	t.Cleanup(func() { hooks.OnSanitizeTraceBounds(nil) })
	// An upstream whose pseudonym is as long as it, so the output is the input's size and the bounds are exactly the
	// input's: the output is read back under them too.
	l := func(p string) handLine {
		return handLine{line: trace.Line{RawPath: trace.Text(p), Path: trace.Text(p),
			RespHeaderList: fields("Content-Type", "application/json")}, resp: []byte(`{"Name": "plain"}`),
			respType: "application/json"}
	}
	dir := handTrace(t, "bmc-hand-0013", []handLine{l("/redfish/v1"), l("/redfish/v1/Systems")}, "", nil)
	// Two lines and the stop.
	records := 3
	_, out := sanitizeHand(t, dir, testKey)
	total, body := traceBytes(t, dir)
	// A clean run's stamp is the one thing the output adds.
	ot, ob := traceBytes(t, out)
	stamp, _ := stampOf(t, out)
	if stamp == nil {
		t.Fatal("the clean run's output is not stamped")
	}
	ot -= int64(len(`,"sanitized":`) + len(stamp))
	if ot != total || ob != body {
		t.Fatalf("the output is %d bytes, %d a sidecar; want the input's %d and %d", ot, ob, total, body)
	}
	for _, c := range []struct {
		name        string
		lines       int
		total, body int64
		want        int
	}{
		{"at every bound", records, total, body, 0},
		{"a record over", records - 1, total, body, 2},
		{"a byte over in all", records, total - 1, body, 2},
		{"a byte over in one sidecar", records, total, body - 1, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			hooks.OnSanitizeTraceBounds(func(lines *int, tot, one *int64) { *lines, *tot, *one = c.lines, c.total, c.body })
			if r, _ := sanitizeHand(t, dir, testKey); r.code != c.want {
				t.Errorf("exit %d (%q), want %d", r.code, r.stderr, c.want)
			}
		})
	}
}

// traceBytes are the bytes of the trace in dir and its sidecars together, and of its largest sidecar.
func traceBytes(t *testing.T, dir string) (total, body int64) {
	t.Helper()
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() || d.Name() == marker.Name {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		total += info.Size()
		if d.Name() != trace.File {
			body = max(body, info.Size())
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return total, body
}

// A trace's ceilings are the operator's: --max-input bounds the trace and its sidecars together and --max-body one
// sidecar, from their defaults up.
func TestTraceCeilings(t *testing.T) {
	t.Cleanup(func() { hooks.OnSanitizeTraceBounds(nil) })
	for _, c := range []struct {
		flags       []string
		total, body int64
	}{
		{nil, 4 << 30, 64 << 20},
		{[]string{"--max-input", "5368709120", "--max-body", "134217728"}, 5 << 30, 128 << 20},
	} {
		var total, body int64
		hooks.OnSanitizeTraceBounds(func(_ *int, tot, one *int64) { total, body = *tot, *one })
		if r, _ := sanitizeHand(t, plainTrace(t), testKey, c.flags...); r.code != 0 {
			t.Errorf("%q: exit %d (%q)", c.flags, r.code, r.stderr)
		}
		if total != c.total || body != c.body {
			t.Errorf("%q: the trace was read under %d in all and %d a sidecar, want %d and %d", c.flags, total, body,
				c.total, c.body)
		}
	}
}

// bombRun sanitizes a trace of coded answers and gives its exit, report, the bytes it inflated and allocated.
func bombRun(t *testing.T, ls []handLine) (ran, wantReport, int64, uint64) {
	t.Helper()
	dir := handTrace(t, handHost, ls, "", nil)
	hooks.ResetSanitizeWork()
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	r, out := sanitizeHand(t, dir, testKey)
	runtime.ReadMemStats(&after)
	for i, l := range ls {
		if got := answerAt(t, out, i+1); !bytes.Equal(got, l.resp) {
			t.Errorf("answer %d changed", i+1)
		}
	}
	return r, reportAt(t, out), hooks.SanitizeWorkDone("decoded"), after.TotalAlloc - before.TotalAlloc
}

// A gzip and a deflate bomb decode no further than a body's cap and the run's budget, hold no more than a bounded
// buffer of what they inflate, and are left as they were with an encoded notice.
func TestTraceBombs(t *testing.T) {
	zeros := make([]byte, 256<<20)
	// The bombs are packed at the fastest level: they inflate alike, and the default level takes seconds under -race.
	var gz, zl bytes.Buffer
	gw, _ := gzip.NewWriterLevel(&gz, gzip.BestSpeed)
	zw, _ := zlib.NewWriterLevel(&zl, zlib.BestSpeed)
	for _, w := range []io.WriteCloser{gw, zw} {
		if _, err := w.Write(zeros); err != nil || w.Close() != nil {
			t.Fatal(err)
		}
	}
	bombs := map[string][]byte{"gzip": gz.Bytes(), "deflate": zl.Bytes()}
	t.Run("past a body's cap", func(t *testing.T) {
		for _, c := range []string{"gzip", "deflate"} {
			r, rep, work, grown := bombRun(t, []handLine{coded("/redfish/v1/Bomb", c, bombs[c])})
			if work > 2*(bodyCap+1) || grown > 48<<20 {
				t.Errorf("%s: %d bytes inflated, %d allocated; want at most the cap twice and a bounded buffer", c, work, grown)
			}
			if r.code != 1 || !noticed(rep, "trace/bodies/1.resp", "encoded") {
				t.Errorf("%s: exit %d, findings %+v; want an encoded notice", c, r.code, rep.Findings)
			}
		}
	})
	t.Run("past the run's budget", func(t *testing.T) {
		budget := int64(8 << 20)
		withBudget(t, budget)
		var ls []handLine
		for i, c := range []string{"gzip", "deflate", "gzip", "deflate"} {
			ls = append(ls, coded("/redfish/v1/Bomb/"+strconv.Itoa(i), c, bombs[c]))
		}
		r, rep, work, grown := bombRun(t, ls)
		// The first pass reads each answer the budget decodes, and the collection reads it again, as a capture's do.
		if work < budget || work > 2*(budget+1) || grown > 48<<20+uint64(budget) {
			t.Errorf("%d bytes inflated, %d allocated, for a budget of %d read once in and once out", work, grown, budget)
		}
		for i := range ls {
			if !noticed(rep, "trace/bodies/"+strconv.Itoa(i+1)+".resp", "encoded") {
				t.Errorf("answer %d has no encoded notice", i+1)
			}
		}
		if r.code != 1 {
			t.Errorf("exit %d, want 1", r.code)
		}
	})
}

// Weak secrets count against the collector's bounds: past its bytes the run is refused.
func TestTraceWeakBound(t *testing.T) {
	letters := func(i int) string {
		var b strings.Builder
		for ; i > 0 || b.Len() == 0; i /= 26 {
			b.WriteByte(byte('a' + i%26))
		}
		return b.String()
	}
	const each = 8 << 10
	var ls []handLine
	for i := range 17<<20/each + 1 {
		v := letters(i) + "-" + strings.Repeat("x", each-len(letters(i))-1)
		ls = append(ls, handLine{line: get("/redfish/v1/x", 200, jsonType, "", "X-Auth-Token", v).line})
	}
	r, _ := sanitizeHand(t, handTrace(t, handHost, ls, "", nil), testKey)
	if r.code != 2 || !strings.Contains(r.stderr, "the trace holds too many identifiers") {
		t.Errorf("%d bytes of weak secrets: exit %d, want 2", len(ls)*each, r.code)
	}
}

// A sidecar is read once per pass; one whose bytes change between the passes is refused, one rewritten as it was
// is not.
func TestTraceChangedSidecar(t *testing.T) {
	for _, change := range []bool{true, false} {
		dir := handTrace(t, handHost, []handLine{get("/redfish/v1/x", 200, jsonType, `{"Name": "plain"}`)}, "", nil)
		side := filepath.Join(dir, "bodies/1.resp")
		loads := 0
		hooks.OnSanitizeStep(func(step, path string) {
			if step != "trace sidecar" || path != "bodies/1.resp" {
				return
			}
			if loads++; loads == 2 {
				data := []byte(`{"Name": "plain"}`)
				if change {
					data = []byte(`{"Name": "other"}`)
				}
				if err := os.WriteFile(side, data, 0o600); err != nil {
					t.Error(err)
				}
			}
		})
		parent := t.TempDir()
		r := runCommand(t, "--trace", dir, "--trace-out", filepath.Join(parent, "trace"), "--key", keyFile(t, testKey),
			"--report", filepath.Join(parent, "report.json"))
		hooks.OnSanitizeStep(nil)
		changed := r.code == 2 && strings.Contains(r.stderr, "the trace changed while it was read")
		if loads < 2 || changed != change {
			t.Errorf("changed %v: exit %d (%q) after %d reads", change, r.code, r.stderr, loads)
		}
	}
}

// A body the input left coded for want of budget is noticed though the output, swept shorter, fits the scan's.
func TestTraceOpaqueByBudget(t *testing.T) {
	const tok = "Tok3nValue0123456789abcdefghijklmnop0123"
	first := []byte(`{"A": "` + strings.Repeat(tok+" ", 200) + `"}`)
	second := []byte(`{"Note": "plain enough"}`)
	withBudget(t, int64(len(first)+len(second)-1))
	a := coded("/redfish/v1/A", "gzip", gzipped(t, first, ""))
	a.line.ReqHeaderList = fields("X-Auth-Token", tok)
	r, out, _ := handled(t, []handLine{a, coded("/redfish/v1/B", "gzip", gzipped(t, second, ""))})
	rep := reportAt(t, out)
	if r.code != 1 || !noticed(rep, "trace/bodies/2.resp", "encoded") || noticed(rep, "trace/bodies/1.resp", "encoded") {
		t.Errorf("exit %d, findings %+v: want the second body noticed and the first read", r.code, rep.Findings)
	}
}

// A run that fails after its report, in the identity map's write, the capture output's marker removal or the move
// of a default output, writes no stamp: the stamp is the last thing a clean run writes.
func TestTraceStampLast(t *testing.T) {
	unstamped := func(t *testing.T, r ran, reached bool, tout string) {
		t.Helper()
		if !reached || r.code != 5 {
			t.Fatalf("step reached %v, exit %d (%q); want the failure, exit 5", reached, r.code, r.stderr)
		}
		if raw, first := stampOf(t, tout); raw != nil {
			t.Errorf("the trace output is stamped: %s", first)
		}
	}
	t.Run("the identity map cannot be written", func(t *testing.T) {
		parent := t.TempDir()
		tout, mapAt := filepath.Join(parent, "trace"), filepath.Join(t.TempDir(), "map")
		reached := false
		atPoint(t, "reported", func(string) {
			reached = true
			if err := os.Chmod(mapAt, 0o500); err != nil {
				t.Error(err)
			}
			t.Cleanup(func() { os.Chmod(mapAt, 0o700) })
		})
		r := runCommand(t, "--trace", plainTrace(t), "--trace-out", tout, "--key", keyFile(t, testKey), "--report",
			filepath.Join(parent, "report.json"), "--emit-map", mapAt)
		unstamped(t, r, reached, tout)
	})
	t.Run("the capture output's marker cannot be removed", func(t *testing.T) {
		in, _ := slimBuild(t)
		waivers := slimWaivers(t)
		parent := t.TempDir()
		out, tout := filepath.Join(parent, "capture"), filepath.Join(parent, "trace")
		reached := false
		atPoint(t, "reported", func(string) {
			reached = true
			if err := os.Remove(filepath.Join(out, marker.Name)); err != nil {
				t.Error(err)
			}
		})
		r := runCommand(t, "--in", in, "--out", out, "--trace", plainTrace(t), "--trace-out", tout, "--key",
			keyFile(t, testKey), "--report", filepath.Join(parent, "report.json"), "--waivers", waivers)
		unstamped(t, r, reached, tout)
	})
	t.Run("the default output cannot be moved", func(t *testing.T) {
		in, _ := slimBuild(t)
		waivers := slimWaivers(t)
		tout := filepath.Join(t.TempDir(), "trace")
		trIn := plainTrace(t)
		repo := aRoost(t)
		reached := false
		atPoint(t, "staged", func(string) {
			reached = true
			if err := os.MkdirAll(filepath.Join(repo, "captures", "sanitized", "capture"), 0o700); err != nil {
				t.Error(err)
			}
		})
		r := runCommand(t, "--in", in, "--trace", trIn, "--trace-out", tout, "--key", keyFile(t, testKey), "--waivers",
			waivers, "--roost", repo)
		unstamped(t, r, reached, tout)
	})
	t.Run("the stamp cannot be written: exit 5, the capture marked, the trace unstamped, no map", func(t *testing.T) {
		in, _ := slimBuild(t)
		waivers := slimWaivers(t)
		parent := t.TempDir()
		out, tout, mapAt := filepath.Join(parent, "capture"), filepath.Join(parent, "trace"), filepath.Join(t.TempDir(), "map")
		reached := false
		atPoint(t, "reported", func(string) {
			reached = true
			if err := os.WriteFile(filepath.Join(tout, trace.File+".stamp"), nil, 0o600); err != nil {
				t.Error(err)
			}
		})
		r := runCommand(t, "--in", in, "--out", out, "--trace", plainTrace(t), "--trace-out", tout, "--key",
			keyFile(t, testKey), "--report", filepath.Join(parent, "report.json"), "--waivers", waivers, "--emit-map", mapAt)
		unstamped(t, r, reached, tout)
		if !hasMarker(out) {
			t.Error("the capture output lost its marker on exit 5")
		}
		if !absent(t, mapAt) {
			t.Error("a run that exited 5 left its identity map")
		}
	})
	t.Run("the stamp of a default output's trace cannot be written: the move undone, the output staged and marked",
		func(t *testing.T) {
			in, _ := slimBuild(t)
			waivers := slimWaivers(t)
			tout := filepath.Join(t.TempDir(), "trace")
			trIn := plainTrace(t)
			repo := aRoost(t)
			dest := filepath.Join(repo, "captures", "sanitized", "capture")
			var staged string
			reached := false
			t.Cleanup(func() { hooks.OnSanitizeStep(nil) })
			hooks.OnSanitizeStep(func(step, path string) {
				switch step {
				case "staged":
					staged = path
				case "reported":
					reached = true
					if err := os.WriteFile(filepath.Join(tout, trace.File+".stamp"), nil, 0o600); err != nil {
						t.Error(err)
					}
				}
			})
			r := runCommand(t, "--in", in, "--trace", trIn, "--trace-out", tout, "--key", keyFile(t, testKey), "--waivers",
				waivers, "--roost", repo)
			unstamped(t, r, reached, tout)
			if !absent(t, dest) {
				t.Error("the output stayed at its destination")
			}
			if staged == "" || !hasMarker(staged) {
				t.Errorf("the output is not left in staging, marked (%q)", staged)
			}
			reportStaged(t, r, staged, dest)
		})
}
