// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/testing/hooks"
	"github.com/sineferro/tyto/testing/stubbmc"
)

// bodyFileOf is the body file of the first GET of url that requests.jsonl in out holds, read as the run
// writes it.
func bodyFileOf(t *testing.T, out, url string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(out, "requests.jsonl"))
	if err != nil {
		t.Error(err)
		return ""
	}
	for line := range strings.Lines(string(data)) {
		var l capdir.Request
		if err := json.Unmarshal([]byte(line), &l); err != nil {
			t.Error(err)
			return ""
		}
		if l.Method == "GET" && l.URL == url && l.Body != nil {
			return filepath.Join(out, l.Body.File)
		}
	}
	t.Errorf("requests.jsonl holds no body for %s", url)
	return ""
}

// onSend calls f before each request the run sends, with how many of that method and target it sent before.
func onSend(t *testing.T, f func(method, target string, before int)) {
	var mu sync.Mutex
	seen := map[[2]string]int{}
	hooks.OnCaptureSend(func(method, target string) (string, string) {
		mu.Lock()
		n := seen[[2]string{method, target}]
		seen[[2]string{method, target}]++
		mu.Unlock()
		f(method, target, n)
		return method, target
	})
	t.Cleanup(func() { hooks.OnCaptureSend(nil) })
}

// reachBytes is the bytes v holds, and those of everything it points to.
func reachBytes(v reflect.Value) int {
	n := int(v.Type().Size())
	switch v.Kind() {
	case reflect.String:
		n += v.Len()
	case reflect.Pointer:
		if !v.IsNil() {
			n += reachBytes(v.Elem())
		}
	case reflect.Slice:
		for i := range v.Len() {
			n += reachBytes(v.Index(i))
		}
	case reflect.Struct:
		n = 0
		for i := range v.NumField() {
			n += reachBytes(v.Field(i))
		}
		n = max(n, int(v.Type().Size()))
	case reflect.Array:
		n = 0
		for i := range v.Len() {
			n += reachBytes(v.Index(i))
		}
	case reflect.Interface, reflect.Map, reflect.Chan, reflect.Func:
		panic("reachBytes: a kind it does not measure")
	}
	return n
}

