// SPDX-License-Identifier: BSD-3-Clause

package operator_test

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/tyto/controller/pins"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/view/fault"
)

// rowsOf sends each body to path and says whether the node was reached, against a node that refuses nothing.
func rowsOf(t *testing.T, path string, ok, refused []string) {
	t.Helper()
	for _, body := range append(ok[:len(ok):len(ok)], refused...) {
		var called int
		w := send(handler(secret, watched(&called)), "POST", path, body)
		if slices.Contains(ok, body) {
			if w.Code >= 300 || called == 0 {
				t.Errorf("POST %s %s = %d with %d calls, want it taken", path, body, w.Code, called)
			}
			continue
		}
		refusedAs(t, "POST "+path+" "+body, w, 400)
		if called != 0 {
			t.Errorf("POST %s %s reached the node", path, body)
		}
	}
}

func TestOneOfBodies(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-093", func(t *testing.T) {
		t.Run("an OS answer is plain or delays by a delay no longer than a day", func(t *testing.T) {
			rowsOf(t, "/admin/v1/machine/os", []string{
				`{"computer":"h","response":"honours"}`, `{"computer":"h","response":"ignores"}`,
				`{"computer":"h","response":"delays","delay":"90s"}`, `{"computer":"h","response":"delays","delay":"24h"}`,
			}, []string{
				`{"computer":"h","response":"delays"}`, `{"computer":"h","response":"honours","delay":"1s"}`,
				`{"computer":"h","response":"melts"}`, `{"computer":"h"}`, `{"response":"honours"}`,
				`{"computer":"","response":"honours"}`, `{"computer":"h","response":"delays","delay":"24h0m0.000000001s"}`,
				`{"computer":"h","response":"delays","delay":"0s"}`,
				`{"computer":"h","response":"delays","delay":"-1s"}`, `{"computer":"h","response":"delays","delay":"soon"}`,
				`{"computer":"h","response":"delays","delay":""}`,
			})
		})
		t.Run("faults are cleared by an id from one, or all", func(t *testing.T) {
			rowsOf(t, "/admin/v1/protocol/faults/clear", []string{`{"id":3}`, `{"all":true}`},
				[]string{`{"all":false}`, `{}`, `{"id":3,"all":true}`, `{"id":0}`, `{"id":null}`, `{"all":null}`, `{"id":-2}`})
		})
		t.Run("a fault takes the members of its kind and no other", func(t *testing.T) {
			rowsOf(t, "/admin/v1/protocol/faults/add", []string{
				`{"kind":"latency","delay":"1s"}`, `{"kind":"status","status":503}`, `{"kind":"truncate","bytes":4}`,
				`{"kind":"hang","bytes":4}`, `{"kind":"reset"}`, `{"kind":"tls"}`, `{"kind":"expire"}`, `{"kind":"stale-etag"}`,
				`{"kind":"status","status":503,"retryAfter":"5","body":"given","given":"x"}`,
				`{"kind":"ipmi-latency","delay":"1s"}`, `{"kind":"ipmi-code","code":0}`, `{"kind":"ipmi-truncate","bytes":247}`,
				`{"kind":"ipmi-drop","netFn":0,"command":0}`, `{"kind":"ipmi-expire","netFn":62,"command":255}`,
			}, []string{
				`{"kind":"ipmi-latency"}`, `{"kind":"ipmi-code"}`, `{"kind":"ipmi-code","code":256}`,
				`{"kind":"ipmi-code","code":-1}`,
				`{"kind":"ipmi-truncate","bytes":248}`, `{"kind":"ipmi-truncate","bytes":-1}`, `{"kind":"ipmi-drop","bytes":1}`,
				`{"kind":"ipmi-drop","code":1}`, `{"kind":"ipmi-drop","netFn":7}`, `{"kind":"ipmi-drop","netFn":64}`,
				`{"kind":"ipmi-drop","command":1}`, `{"kind":"ipmi-drop","netFn":6,"command":256}`, `{"kind":"drop"}`,
				`{"kind":"ipmi-drop","path":"/a"}`, `{"kind":"ipmi-drop","method":"GET"}`, `{"kind":"reset","netFn":6}`,
				`{"kind":"ipmi-drop","netFn":null}`,
				`{"kind":"reset","delay":"1s"}`, `{"kind":"status","status":503,"delay":"1s"}`, `{"kind":"reset","status":503}`,
				`{"kind":"latency","delay":"1s","retryAfter":"5"}`, `{"kind":"latency","delay":"1s","body":"empty"}`,
				`{"kind":"latency","delay":"1s","given":"x"}`, `{"kind":"reset","bytes":1}`,
				`{"kind":"latency","delay":"1s","bytes":1}`,
				`{"kind":"status","status":503,"bytes":1}`, `{"kind":"status","status":503,"given":"x"}`,
				`{"kind":"status","status":503,"body":"given"}`, `{"kind":"status"}`, `{"kind":"latency"}`, `{"status":503}`,
				`{"kind":"melt"}`, `{"kind":"status","status":503,"body":"melt"}`,
			})
		})
		t.Run("a pin names a pointer, or a metric property and perhaps its id, and never both or neither", func(t *testing.T) {
			const to = `"controller":"bmc","path":"/r"`
			rowsOf(t, "/admin/v1/pins/set", []string{
				`{` + to + `,"pointer":"/A","value":1}`, `{` + to + `,"pointer":"","value":1}`,
				`{` + to + `,"metricProperty":"/p#/a","value":1}`,
				`{` + to + `,"metricProperty":"/p#/a","metricId":"T","value":1}`,
			}, []string{
				`{` + to + `,"pointer":"/A","metricProperty":"/p#/a","value":1}`, `{` + to + `,"value":1}`,
				`{` + to + `,"metricId":"T","value":1}`, `{` + to + `,"pointer":"/A"}`,
				`{` + to + `,"metricProperty":"","value":1}`,
			})
			rowsOf(t, "/admin/v1/pins/clear", []string{`{` + to + `,"pointer":"/A"}`, `{` + to + `,"metricProperty":"/p"}`,
				`{` + to + `,"metricProperty":"/p","metricId":"T"}`},
				[]string{`{` + to + `,"pointer":"/A","metricProperty":"/p"}`, `{` + to + `}`, `{` + to + `,"metricId":"T"}`,
					`{` + to + `,"pointer":"/A","value":1}`})
		})
	})
}

