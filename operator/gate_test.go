// SPDX-License-Identifier: BSD-3-Clause

package operator_test

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/operator"
)

// tally is a body that counts the bytes read from it, and says how long it is declared to be.
type tally struct {
	r io.Reader
	n int
}

func (t *tally) Read(p []byte) (int, error) {
	n, err := t.r.Read(p)
	t.n += n
	return n, err
}

// call sends a request whose body is r, declared length bytes long, or undeclared when length is -1.
func call(h http.Handler, method, target, auth string, r io.Reader, length int64) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, r)
	req.ContentLength = length
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	return serve(h, req)
}

// refusedAs says w is a refusal of the status and nothing more: a 400, a 403 or a 409 gives exactly one reason, and any other
// status has no Content-Type and no body.
func refusedAs(t *testing.T, what string, w *httptest.ResponseRecorder, status int) {
	t.Helper()
	if status == 400 || status == 403 || status == 409 {
		reasonOf(t, what, w, status)
		return
	}
	if w.Code != status || w.Header().Get("Content-Type") != "" || w.Body.Len() != 0 {
		t.Errorf("%s = %d %q %q, want a bare %d", what, w.Code, w.Header().Get("Content-Type"), w.Body.String(), status)
	}
}

// registered is the routes the full backend registers, which the matrices below walk instead of a list of their own.
func registered(t *testing.T) []operator.Registered {
	t.Helper()
	var called int
	_, regs := operator.Registrations(bearing(secret), fullBackend(&called), func([]func()) {})
	if len(regs) < 20 {
		t.Fatalf("only %d routes registered", len(regs))
	}
	return regs
}

func fullBackend(called *int) operator.Backend {
	b := watched(called)
	b.ReadGuard, b.RestoreBytes = guard, machineMax
	return b
}

// sampleOf is a body the route takes, from the table of every route; a route with no row there fails its test.
func sampleOf(t *testing.T, method, path string) string {
	t.Helper()
	for _, r := range routes {
		if at, _, _ := strings.Cut(r.path, "?"); at == path && r.method == method {
			return r.body
		}
	}
	t.Fatalf("route %s %s has no sample body in the routes table", method, path)
	return ""
}

// Two nodes of the same routes, whose operations are registered once, each answer for themselves alone.
func TestNodesApart(t *testing.T) {
	t.Parallel()
	t.Run("a request reaches the node it was sent to", func(t *testing.T) {
		var first, second int
		hs := []http.Handler{operator.Handler(bearing(secret), fullBackend(&first)),
			operator.Handler(bearing(secret), fullBackend(&second))}
		for _, r := range registered(t) {
			method, body := r.Method, sampleOf(t, r.Method, r.Path)
			first, second = 0, 0
			w := send(hs[0], method, r.Path, body)
			one := first
			if first, second = 0, 0; send(hs[1], method, r.Path, body).Code != w.Code || first != 0 || second != one {
				t.Errorf("%s makes %d calls into its own node and %d into another, want %d and none", r.ID, second, first, one)
			}
		}
	})
	t.Run("the snapshot that one node keeps is not another's", func(t *testing.T) {
		mine := operator.Handler(bearing(secret), fullBackend(new(int)))
		other := operator.Handler(bearing(secret), fullBackend(new(int)))
		if w := takenAs(mine, "a"); w.Code != 204 {
			t.Fatalf("the take = %d, want 204", w.Code)
		}
		if got := reasonOf(t, "the fetch from another node", takenOf(other, "a"), 409); got != "not-taken" {
			t.Errorf("the fetch from another node is refused with %q, want not-taken", got)
		}
	})
	t.Run("a node holds one body to restore or check at a time, and another node's waits for none of it", func(t *testing.T) {
		var held, most atomic.Int32
		b := fullBackend(nil)
		b.Restore = func([]byte) error { held.Add(-1); return nil }
		b.RestoreCheck = b.Restore
		quiet := fullBackend(nil)
		quiet.Restore = func([]byte) error { return nil }
		h, other := operator.Handler(bearing(secret), b), operator.Handler(bearing(secret), quiet)
		body := func() io.Reader { // it is held from the first read of it to the end of its restore
			first := true
			return readerFunc(func(p []byte) (int, error) {
				if !first {
					return 0, io.EOF
				}
				first = false
				if n := held.Add(1); n > most.Load() {
					most.Store(n)
				}
				if w := send(other, "POST", "/admin/v1/restore", `{}`); w.Code != 204 {
					t.Errorf("another node's restore = %d, want 204", w.Code)
				}
				return copy(p, `{}`), nil
			})
		}
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() { sendFrom(h, "POST", "/admin/v1/restore", body()) })
			wg.Go(func() { sendFrom(h, "POST", "/admin/v1/restore/check", body()) })
		}
		wg.Wait()
		if n := most.Load(); n != 1 {
			t.Errorf("%d bodies of restores were held at once, want 1", n)
		}
	})
}