func TestSecondPassStops(t *testing.T) {
	const (
		root = "/redfish/v1/"
		s1   = "/redfish/v1/S1"
		s2   = "/redfish/v1/S2"
		s3   = "/redfish/v1/S3"
	)
	tree := func(t *testing.T, first ...stubbmc.Rule) *bmc {
		return serveTree(t, append(first, at(root, rootLinking(s1, s2, s3)), sensorAt(s1), sensorAt(s2), sensorAt(s3))...)
	}
	crawled := []string{s1, s2, s3}
	// writes counts the writes of volatile.json after create, each failed with fail when it is given.
	writes := func(t *testing.T, fail error) *int {
		n := new(int)
		hooks.OnCaptureVolatile(func(capdir.Volatile) error {
			*n++
			return fail
		})
		t.Cleanup(func() { hooks.OnCaptureVolatile(nil) })
		return n
	}
	once := func(t *testing.T, n *int) {
		t.Helper()
		if *n != 1 {
			t.Errorf("volatile.json was written %d times, want once", *n)
		}
	}

	t.Run("T-CAP-226", func(t *testing.T) {
		t.Run("a 503, then a 200", inBubble(func(t *testing.T) {
			b := tree(t, busy(s1, 2))
			r := passing(t, b, capture.Pass2Default)
			n := writes(t, nil)
			clean(t, driven(t, r, b))
			once(t, n)
			want := thenPass(crawled, s1)
			onlyRequests(t, b, insertAfterLast(want, s1, get(root), get(s1), get(s2), get(s3))...)
			d := readOut(t, r.Out)
			statusesAre(t, d, s1, 200, 503, 200)
			volatileIs(t, d, true, comparedAs(t, d, s1, false, false), comparedAs(t, d, s2, false, false),
				comparedAs(t, d, s3, false, false))
		}))
		t.Run("the request cap", inBubble(func(t *testing.T) {
			b := tree(t)
			r := passing(t, b, capture.Pass2Default)
			// The crawl's twelve requests, the session read, S1 and S2.
			r.Limits.MaxRequests = 15
			n := writes(t, nil)
			ended(t, driven(t, r, b), r.Out.Path, 10, "max-requests")
			once(t, n)
			want := thenPass(crawled, s1, s2)
			onlyRequests(t, b, append(want[:len(want)-2], remove(session1))...)
			d := readOut(t, r.Out)
			volatileIs(t, d, false, comparedAs(t, d, s1, false, false), comparedAs(t, d, s2, false, false))
		}))
		t.Run("unhealthy on a cut body", inBubble(func(t *testing.T) {
			cut := jsonAnswer("GET", s3, 2, typed(s3, sensorKind, `"Oem":"half of this body is never sent"`))
			cut.Fault = stubbmc.FaultResetMidBody
			b := tree(t, cut, busy(root, 2))
			r := passing(t, b, capture.Pass2Default)
			r.Limits.ErrorRun, r.Limits.HealthFails = 1, 1
			n := writes(t, nil)
			ended(t, driven(t, r, b), r.Out.Path, 10, "unhealthy")
			once(t, n)
			// Every selected resource was sent, yet the pass did not end without a stop.
			want := thenPass(crawled, s1, s2, s3)
			onlyRequests(t, b, append(want[:len(want)-2], get(root), remove(session1))...)
			d := readOut(t, r.Out)
			if d.Capture.Sessions.End != nil || d.Capture.HostState.End != nil {
				t.Errorf("capture.json has an end snapshot %v or host state %v", d.Capture.Sessions.End, d.Capture.HostState.End)
			}
			volatileIs(t, d, false, comparedAs(t, d, s1, false, false), comparedAs(t, d, s2, false, false),
				notComparedAs(t, d, s3, 200, "body"))
		}))
		t.Run("volatile.json not written", inBubble(func(t *testing.T) {
			b := tree(t)
			var lastBefore []stubbmc.Entry
			n := 0
			hooks.OnCaptureVolatile(func(capdir.Volatile) error {
				n++
				lastBefore = b.Log()
				return errors.New("volatile fault")
			})
			t.Cleanup(func() { hooks.OnCaptureVolatile(nil) })
			r := passing(t, b, capture.Pass2Default)
			ended(t, driven(t, r, b), r.Out.Path, 10, "write-error")
			once(t, &n)
			if len(lastBefore) == 0 {
				t.Fatal("volatile.json was never written")
			}
			if last := lastBefore[len(lastBefore)-1]; last.Method != "DELETE" || last.Target != session1 ||
				len(lastBefore) != len(b.Log()) {
				t.Errorf("volatile.json was written after %s %s, with %d requests then and %d at the end; want after the logout",
					last.Method, last.Target, len(lastBefore), len(b.Log()))
			}
		}))
	})

	t.Run("T-CAP-234", func(t *testing.T) {
		for name, fault := range map[string]func(out string) (restore func()){
			"a pass-2 body not written": func(out string) func() { return unwritable(t, out) },
			"a pass-2 line not written": func(out string) func() { return unappendable(t, out, "requests.jsonl") },
		} {
			t.Run(name, inBubble(func(t *testing.T) {
				b := tree(t)
				r := passing(t, b, capture.Pass2Default)
				restore := func() {}
				onSend(t, func(method, target string, before int) {
					if method == "GET" && target == s2 && before == 1 {
						restore = fault(r.Out.Path)
					}
				})
				res := driven(t, r, b)
				restore()
				ended(t, res, r.Out.Path, 10, "write-error")
				lastIs(t, b, "DELETE", session1)
				d := readOut(t, r.Out)
				volatileIs(t, d, false, comparedAs(t, d, s1, false, false))
				for _, e := range d.Volatile.Resources {
					if !slices.ContainsFunc(d.Requests, func(l capdir.Request) bool {
						return l.Seq == e.Second && l.URL == e.URL
					}) {
						t.Errorf("%s's entry names line %d, which requests.jsonl does not hold", e.URL, e.Second)
					}
				}
			}))
		}
		t.Run("a first body not read back", inBubble(func(t *testing.T) {
			b := tree(t)
			r := passing(t, b, capture.Pass2Default)
			onSend(t, func(method, target string, before int) {
				if method == "GET" && target == s2 && before == 0 {
					if err := os.Remove(bodyFileOf(t, r.Out.Path, s1)); err != nil {
						t.Error(err)
					}
				}
			})
			ended(t, driven(t, r, b), r.Out.Path, 10, "write-error")
			untouched(t, readOut(t, r.Out))
		}))
		t.Run("no fault", inBubble(func(t *testing.T) {
			b := tree(t)
			r := passing(t, b, capture.Pass2Default)
			clean(t, driven(t, r, b))
			d := readOut(t, r.Out)
			volatileIs(t, d, true, comparedAs(t, d, s1, false, false), comparedAs(t, d, s2, false, false),
				comparedAs(t, d, s3, false, false))
		}))
	})

	t.Run("T-CAP-238", func(t *testing.T) {
		// cutAfterCrawl runs the tree under --pass2 all, calling cut once S3's first answer is kept, the crawl's
		// last, with S1's first body removed so that reading it first would stop the run otherwise.
		cutAfterCrawl := func(t *testing.T, ctx context.Context, r *capture.Run, b *bmc, cut func()) result {
			hooks.OnCaptureFirst(func(url string, _ any) {
				if url == s3 {
					if err := os.Remove(bodyFileOf(t, r.Out.Path, s1)); err != nil {
						t.Error(err)
					}
					cut()
				}
			})
			t.Cleanup(func() { hooks.OnCaptureFirst(nil) })
			r.Limits.Pass2Delay = 0 // so that a run the cut misses is not held past the failsafe
			return finish(t, launch(ctx, r))
		}
		stoppedBeforePass := func(t *testing.T, b *bmc, r *capture.Run) {
			t.Helper()
			if n := count(b.Log(), "GET", session1); n != 0 {
				t.Errorf("%d reads of the session, want none", n)
			}
			d := readOut(t, r.Out)
			if got := passURLs(t, d); len(got) != 0 {
				t.Errorf("pass-2 lines for %v, want none", got)
			}
			untouched(t, d)
		}
		t.Run("a signal", inBubble(func(t *testing.T) {
			b := tree(t)
			r := passing(t, b, capture.Pass2All)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			ended(t, cutAfterCrawl(t, ctx, r, b, cancel), r.Out.Path, 10, "signal")
			stoppedBeforePass(t, b, r)
		}))
		t.Run("the runtime cap", inBubble(func(t *testing.T) {
			b := tree(t)
			r := passing(t, b, capture.Pass2All)
			r.Limits.MaxRuntime = time.Second
			ended(t, cutAfterCrawl(t, t.Context(), r, b, func() { time.Sleep(r.Limits.MaxRuntime) }), r.Out.Path, 10,
				"max-runtime")
			stoppedBeforePass(t, b, r)
		}))
	})
}