func TestFaultDefaults(t *testing.T) {
	t.Parallel()
	k := &kept{}
	h := handler(secret, operator.Backend{Faults: k})
	send(h, "POST", "/admin/v1/protocol/faults/add", `{"kind":"reset","count":0}`)
	send(h, "POST", "/admin/v1/protocol/faults/add", `{"kind":"reset","probability":0.5}`)
	if len(k.added) != 2 || k.added[0].When() != (fault.Rule{Probability: 1}) ||
		k.added[1].When() != (fault.Rule{Probability: 0.5}) {
		t.Errorf("faults added %+v, want an absent probability as 1, an explicit zero count as sent, and 0.5 as sent", k.added)
	}
}

func TestOpaqueBodies(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-092", func(t *testing.T) {
		t.Run("a snapshot is the node's bytes and a newline, and a restore gets its body whole, JSON or not", func(t *testing.T) {
			const snap = `{"a": [1,   2], "s": "<&>"}`
			a := &acting{}
			b := a.backend()
			b.Snapshot = func() ([]byte, error) { return []byte(snap), nil }
			h := handler(secret, b)
			if w := send(h, "GET", "/admin/v1/snapshot", ""); w.Code != 200 || w.Body.String() != snap+"\n" ||
				w.Header().Get("Content-Type") != "application/json" {
				t.Errorf("snapshot = %d %q %q, want the node's bytes and a newline", w.Code, w.Body.String(),
					w.Header().Get("Content-Type"))
			}
			for _, body := range []string{"not json at all", `{"a":1,"a":2}`, "\xff\xfe"} {
				a.restored = nil
				w := send(h, "POST", "/admin/v1/restore", body)
				if w.Code != 204 || len(a.restored) != 1 || string(a.restored[0]) != body {
					t.Errorf("restore of %q = %d, handed %q, want 204 and the body as sent", body, w.Code, a.restored)
				}
			}
		})
		t.Run("a second restore is not read while the first is held", func(t *testing.T) {
			var (
				mu     sync.Mutex
				events []string
				held   = make(chan struct{})
				let    = make(chan struct{})
			)
			note := func(e string) { mu.Lock(); events = append(events, e); mu.Unlock() }
			first := true
			b := operator.Backend{ReadGuard: guard, RestoreBytes: machineMax, Restore: func([]byte) error {
				mu.Lock()
				isFirst := first
				first = false
				mu.Unlock()
				if isFirst {
					note("first held")
					close(held)
					<-let
					note("first done")
					return nil
				}
				note("second handed")
				return nil
			}}
			inner := operator.Handler(bearing(secret), b)
			arrived := make(chan struct{})
			h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("X-Second") != "" {
					close(arrived)
				}
				inner.ServeHTTP(w, r)
			})
			var wg sync.WaitGroup
			wg.Go(func() { send(h, "POST", "/admin/v1/restore", `{}`) })
			<-held
			read := false
			wg.Go(func() {
				req := newReq("POST", "/admin/v1/restore", "")
				req.Header.Set("X-Second", "1")
				req.ContentLength = -1
				req.Body = io.NopCloser(readNoted(func() {
					if !read {
						read = true
						note("second read")
					}
				}))
				serve(h, req)
			})
			<-arrived
			for range 1000 {
				runtime.Gosched() // lets a second restore that took no lock reach its body
			}
			close(let)
			wg.Wait()
			if got, want := fmt.Sprint(events), "[first held first done second read second handed]"; got != want {
				t.Errorf("events %s, want %s", got, want)
			}
		})
	})
}