type readerFunc func(p []byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

func TestBeforeAuthentication(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-075", func(t *testing.T) {
		var called int
		reads := &tally{r: strings.NewReader(strings.Repeat("x", 1<<20))}
		type shape struct {
			what, method, target string
			length               int64
		}
		var shapes []shape
		for _, r := range registered(t) {
			method, body := r.Method, sampleOf(t, r.Method, r.Path)
			shapes = append(shapes, shape{"valid " + r.ID, method, r.Path, int64(len(body))},
				shape{"over the cap " + r.ID, method, r.Path, r.Max + 1}, shape{"wrong method " + r.ID, "TRACE", r.Path, 0})
			if method == "GET" {
				shapes = append(shapes, shape{"HEAD " + r.ID, "HEAD", r.Path, 0})
			}
		}
		for _, p := range []string{"/", "/nothing", "//x", "/admin/v1/%73tatus", "/admin/v1/status/", "/admin/v1/openapi.json",
			"/admin/v1/openapi.yaml", "/admin/v1/docs"} {
			shapes = append(shapes, shape{"path " + p, "GET", p, 0})
		}
		shapes = append(shapes, shape{"OPTIONS *", "OPTIONS", "*", 0})
		for _, token := range []string{secret, ""} {
			for _, auth := range []string{"", "Bearer wrong", "Basic " + secret, "Bearer", "Bearer " + secret + " "} {
				if token == secret && auth == "Bearer "+secret+" " {
					continue // not a wrong token everywhere: trailing space is part of it
				}
				h := handler(token, watched(&called))
				for _, s := range shapes {
					called, reads.n = 0, 0
					w := call(h, s.method, s.target, auth, reads, s.length)
					refusedAs(t, s.what+" with "+auth, w, 401)
					if w.Header().Get("WWW-Authenticate") != "Bearer" || reads.n != 0 || called != 0 {
						t.Errorf("%s with %q: WWW-Authenticate %q, %d bytes read, %d calls; want Bearer, none, none",
							s.what, auth, w.Header().Get("WWW-Authenticate"), reads.n, called)
					}
				}
			}
		}
	})
}

func TestRefusalsAfterAuthentication(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-076", func(t *testing.T) {
		var called int
		full := handler(secret, watched(&called))
		t.Run("a path the API does not hold is a bare 404, with no body read", func(t *testing.T) {
			for _, p := range []string{"/", "/nothing", "/admin/v1/status/", "/admin/v2/status", "/admin//v1/status",
				"/admin/v1/./status", "/admin/v1/%73tatus", "/admin/v1%2Fstatus", "/admin/v1/openapi.yaml", "/admin/v1/docs",
				"/admin/v1/schemas/Status", "/admin/v1/openapi-3.0.json"} {
				reads := &tally{r: strings.NewReader("{}")}
				refusedAs(t, "GET "+p, call(full, "GET", p, "Bearer "+secret, reads, 2), 404)
				if reads.n != 0 {
					t.Errorf("GET %s read %d bytes of a body", p, reads.n)
				}
			}
			refusedAs(t, "OPTIONS *", call(full, "OPTIONS", "*", "Bearer "+secret, nil, 0), 404)
		})
		t.Run("another method, HEAD included, is a bare 405 naming the methods the path takes", func(t *testing.T) {
			takes := map[string][]string{}
			for _, r := range registered(t) {
				takes[r.Path] = append(takes[r.Path], r.Method)
				slices.Sort(takes[r.Path])
			}
			for _, r := range registered(t) {
				for _, m := range []string{"TRACE", "DELETE", "HEAD", "OPTIONS", "GET", "POST"} {
					if slices.Contains(takes[r.Path], m) {
						continue
					}
					called = 0
					w := call(full, m, r.Path, "Bearer "+secret, nil, 0)
					refusedAs(t, m+" "+r.ID, w, 405)
					if want := strings.Join(takes[r.Path], ", "); w.Header().Get("Allow") != want || called != 0 {
						t.Errorf("%s %s: Allow %q with %d calls, want %q and none", m, r.ID, w.Header().Get("Allow"), called,
							want)
					}
				}
			}
		})
		t.Run("a declared body over the cap is a bare 413 with no byte read, and the cap itself is served", func(t *testing.T) {
			for _, r := range registered(t) {
				if r.Max == 0 {
					continue
				}
				method, body := r.Method, sampleOf(t, r.Method, r.Path)
				called = 0
				reads := &tally{r: strings.NewReader(strings.Repeat(" ", int(min(r.Max+1, 1<<20))))}
				refusedAs(t, r.ID+" over", call(full, method, r.Path, "Bearer "+secret, reads, r.Max+1), 413)
				if reads.n != 0 || called != 0 {
					t.Errorf("%s over the cap: %d bytes read, %d calls", r.ID, reads.n, called)
				}
				if strings.HasPrefix(r.ID, "restore") {
					continue // its cap is the node's, and sixty megabytes of padding is the cap matrix's
				}
				padded := body + strings.Repeat(" ", int(r.Max)-len(body))
				w := call(full, method, r.Path, "Bearer "+secret, strings.NewReader(padded), r.Max)
				if w.Code >= 300 || called == 0 {
					t.Errorf("%s at its cap = %d with %d calls, want it served", r.ID, w.Code, called)
				}
			}
		})
		t.Run("a GET's body is never read, and an absolute-form target is served as its path", func(t *testing.T) {
			reads := &tally{r: strings.NewReader("{}")}
			if w := call(full, "GET", "/admin/v1/status", "Bearer "+secret, reads, 1<<30); w.Code != 200 || reads.n != 0 {
				t.Errorf("GET with a declared gigabyte = %d after %d bytes, want 200 and none", w.Code, reads.n)
			}
			if w := call(full, "GET", "http://host.example/admin/v1/status", "Bearer "+secret, nil, 0); w.Code != 200 {
				t.Errorf("an absolute-form target = %d, want 200", w.Code)
			}
		})
	})
	t.Run("T-REPLAY-219", func(t *testing.T) {
		var calls int
		b := watched(&calls)
		b.Act, b.Console, b.Controller, b.Snapshot, b.Restore, b.RestoreCheck, b.Power = nil, nil, nil, nil, nil, nil, nil
		b.Machine, b.Changes, b.Clocks, b.Structure, b.Presentation, b.Ask = nil, nil, nil, nil, nil, nil
		b.Replace, b.Numbers, b.Renumber = nil, nil, nil
		replay := handler(secret, b)
		for _, r := range registered(t) {
			method, body := r.Method, sampleOf(t, r.Method, r.Path)
			held := strings.HasPrefix(r.ID, "machine") || strings.HasPrefix(r.ID, "snapshot") ||
				strings.HasPrefix(r.ID, "restore") || r.ID == "graphql" ||
				strings.HasPrefix(r.ID, "controller-") && r.ID != "controller-session-timeout"
			w := call(replay, method, r.Path, "Bearer "+secret, strings.NewReader(body), int64(len(body)))
			if held {
				refusedAs(t, r.ID+" on a replay node", w, 404)
			} else if w.Code >= 400 {
				t.Errorf("%s on a replay node = %d, want it served", r.ID, w.Code)
			}
		}
	})
}