func TestSecondPassHolds(t *testing.T) {
	const (
		root = "/redfish/v1/"
		s    = "/redfish/v1/S"
	)
	t.Run("T-CAP-235", inBubble(func(t *testing.T) {
		const many = 1500
		// keptFor runs a tree of many resources answering 404 with etag, and the root and S answering 200 with
		// it, S's second answer with again; it returns what capture kept of each first answer.
		keptFor := func(t *testing.T, etag, again string) map[string]any {
			var mu sync.Mutex
			kept := map[string]any{}
			hooks.OnCaptureFirst(func(url string, v any) {
				mu.Lock()
				defer mu.Unlock()
				kept[url] = v
			})
			t.Cleanup(func() { hooks.OnCaptureFirst(nil) })
			tag := func(v string) wire.Header { return wire.Header{Name: "ETag", Value: v} }
			ids := make([]string, many)
			var rules []stubbmc.Rule
			for i := range ids {
				ids[i] = fmt.Sprintf("/redfish/v1/N%d", i)
				rules = append(rules, answer("GET", ids[i], 0, 404, []wire.Header{tag(etag),
					{Name: "Content-Length", Value: "0"}}, ""))
			}
			b := serveTree(t, append(rules, withHeaders(root, 0, rootLinking(append(ids, s)...), tag(etag)),
				withHeaders(s, 2, typed(s, sensorKind), tag(again)), withHeaders(s, 0, typed(s, sensorKind), tag(etag)))...)
			r := passing(t, b, capture.Pass2Default)
			r.Limits.MaxRequests = 2 * many
			clean(t, driven(t, r, b))
			d := readOut(t, r.Out)
			volatileIs(t, d, true, comparedAs(t, d, s, true, false))
			return kept
		}
		long := `"` + strings.Repeat("e", 60<<10) + `"`
		large := keptFor(t, long, long[:len(long)-2]+`f"`)
		small := keptFor(t, `"abcd"`, `"abcf"`)
		for name, kept := range map[string]map[string]any{"60 KiB": large, "6-byte": small} {
			if got := slices.Sorted(maps.Keys(kept)); !slices.Equal(got, []string{root, s}) {
				t.Fatalf("with the %s ETag, capture kept the first answers of %d resources, want the root and S alone",
					name, len(got))
			}
		}
		for _, url := range []string{root, s} {
			if a, b := reachBytes(reflect.ValueOf(large[url])), reachBytes(reflect.ValueOf(small[url])); a != b {
				t.Errorf("%s: capture keeps %d bytes of its first answer with a 60 KiB ETag and %d with a 6-byte one", url,
					a, b)
			}
		}
	}))
}