type readNoted func()

func (f readNoted) Read(p []byte) (int, error) {
	f()
	return copy(p, "{}"), io.EOF
}

// refusing is a fault table, and a clock, that fail every change with err.
type refusing struct {
	err error
	steered
}

func (r *refusing) Add(fault.Fault) (fault.Listed, error) { return fault.Listed{}, r.err }
func (r *refusing) List() []fault.Listed                  { return nil }
func (r *refusing) Clear(int) error                       { return r.err }
func (r *refusing) ClearAll()                             {}
func (r *refusing) Advance(time.Duration) error           { return r.err }
func (r *refusing) SetScale(float64) error                { return r.err }

// arming is a node's attestation that fails every arm and clear with err.
type arming struct{ err error }

func (a *arming) Arm(string, string) error   { return a.err }
func (a *arming) Clear(string, string) error { return a.err }
func (a *arming) Root() []byte               { return []byte("root") }

func TestAnswers(t *testing.T) {
	failing := func(err error) operator.Backend {
		r := &refusing{err: err, steered: steered{now: noon, scale: 1}}
		return operator.Backend{
			ReadGuard: guard, RestoreBytes: machineMax, Clock: r, Faults: r,
			SessionTimeout: func(time.Duration) error { return err },
			Pin:            func(pins.Pin) error { return err },
			Unpin:          func(pins.Target) error { return err },
			Controller:     func(string, operator.Call) error { return err },
			Log:            func(string, string, string) error { return err },
			ApplyFails:     func(string, string) error { return err },
			AlarmAct:       func(machine.Act) error { return err },
			Desync:         &desyncing{err: err},
			Updates:        (&updating{err: err}).backend().Updates,
			Surfaces:       &surfacing{err: err},
			Snapshot:       func() ([]byte, error) { return nil, err },
			Restore:        func([]byte) error { return err },
			RestoreCheck:   func([]byte) error { return err },
			Level:          func(string) error { return err },
			Schedule:       &planned{refuse: err},
			Attestation:    &arming{err: err},
		}
	}
	for _, c := range []struct {
		name string
		err  error
		want int
	}{
		{"a plain error", errors.New("no"), 400},
		{"a conflict", operator.ErrConflict, 409},
		{"a conflict, wrapped", fmt.Errorf("the node: %w", operator.ErrConflict), 409},
		{"a conflict, wrapped twice", fmt.Errorf("a: %w", fmt.Errorf("b: %w", operator.ErrConflict)), 409},
		{"an unavailable node", operator.ErrUnavailable, 500},
		{"an unavailable node, wrapped twice", fmt.Errorf("a: %w", fmt.Errorf("b: %w", operator.ErrUnavailable)), 500},
	} {
		h := handler(secret, failing(c.err))
		for _, r := range routes {
			if strings.Contains(r.path, "/machine") || strings.Contains(r.path, "/alarms") && r.method == "GET" ||
				r.path == graphqlAt || r.path == "/admin/v1/controller/clocks" ||
				r.path == "/admin/v1/status" || strings.HasSuffix(r.path, "requests") ||
				r.path == "/admin/v1/clock" || r.path == "/admin/v1/protocol/faults" || r.path == "/admin/v1/updates" ||
				r.path == "/admin/v1/schedule" || r.path == "/admin/v1/attestation/root" {
				continue // an act answers by its outcome, and a read has no refusal
			}
			refusedAs(t, c.name+" on "+r.path, send(h, r.method, r.path, r.body), c.want)
		}
	}
}

func TestMachineOutcomes(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		outcome machine.Outcome
		want    int
	}{{machine.Applied, 204}, {machine.Invalid, 400}, {machine.Refused, 409}, {machine.Unreachable, 409}} {
		a := &acting{outcome: c.outcome}
		w := send(handler(secret, a.backend()), "POST", "/admin/v1/machine/button", `{"computer":"host"}`)
		if c.want != 204 {
			reasonOf(t, "an act the machine answers "+string(c.outcome), w, c.want)
		} else if w.Code != c.want || w.Body.Len() != 0 {
			t.Errorf("an act the machine answers %v = %d %q, want %d and no body", c.outcome, w.Code, w.Body, c.want)
		}
	}
}
