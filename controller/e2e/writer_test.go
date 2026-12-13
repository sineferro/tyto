// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/internal/wire"
)

func TestSingleWriter(t *testing.T) {
	t.Run("concurrent requests, log reads, overrides and clock steps keep the table exact", func(t *testing.T) {
		rules := rulesB
		rules.Cap = 8
		r := rigged(t, rules, treeWith(3600), "seed-writer")
		const clients, rounds = 16, 40
		var (
			mu       sync.Mutex
			created  int
			tokens   = map[string]bool{}
			statuses []int
			wg       sync.WaitGroup
			stop     = make(chan struct{})
			side     sync.WaitGroup
			sideRuns atomic.Int64
		)
		// Beside the clients: log reads, timeout overrides that never shorten a session's life below the run, and clock
		// steps far inside it.
		side.Go(func() {
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				_ = r.sim.Log()
				if err := r.sim.SetTimeout(time.Duration(3600+i%2) * time.Second); err != nil {
					t.Errorf("SetTimeout = %v", err)
					return
				}
				if i%50 == 0 {
					r.clk.Advance(time.Second)
				}
				sideRuns.Add(1)
			}
		})
		for c := range clients {
			wg.Go(func() {
				for i := range rounds {
					a := r.do("POST", sessionsPath, loginBody(admin))
					seen := []int{a.Status}
					tok, loc := valueOf(a, "X-Auth-Token"), valueOf(a, "Location")
					if a.Status == 201 {
						read := r.do("GET", systemsPath, "", bearing(tok))
						list := r.do("GET", sessionsPath, "", bearing(tok))
						seen = append(seen, read.Status, list.Status)
						var n struct {
							Count int `json:"Members@odata.count"`
						}
						if err := json.Unmarshal(list.Body, &n); err != nil || n.Count > rules.Cap || n.Count < 1 {
							t.Errorf("client %d round %d: the collection counts %d (%v), want 1 to %d", c, i, n.Count, err,
								rules.Cap)
						}
						seen = append(seen, r.do("DELETE", loc, "", bearing(tok)).Status)
					}
					mu.Lock()
					statuses = append(statuses, seen...)
					switch {
					case a.Status == 201 && tokens[tok]:
						t.Errorf("token %q was issued twice", tok)
					case a.Status == 201:
						tokens[tok] = true
						created++
						if !twoXX(seen[3]) {
							t.Errorf("a logout = %d, want 2xx", seen[3])
						}
					case !isForm(a, rules.Refused):
						t.Errorf("a create = %d %q, want 201 or the refusal form", a.Status, a.Body)
					}
					mu.Unlock()
				}
			})
		}
		wg.Wait()
		close(stop)
		side.Wait()
		if _, count := r.listed(basicFor(admin)); count != 0 {
			t.Errorf("the table lists %d sessions after every session logged out, want 0", count)
		}
		if created < rules.Cap || sideRuns.Load() == 0 {
			t.Errorf("only %d creates succeeded and %d side steps ran, want at least the cap and some", created,
				sideRuns.Load())
		}
		log := r.sim.Log()
		if len(log) == 0 {
			t.Fatal("the log is empty")
		}
		var logged []int
		for _, e := range log[:len(log)-1] { // the last is the collection read above
			logged = append(logged, e.Status)
		}
		sort.Ints(logged)
		sort.Ints(statuses)
		if fmt.Sprint(logged) != fmt.Sprint(statuses) {
			t.Errorf("the log holds %d answers, the clients saw %d; want the same answers", len(logged), len(statuses))
		}
	})
}

func TestRequestLog(t *testing.T) {
	t.Run("each request is logged in order with its method, path, query, credential, status and time", func(t *testing.T) {
		r := rigged(t, rulesA, treeWith(420), "seed-log")
		type step struct {
			method, path, query, body string
			h                         []wire.Header
			auth                      string
		}
		tok, loc := r.login(admin)
		steps := []step{
			{"GET", "/redfish/v1", "", "", nil, "none"},
			{"GET", systemsPath, "$top=1&only", "", []wire.Header{basicFor(admin)}, "basic"},
			{"GET", systemsPath, "", "", []wire.Header{bearing(tok)}, "token"},
			{"GET", systemsPath, "", "", []wire.Header{bearing("guess")}, "token"},
			{"GET", systemsPath, "", "", []wire.Header{wireAuth("Bearer " + tok)}, "other"},
			{"GET", systemsPath, "", "", []wire.Header{wireAuth("Digest " + b64("x:y"))}, "other"},
			{"GET", systemsPath, "", "", []wire.Header{wireAuth("bASIC " + b64("x:y"))}, "basic"},
			{"GET", systemsPath, "", "", []wire.Header{wireAuth("Basic")}, "basic"},
			{"GET", systemsPath, "", "", []wire.Header{wireAuth("Negotiate")}, "other"},
			{"PATCH", systemsPath, "", `{"x":1}`, []wire.Header{bearing(tok)}, "token"},
			{"POST", sessionsPath, "", loginBody(viewer), nil, "none"},
			{"DELETE", loc, "", "", []wire.Header{bearing(tok)}, "token"},
		}
		var want []controller.LogEntry
		for i, s := range steps {
			r.clk.Advance(time.Duration(i+1) * time.Second)
			at := r.clk.Now()
			a := r.sim.Do(t.Context(), &controller.Request{Method: s.method, Path: s.path, RawQuery: s.query,
				Header: s.h, Body: []byte(s.body)})
			want = append(want, controller.LogEntry{Method: s.method, Path: s.path, RawQuery: s.query, Auth: s.auth,
				Status: a.Status, At: at, Done: at})
		}
		got := r.sim.Log()
		if len(got) != len(want)+1 {
			t.Fatalf("the log holds %d entries, want %d", len(got), len(want)+1)
		}
		if first := got[0]; first.Method != "POST" || first.Path != sessionsPath || first.Status != 201 ||
			!first.At.Equal(epoch) {
			t.Errorf("the first entry is %+v, want the 201 create at the epoch", first)
		}
		for i, w := range want {
			if g := got[i+1]; !sameEntry(g, w) {
				t.Errorf("entry %d is %+v, want %+v", i+1, g, w)
			}
		}
		text := fmt.Sprintf("%+v", got)
		for _, secret := range []string{tok, admin.Password, viewer.Password, b64(admin.UserName + ":" + admin.Password)} {
			if strings.Contains(text, secret) {
				t.Errorf("the log holds a credential")
			}
		}
	})
}

func sameEntry(a, b controller.LogEntry) bool {
	return a.Method == b.Method && a.Path == b.Path && a.RawQuery == b.RawQuery && a.Auth == b.Auth &&
		a.Status == b.Status && a.At.Equal(b.At) && a.Done.Equal(b.Done)
}