func TestClockSkewEdges(t *testing.T) {
	const root = "/redfish/v1/"
	imf := func(at time.Time) string { return at.UTC().Format(http.TimeFormat) }

	t.Run("T-CAP-237", func(t *testing.T) {
		// loginDated answers the scripted login with a Date at shift from the clock as the run starts.
		loginDated := func(shift time.Duration) stubbmc.Rule {
			return answer("POST", coll, 0, 201, []wire.Header{{Name: "X-Auth-Token", Value: "stub-session-token-x"},
				{Name: "Location", Value: session1}, {Name: "Date", Value: imf(epoch.Add(shift))},
				{Name: "Content-Length", Value: "2"}}, "{}")
		}
		// The root's date is the clock's, each spoilt one way or not at all; one refused leaves the skew to the
		// login's, 2 s ahead. The run starts on a Monday.
		rfc850 := epoch.UTC().Format("Monday, 02-Jan-06 15:04:05 GMT")
		for _, c := range []struct {
			name, date string
			want       capdir.Skew
		}{
			{"a fraction of a second .5", strings.Replace(imf(epoch), " GMT", ".5 GMT", 1), capdir.Skew{MS: 2000, Seq: 2}},
			{"a fraction of a second .0", strings.Replace(imf(epoch), " GMT", ".0 GMT", 1), capdir.Skew{MS: 2000, Seq: 2}},
			{"UTC for GMT", strings.Replace(imf(epoch), " GMT", " UTC", 1), capdir.Skew{MS: 2000, Seq: 2}},
			{"a day name in lower case", strings.Replace(imf(epoch), "Mon,", "mon,", 1), capdir.Skew{MS: 2000, Seq: 2}},
			{"a one-digit day", strings.Replace(imf(epoch.AddDate(0, 0, -20)), " 03 ", " 3 ", 1), capdir.Skew{MS: 2000, Seq: 2}},
			{"a whole day name in the short form", strings.Replace(imf(epoch), "Mon,", "Monday,", 1),
				capdir.Skew{MS: 2000, Seq: 2}},
			{"the wrong day", strings.Replace(imf(epoch), "Mon,", "Thu,", 1), capdir.Skew{MS: 0, Seq: 1}},
			{"the wrong whole day name", strings.Replace(rfc850, "Monday,", "Thursday,", 1), capdir.Skew{MS: 0, Seq: 1}},
		} {
			t.Run(c.name, inBubble(func(t *testing.T) {
				b := serveBare(t, func(sc *stubbmc.Script) {
					scripted(session1, loginDated(2*time.Second), dated(root, 0, rootLinking(), c.date))(sc)
				})
				r, _ := newRun(t, b)
				clean(t, driven(t, r, b))
				skewIs(t, r.Out.Path, &c.want)
			}))
		}
		t.Run("a head whose framing cannot be read", inBubble(func(t *testing.T) {
			b := serveTree(t, raw("GET", coll, 1, 200, "Date: "+imf(epoch), "Content-Length: 3"),
				dated("/redfish/v1/Systems", 0, `{"Members":[]}`, imf(epoch.Add(3*time.Second))), at(root, rootLinking()))
			r, _ := newRun(t, b)
			clean(t, driven(t, r, b))
			d := readOut(t, r.Out)
			if snap := lineFor(t, d, "GET", coll); snap.Status != 0 {
				t.Fatalf("the start snapshot has status %d, want none read", snap.Status)
			}
			skewIs(t, r.Out.Path, &capdir.Skew{MS: 3000, Seq: lineFor(t, d, "GET", "/redfish/v1/Systems").Seq})
		}))
		for name, fault := range map[string]func(out string) (restore func()){
			"a body not written": func(out string) func() { return unwritable(t, out) },
			"a line not written": func(out string) func() { return unappendable(t, out, "requests.jsonl") },
		} {
			t.Run(name, inBubble(func(t *testing.T) {
				const systems = "/redfish/v1/Systems"
				b := serveTree(t, dated(systems, 0, `{"Members":[]}`, imf(epoch)), at(root, rootLinking()))
				r, _ := newRun(t, b)
				restore := func() {}
				onSend(t, func(method, target string, _ int) {
					if method == "GET" && target == systems {
						restore = fault(r.Out.Path)
					}
				})
				res := driven(t, r, b)
				restore()
				ended(t, res, r.Out.Path, 10, "write-error")
				skewIs(t, r.Out.Path, nil)
			}))
		}
	})
}
