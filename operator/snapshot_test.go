// SPDX-License-Identifier: BSD-3-Clause

package operator_test

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sineferro/tyto/operator"
)

func TestSnapshotAPI(t *testing.T) {
	t.Parallel()
	t.Run("a snapshot is the node's, and a restore hands the body to the node whole", func(t *testing.T) {
		a := &acting{}
		h := handler(secret, a.backend())
		if w := send(h, "GET", "/admin/v1/snapshot", ""); w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"format":1}` {
			t.Errorf("GET snapshot = %d %s, want 200 and the node's", w.Code, w.Body)
		}
		big := `{"format":1,"pad":"` + strings.Repeat("x", 64<<10) + `"}`
		if w := send(h, "POST", "/admin/v1/restore", big); w.Code != 204 || len(a.restored) != 1 ||
			string(a.restored[0]) != big {
			t.Errorf("POST restore of %d bytes = %d, want 204 and the body handed on whole", len(big), w.Code)
		}
	})
	t.Run("a restore the node refuses is 400", func(t *testing.T) {
		a := &acting{}
		if w := send(handler(secret, a.backend()), "POST", "/admin/v1/restore", `"refuse"`); w.Code != 400 {
			t.Errorf("a refused restore = %d, want 400", w.Code)
		}
	})
	t.Run("a check hands the body to the node to be judged alone, and is refused as a restore is", func(t *testing.T) {
		a := &acting{}
		b, judged := a.backend(), ""
		b.RestoreCheck = func(b []byte) error {
			if judged = string(b); judged == "2" {
				return operator.Conflict("host-on")
			}
			return nil
		}
		h := handler(secret, b)
		if w := send(h, "POST", "/admin/v1/restore/check", "1"); w.Code != 204 || judged != "1" {
			t.Errorf("a check = %d and the node judged %q, want 204 and the body", w.Code, judged)
		}
		if got := reasonOf(t, "a check", send(h, "POST", "/admin/v1/restore/check", "2"), 409); got != "host-on" {
			t.Errorf("a check is refused with %q, want the node's host-on", got)
		}
		if len(a.restored) != 0 {
			t.Errorf("a check restored %q", a.restored)
		}
	})
	t.Run("a snapshot whose client stops sending is refused after 10 s, one that goes on has its minute", func(t *testing.T) {
		for _, tt := range []struct{ every, want time.Duration }{{0, 10 * time.Second}, {7 * time.Second, time.Minute}} {
			synctest.Test(t, func(t *testing.T) {
				b := (&acting{}).backend()
				b.ReadGuard, b.RestoreBytes = time.Minute, 1<<20
				srv := httptest.NewTestServer(t, operator.Handler(bearing(secret), b))
				body, client := io.Pipe()
				var sending sync.WaitGroup
				defer sending.Wait()
				defer client.Close()
				sending.Go(func() {
					for _, err := client.Write([]byte(" ")); err == nil && tt.every > 0; _, err = client.Write([]byte(" ")) {
						time.Sleep(tt.every)
					}
				})
				req := newReq("POST", "http://node.example/admin/v1/restore", "")
				req.RequestURI, req.Body, req.ContentLength = "", body, 100
				begun := time.Now()
				resp, err := srv.Client().Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				if took := time.Since(begun); resp.StatusCode != 400 || took != tt.want {
					t.Errorf("sent on every %s it is answered %d after %s, want 400 after %s", tt.every, resp.StatusCode, took,
						tt.want)
				}
			})
		}
	})
	t.Run("a snapshot the node could not answer is 500, and a failure it did not name is a refusal", func(t *testing.T) {
		b := (&acting{}).backend()
		b.Snapshot = func() ([]byte, error) { return nil, fmt.Errorf("stopped: %w", operator.ErrUnavailable) }
		if w := send(handler(secret, b), "GET", "/admin/v1/snapshot", ""); w.Code != 500 || w.Body.Len() != 0 {
			t.Errorf("a failed snapshot = %d %q, want a bare 500", w.Code, w.Body.String())
		}
		b.Snapshot = func() ([]byte, error) { return nil, errors.New("stopped") }
		if w := send(handler(secret, b), "GET", "/admin/v1/snapshot", ""); w.Code != 400 {
			t.Errorf("an unnamed failure = %d, want 400", w.Code)
		}
	})
}

// takenOf asks h for the snapshot kept as name.
func takenOf(h http.Handler, name string) *httptest.ResponseRecorder {
	return send(h, "GET", "/admin/v1/snapshot/taken?name="+name, "")
}

func takenAs(h http.Handler, name string) *httptest.ResponseRecorder {
	return send(h, "POST", "/admin/v1/snapshot/take", `{"name":"`+name+`"}`)
}

func TestSnapshotTaken(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-464", func(t *testing.T) {
		// Each snapshot of the node is another, so that the kept one is told from one taken as it is fetched.
		numbered := func(fail error) (http.Handler, *error) {
			n, err := 0, fail
			return handler(secret, operator.Backend{Snapshot: func() ([]byte, error) {
				n++
				if err != nil {
					return nil, err
				}
				return fmt.Appendf(nil, `{"n":%d}`, n), nil
			}}), &err
		}
		fetched := func(t *testing.T, h http.Handler, name, want string) {
			t.Helper()
			w := takenOf(h, name)
			if w.Code != 200 || w.Body.String() != want+"\n" || w.Header().Get("Content-Type") != "application/json" {
				t.Errorf("the snapshot %s = %d %q, want 200 and %s", name, w.Code, w.Body, want)
			}
		}
		took := func(t *testing.T, h http.Handler, name string, want int) {
			t.Helper()
			if w := takenAs(h, name); w.Code != want {
				t.Fatalf("take %s = %d %s, want %d", name, w.Code, w.Body, want)
			}
		}
		absent := func(t *testing.T, h http.Handler, name string) {
			t.Helper()
			if got := reasonOf(t, "the snapshot "+name, takenOf(h, name), 409); got != "not-taken" {
				t.Errorf("the snapshot %s is refused with %q, want not-taken", name, got)
			}
		}
		t.Run("one taken is kept as it was, and fetched by its name as often as asked", func(t *testing.T) {
			h, _ := numbered(nil)
			absent(t, h, "a")
			took(t, h, "a", 204)
			fetched(t, h, "a", `{"n":1}`)
			fetched(t, h, "a", `{"n":1}`)
			absent(t, h, "b")
		})
		t.Run("the next takes its place", func(t *testing.T) {
			h, _ := numbered(nil)
			took(t, h, "a", 204)
			took(t, h, "b", 204)
			fetched(t, h, "b", `{"n":2}`)
			absent(t, h, "a")
		})
		t.Run("one refused takes its place too, and its fetch says why as the act did", func(t *testing.T) {
			h, err := numbered(nil)
			took(t, h, "a", 204)
			*err = operator.Conflict("host-on")
			took(t, h, "b", 409)
			if got := reasonOf(t, "the fetch", takenOf(h, "b"), 409); got != "host-on" {
				t.Errorf("the fetch is refused with %q, want the act's host-on", got)
			}
			absent(t, h, "a")
			*err = operator.ErrUnavailable
			took(t, h, "c", 500)
			refusedAs(t, "the fetch of one that the node could not take", takenOf(h, "c"), 500)
		})
		t.Run("one that panicked could not be taken", func(t *testing.T) {
			h := handler(secret, operator.Backend{Snapshot: func() ([]byte, error) { panic("marked") }})
			func() {
				defer func() { _ = recover() }()
				takenAs(h, "a")
			}()
			refusedAs(t, "the fetch", takenOf(h, "a"), 500)
		})
		t.Run("of several taken side by side the last is kept", func(t *testing.T) {
			var n atomic.Int64
			h := handler(secret, operator.Backend{Snapshot: func() ([]byte, error) {
				b := fmt.Appendf(nil, `{"n":%d}`, n.Add(1))
				runtime.Gosched()
				return b, nil
			}})
			for range 50 {
				var wg sync.WaitGroup
				for range 8 {
					wg.Go(func() { takenAs(h, "a") })
				}
				wg.Wait()
				fetched(t, h, "a", fmt.Sprintf(`{"n":%d}`, n.Load()))
			}
		})
		t.Run("a name is 1 to 64 characters, and both calls give one", func(t *testing.T) {
			h, _ := numbered(nil)
			took(t, h, strings.Repeat("a", 64), 204)
			for _, name := range []string{"", strings.Repeat("a", 65)} {
				refusedAs(t, "take "+name, takenAs(h, name), 400)
				refusedAs(t, "fetch "+name, takenOf(h, name), 400)
			}
			refusedAs(t, "a take with no name", send(h, "POST", "/admin/v1/snapshot/take", `{}`), 400)
			refusedAs(t, "a fetch with no name", send(h, "GET", "/admin/v1/snapshot/taken", ""), 400)
			fetched(t, h, strings.Repeat("a", 64), `{"n":1}`)
		})
	})
}