func newReq(method, target, body string) *http.Request {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+secret)
	return req
}

func serve(h http.Handler, req *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return plain(req, w)
}

// plain is w, or for a refusal of a question, which has its reason and an error with a message whatever the status, the refusal
// that any other call would give. So what holds for every call is held of questions too.
func plain(req *http.Request, w *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	var no struct {
		Reason string
		Errors []struct{ Message string }
	}
	if req.URL.Path != graphqlAt || w.Code < 400 || w.Header().Get("Content-Type") != "application/json" ||
		json.Unmarshal(w.Body.Bytes(), &no) != nil || no.Reason == "" || len(no.Errors) == 0 || no.Errors[0].Message == "" {
		return w
	}
	as := httptest.NewRecorder()
	maps.Copy(as.Header(), w.Header())
	if as.Code = w.Code; w.Code == 400 || w.Code == 409 {
		fmt.Fprintf(as.Body, "{\"reason\":%q}\n", no.Reason)
	} else {
		as.Header().Del("Content-Type")
	}
	return as
}

// The token is asked for at each request, so one that changed is refused from then on. The node's own acts go on.
func TestTokenChanges(t *testing.T) {
	t.Parallel()
	token := "the first token of a node"
	powered := 0
	b := operator.Backend{ReadGuard: guard, Act: func(machine.Act) machine.Result {
		powered++
		return machine.Result{Outcome: machine.Applied}
	}}
	b.Validity = func() operator.Validity { return operator.Validity{} }
	h := operator.Handler(func() operator.Tokens { return operator.Tokens{Admin: token} }, b)
	const path, act = "/admin/v1/machine/ac-loss", `{"feed":"feed-a"}`
	bears := func(token string) int {
		return call(h, "POST", path, "Bearer "+token, strings.NewReader(act), int64(len(act))).Code
	}
	first := token
	if code := bears(first); code != 204 || powered != 1 {
		t.Fatalf("the act with the first token = %d and was made %d times, want 204 and once", code, powered)
	}
	token = "the second token of a node"
	if code := bears(first); code != 401 || powered != 1 {
		t.Errorf("the act with the token of before = %d and was made %d times, want 401 and once", code, powered)
	}
	if code := bears(token); code != 204 || powered != 2 {
		t.Errorf("the act with the token of now = %d and was made %d times, want 204 and twice", code, powered)
	}
	if code, _, err := operator.Do(h, "machine-ac-loss", []byte(act)); code != 204 || err != nil || powered != 3 {
		t.Errorf("the node's own act = %d, %v and was made %d times, want 204 and a third time", code, err, powered)
	}
}
