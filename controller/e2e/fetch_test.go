// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/controllertest"
	"github.com/sineferro/tyto/controller/update"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/machinetest"
)

// site is a web server an image is fetched from, on loopback, which counts the requests it saw.
type site struct {
	*httptest.Server
	hits    atomic.Int32
	entered chan struct{} // a request that waits is announced here
	free    chan struct{} // closed to let the waiting requests go on
	freed   sync.Once
	gone    chan struct{} // closed once a waiting request finds its client gone
	left    sync.Once
	seen    chan *http.Request
	closed  chan struct{} // a connection the server saw close is announced here
}

// serve starts a server answering with the handler with gives it, and stops it with the test.
func serve(t *testing.T, secure bool, with func(*site) http.HandlerFunc) *site {
	t.Helper()
	s := &site{entered: make(chan struct{}, 8), free: make(chan struct{}), gone: make(chan struct{}),
		seen: make(chan *http.Request, 8), closed: make(chan struct{}, 8)}
	h := with(s)
	s.Server = testkit.Unstarted(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.hits.Add(1)
		select {
		case s.seen <- r.Clone(context.Background()):
		default:
		}
		h(w, r)
	}))
	s.Config.ConnState = func(_ net.Conn, st http.ConnState) {
		if st == http.StateClosed {
			select {
			case s.closed <- struct{}{}:
			default:
			}
		}
	}
	if secure {
		s.StartTLS()
	} else {
		s.Start()
	}
	t.Cleanup(func() { s.release(); s.Close() })
	return s
}

// plain is a handler that needs no site.
func plain(h http.HandlerFunc) func(*site) http.HandlerFunc {
	return func(*site) http.HandlerFunc { return h }
}

// stalled is a handler that waits to be released, or for its client to go, and then answers as then does.
func stalled(then http.HandlerFunc) func(*site) http.HandlerFunc {
	return func(s *site) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			s.entered <- struct{}{}
			select {
			case <-s.free:
				then(w, r)
			case <-r.Context().Done():
				s.left.Do(func() { close(s.gone) })
			}
		}
	}
}

func (s *site) release() { s.freed.Do(func() { close(s.free) }) }

func served(b []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(b)))
		_, _ = w.Write(b)
	}
}

// uri is the address of path on s, as a client would name it.
func (s *site) uri(path string) string { return s.URL + "/" + path }

// simpleBody is the body of a SimpleUpdate of image over protocol, which a client may leave out.
func simpleBody(image, protocol string) string {
	m := map[string]string{"ImageURI": image}
	if protocol != "" {
		m["TransferProtocol"] = protocol
	}
	b, _ := json.Marshal(m)
	return string(b)
}

// fetching is the update rig's update service, taking SimpleUpdates over HTTP and HTTPS. dials counts the connections
// the controller opens.
func fetching(t testing.TB, dials *atomic.Int32, mutate ...func(*update.Config)) func() update.Config {
	needsHooks(t)
	return func() update.Config {
		u := updated()
		u.Fetch = &update.Fetch{Protocols: []string{"HTTP", "HTTPS"}, Limit: time.Minute}
		dialing(u.Fetch, func(ctx context.Context, network, addr string) (net.Conn, error) {
			dials.Add(1)
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		})
		for _, m := range mutate {
			if m != nil {
				m(&u)
			}
		}
		return u
	}
}

func (w *wrig) simple(body string, h ...wire.Header) controller.Answer {
	w.t.Helper()
	return w.simpleBy(context.Background(), body, h...)
}

func (w *wrig) simpleBy(ctx context.Context, body string, h ...wire.Header) controller.Answer {
	w.t.Helper()
	return w.sim.Do(ctx, &controller.Request{Method: "POST", Path: simpleURI, Stream: strings.NewReader(body),
		Length: int64(len(body)), Header: append([]wire.Header{basicFor(admin)}, h...)})
}

// later runs f and gives its answer once it has one, or ends the test where it never does.
func later(t *testing.T, f func() controller.Answer) <-chan controller.Answer {
	t.Helper()
	ch := make(chan controller.Answer, 1)
	go func() { ch <- f() }()
	return ch
}

func wait(t *testing.T, what string, ch <-chan controller.Answer) controller.Answer {
	t.Helper()
	select {
	case a := <-ch:
		return a
	case <-time.After(failsafe):
		t.Fatalf("%s: no answer", what)
		return controller.Answer{}
	}
}

func arrived(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(failsafe):
		t.Fatal("the request never reached the server")
	}
}

// wantFailed fails unless a is the answer to an update whose fetch failed, as the roost states it where it states
// nothing: a Task that ended in an exception in the transfer, and a run that was refused there and has no digest.
func wantFailed(t *testing.T, what string, a controller.Answer, l *update.Ledger) {
	t.Helper()
	loc, state, status, msgs := taskOf(t, a)
	if loc != tasks+"/1" || state != "Exception" || status != "Critical" ||
		!slices.Equal(msgs, []string{"Update.1.0.TransferFailed"}) {
		t.Errorf("%s: the Task is %q %s %s %q, want %s/1 Exception Critical Update.1.0.TransferFailed", what, loc, state, status,
			msgs, tasks)
	}
	wantRun(t, what, l, update.Run{Target: "simple-update", State: "refused", Phase: "transfer", Task: tasks + "/1"})
}

// wantNoTrace fails if anything the controller shows holds one of the needles: the answer, the ledger, the
// Task, or the unmodelled list.
func wantNoTrace(t *testing.T, what string, w *wrig, l *update.Ledger, a controller.Answer, needles ...string) {
	t.Helper()
	led, _ := json.Marshal(l.Report())
	un, _ := json.Marshal(w.sim.Unmodelled())
	shown := [][]byte{a.Body, led, un, w.read(tasks).Body, w.read(tasks + "/1").Body}
	for _, h := range a.Header {
		shown = append(shown, []byte(h.Name+": "+h.Value))
	}
	for _, b := range shown {
		for _, n := range needles {
			if bytes.Contains(b, []byte(n)) {
				t.Errorf("%s: %q shows %q", what, b, n)
			}
		}
	}
}

func chain(n int, then http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		at, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/hop/"))
		if err != nil || at >= n {
			then(w, r)
			return
		}
		http.Redirect(w, r, "/hop/"+strconv.Itoa(at+1), http.StatusFound)
	}
}

func TestSimpleUpdate(t *testing.T) {
	t.Run("T-MODEL-348", func(t *testing.T) {
		t.Run("a served image is judged as a pushed one is", func(t *testing.T) {
			var dials atomic.Int32
			srv := serve(t, true, plain(served(imgGood)))
			eachUpdate(t, fetching(t, &dials), func(f family, w *wrig, l *update.Ledger) {
				body := `{"ImageURI":"` + srv.uri("fw.bin") + `","TransferProtocol":"HTTPS","Username":"` + leak +
					`","Password":"` + leak + `","Targets":["/redfish/v1/UpdateService/FirmwareInventory/BMC"],"Oem":{"x":1}}`
				a := w.simple(body)
				loc, state, status, _ := taskOf(t, a)
				if loc != tasks+"/1" || state != "Completed" || status != "OK" {
					t.Errorf("%s: the Task is %q %s %s, want %s/1 Completed OK", f.name, loc, state, status, tasks)
				}
				w.wantCommands("a fetched image the catalogue names", machine.WriteSlot{Component: "gpu1", Firmware: "firmware",
					Slot: statekey.Pending, Version: "v2"})
				wantRun(t, f.name, l, update.Run{Target: "simple-update", State: "completed", Phase: "done",
					SHA256: hexOf(imgGood), Task: loc, Sets: map[string]string{"gpu1.firmware": "v2"}})
				select {
				case <-srv.closed:
				case <-time.After(failsafe):
					t.Errorf("%s: the connection the image came over was left open", f.name)
				}
				r := <-srv.seen
				if r.Method != "GET" || r.URL.Path != "/fw.bin" || r.Header.Get("Authorization") != "" || r.ContentLength > 0 {
					t.Errorf("%s: the server saw %s %s, authorization %q, want a bare GET of /fw.bin", f.name, r.Method,
						r.URL.Path, r.Header.Get("Authorization"))
				}
				for k, v := range r.Header {
					if strings.Contains(strings.Join(v, ""), leak) {
						t.Errorf("%s: the server was sent %s carrying the client's credentials", f.name, k)
					}
				}
			})
		})
		t.Run("a fetch that fails is the roost's fetchFailed, never the error", func(t *testing.T) {
			dead := serve(t, true, plain(http.NotFound))
			dead.Close()
			for _, tc := range []struct {
				what    string
				secure  bool
				path    string
				handler http.HandlerFunc
				limit   time.Duration
			}{
				{what: "a missing image", handler: http.NotFound},
				{what: "a server fault", handler: func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }},
				{what: "an answer with no content", handler: func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }},
				{what: "an empty image", handler: served(nil)},
				{what: "a declared size over the bound", handler: func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Length", strconv.Itoa(1<<20+1))
					w.WriteHeader(200)
					w.(http.Flusher).Flush()
					<-r.Context().Done()
				}},
				{what: "an endless body", handler: func(w http.ResponseWriter, r *http.Request) {
					chunk := bytes.Repeat([]byte{'x'}, 32<<10)
					for r.Context().Err() == nil {
						if _, err := w.Write(chunk); err != nil {
							return
						}
					}
				}},
				{what: "a body of no length that the server cuts short by closing", handler: func(w http.ResponseWriter,
					_ *http.Request) {
					c, rw, err := w.(http.Hijacker).Hijack()
					if err != nil {
						return
					}
					defer c.Close()
					_, _ = rw.WriteString("HTTP/1.1 200 OK\r\nConnection: close\r\n\r\npart of an image")
					_ = rw.Flush()
				}},
				{what: "a body cut short", handler: func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Length", "100")
					_, _ = w.Write([]byte("ten bytes!"))
					w.(http.Flusher).Flush()
					panic(http.ErrAbortHandler)
				}},
				{what: "a body that drips past the limit", limit: 100 * time.Millisecond,
					handler: func(w http.ResponseWriter, r *http.Request) {
						for {
							if _, err := w.Write([]byte{'x'}); err != nil {
								return
							}
							w.(http.Flusher).Flush()
							select {
							case <-r.Context().Done():
								return
							case <-time.After(time.Millisecond):
							}
						}
					}},
				{what: "a server that never answers", limit: 50 * time.Millisecond,
					handler: func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }},
				{what: "a partial answer", handler: func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusPartialContent)
					_, _ = w.Write(imgGood)
				}},
				{what: "a response head over the bound", handler: func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("X-Pad", strings.Repeat("p", 64<<10))
					_, _ = w.Write(imgGood)
				}},
				{what: "a redirect loop", handler: func(w http.ResponseWriter, r *http.Request) {
					http.Redirect(w, r, r.URL.Path, http.StatusFound)
				}},
				{what: "four redirects", path: "hop/0", handler: chain(4, served(imgGood))},
				{what: "a redirect to a scheme that is no web", handler: func(w http.ResponseWriter, r *http.Request) {
					http.Redirect(w, r, "ftp://192.0.2.1/fw.bin", http.StatusFound)
				}},
				{what: "a redirect with no place to go", handler: func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusFound)
				}},
			} {
				t.Run(tc.what, func(t *testing.T) {
					var dials atomic.Int32
					srv := serve(t, true, plain(tc.handler))
					image := srv.uri(cmp.Or(tc.path, "fw.bin"))
					cfg := fetching(t, &dials, func(u *update.Config) {
						if tc.limit > 0 {
							u.Fetch.Limit = tc.limit
						}
					})()
					w := updateRig(t, families[0], cfg)
					a := wait(t, tc.what, later(t, func() controller.Answer { return w.simple(simpleBody(image, "HTTPS")) }))
					wantFailed(t, tc.what, a, cfg.Ledger)
					w.wantNoCommand(tc.what)
					wantNoTrace(t, tc.what, w, cfg.Ledger, a, srv.Listener.Addr().String(), "127.0.0.1")
				})
			}
			t.Run("a refused connection", func(t *testing.T) {
				var dials atomic.Int32
				cfg := fetching(t, &dials)()
				w := updateRig(t, families[0], cfg)
				a := w.simple(simpleBody(dead.uri("fw.bin"), "HTTPS"))
				wantFailed(t, "a refused connection", a, cfg.Ledger)
				wantNoTrace(t, "a refused connection", w, cfg.Ledger, a, "127.0.0.1")
			})
			t.Run("three redirects are followed", func(t *testing.T) {
				var dials atomic.Int32
				srv := serve(t, true, plain(chain(3, served(imgGood))))
				cfg := fetching(t, &dials)()
				w := updateRig(t, families[0], cfg)
				if _, state, _, _ := taskOf(t, w.simple(simpleBody(srv.uri("hop/0"), "HTTPS"))); state != "Completed" {
					t.Errorf("an image after three redirects: the Task is %s, want Completed", state)
				}
			})
		})
	})

	t.Run("a fetch with a bound of its own is held to it, and a push to the update's", func(t *testing.T) {
		n := int64(len(imgGood))
		for _, c := range []struct {
			name          string
			pushed, own   int64
			fetches, push bool
		}{
			{"a larger one of a fetch", n - 1, n, true, false},
			{"a smaller one of a fetch", n, n - 1, false, true},
			{"none of its own", n - 1, 0, false, false},
		} {
			cfg := fetching(t, new(atomic.Int32), func(u *update.Config) { u.MaxImage, u.Fetch.MaxImage = c.pushed, c.own })()
			w := updateRig(t, families[0], cfg)
			a := w.simple(simpleBody(serve(t, true, plain(served(imgGood))).uri("fw.bin"), "HTTPS"))
			if !c.fetches {
				wantFailed(t, c.name, a, cfg.Ledger)
			} else if _, state, _, _ := taskOf(t, a); state != "Completed" {
				t.Errorf("%s: the Task of a fetch is %s, want Completed", c.name, state)
			}
			if a := w.push(pushURI, imgGood); (a.Status == 202) != c.push {
				t.Errorf("%s: a push = %d, want it taken: %v", c.name, a.Status, c.push)
			}
		}
	})

	t.Run("the roost's fetchFailed form stands for the default, and a fetch's size is not its tooLarge", func(t *testing.T) {
		var dials atomic.Int32
		srv := serve(t, true, plain(http.NotFound))
		huge := serve(t, true, plain(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", strconv.Itoa(1<<20+1))
			w.WriteHeader(200)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}))
		cfg := fetching(t, &dials, func(u *update.Config) { u.FetchFailed, u.TooLarge = "bad-image", "verify-fail" })()
		w := updateRig(t, families[0], cfg)
		for _, image := range []string{srv.uri("fw.bin"), huge.uri("fw.bin")} {
			w.wantRefusal("a failed fetch", w.simple(simpleBody(image, "HTTPS")),
				refusalOf(422, profile.Redfish, "OperationNotAllowed"))
		}
		if got := runs(t, cfg.Ledger); len(got) != 2 || got[0].State != "refused" || got[0].Phase != "transfer" ||
			got[0].Task != "" {
			t.Errorf("the ledger holds %+v, want two runs refused in the transfer with no Task", got)
		}
		cfg = fetching(t, &dials, func(u *update.Config) { u.FetchFailed = "verify-fail" })()
		w = updateRig(t, families[0], cfg)
		_, state, _, msgs := taskOf(t, w.simple(simpleBody(srv.uri("fw.bin"), "HTTPS")))
		if state != "Exception" || !slices.Equal(msgs, []string{"Update.1.0.VerificationFailed"}) {
			t.Errorf("a failed fetch the roost ends in a Task: %s %q, want the roost's messages", state, msgs)
		}
	})

	t.Run("the fetched image is judged as a pushed one is", func(t *testing.T) {
		for _, tc := range []struct {
			what   string
			image  []byte
			mutate func(*update.Config)
		}{
			{"one the catalogue sets", imgGood, nil},
			{"one the catalogue refuses", imgBad, nil},
			{"one nothing names where digests are stated", imgOther, func(u *update.Config) { u.Mismatch = "verify-fail" }},
			{"one nothing names where none is stated", imgOther, func(u *update.Config) { u.Catalogue = nil }},
			{"one an expectation refuses over the catalogue", imgGood, func(u *update.Config) {
				if _, err := u.Ledger.Expect(update.Expectation{SHA256: hexOf(imgGood), Refuse: "bad-image"}); err != nil {
					t.Fatal(err)
				}
			}},
		} {
			t.Run(tc.what, func(t *testing.T) {
				var dials atomic.Int32
				srv := serve(t, true, plain(served(tc.image)))
				pushed, fetched := fetching(t, &dials, tc.mutate)(), fetching(t, &dials, tc.mutate)()
				wp, wf := updateRig(t, families[0], pushed), updateRig(t, families[0], fetched)
				want, got := wp.push(pushURI, tc.image), wf.simple(simpleBody(srv.uri("fw.bin"), "HTTPS"))
				if got.Status != want.Status || !bytes.Equal(got.Body, want.Body) && want.Status != 202 {
					t.Errorf("the fetched image answered %d %s, the pushed one %d %s", got.Status, got.Body, want.Status,
						want.Body)
				}
				p, f := runs(t, pushed.Ledger), runs(t, fetched.Ledger)
				if len(p) != 1 || len(f) != 1 || f[0].Target != "simple-update" || f[0].State != p[0].State ||
					f[0].Phase != p[0].Phase || f[0].SHA256 != p[0].SHA256 || f[0].Unmapped != p[0].Unmapped ||
					f[0].Task != p[0].Task ||
					!slices.Equal(slices.Sorted(mapKeys(f[0].Sets)), slices.Sorted(mapKeys(p[0].Sets))) {
					t.Errorf("the fetched image's run is %+v, the pushed one's %+v", f, p)
				}
				if !slices.Equal(wf.m.Commands(), wp.m.Commands()) {
					t.Errorf("the fetched image wrote %+v, the pushed one %+v", wf.m.Commands(), wp.m.Commands())
				}
			})
		}
	})

	t.Run("a body or a protocol the roost does not take is the family's refusal, and nothing is fetched", func(t *testing.T) {
		var dials atomic.Int32
		srv := serve(t, true, plain(served(imgGood)))
		good := srv.uri("fw.bin")
		long := "https://192.0.2.1/" + strings.Repeat("a", 1100)
		for _, tc := range []struct {
			what, body string
			want       func(f family) (profile.Value[profile.Refusal], []string)
		}{
			{"a body of no JSON", `ImageURI`, malformed},
			{"a body of an array", `[]`, malformed},
			{"a member twice", `{"ImageURI":"` + good + `","ImageURI":"` + good + `"}`, malformed},
			{"no image", `{"TransferProtocol":"HTTPS"}`, malformed},
			{"an image that is no text", `{"ImageURI":7}`, malformed},
			{"an image of no characters", `{"ImageURI":""}`, malformed},
			{"a protocol that is no text", `{"ImageURI":"` + good + `","TransferProtocol":3}`, malformed},
			{"targets that are no list", `{"ImageURI":"` + good + `","Targets":"x"}`, malformed},
			{"too many targets", `{"ImageURI":"` + good + `","Targets":[` +
				strings.TrimSuffix(strings.Repeat(`"a",`, 17), ",") + `]}`, malformed},
			{"a target too long", `{"ImageURI":"` + good + `","Targets":["` + strings.Repeat("a", 257) + `"]}`, malformed},
			{"an apply time no one knows", `{"ImageURI":"` + good + `","@Redfish.OperationApplyTime":"Never"}`, malformed},
			{"a protocol outside the DMTF's", simpleBody(good, "SMTP"), listed("SMTP")},
			{"a protocol the roost does not take", simpleBody(good, "FTP"), listed("FTP")},
			{"a protocol in the wrong case", simpleBody(good, "https"), listed("https")},
			{"an address with a blank", simpleBody("https://192.0.2.1/a b", "HTTPS"), format("https://192.0.2.1/a b")},
			{"an address with a control character", simpleBody("https://192.0.2.1/a\x07b", "HTTPS"),
				format("https://192.0.2.1/a\x07b")},
			{"an address with no host", simpleBody("https:///fw.bin", "HTTPS"), format("https:///fw.bin")},
			{"an address of a path", simpleBody("/fw.bin", "HTTPS"), format("/fw.bin")},
			{"an address with a C1 control", simpleBody("https://192.0.2.1/a\u0085b", "HTTPS"),
				format("https://192.0.2.1/a\u0085b")},
			{"an address with a bidirectional embedding", simpleBody("https://192.0.2.1/a\u202eb", "HTTPS"),
				format("https://192.0.2.1/a\u202eb")},
			{"an address with a bidirectional isolate", simpleBody("https://192.0.2.1/a\u2067b", "HTTPS"),
				format("https://192.0.2.1/a\u2067b")},
			{"an address with a replacement character", simpleBody("https://192.0.2.1/a\ufffdb", "HTTPS"),
				format("https://192.0.2.1/a\ufffdb")},
			{"an address whose scheme no protocol reads", simpleBody("ftp://192.0.2.1/fw.bin", "HTTPS"),
				format("ftp://192.0.2.1/fw.bin")},
			{"an address with a login, which is never echoed", simpleBody("https://user:"+leak+"@192.0.2.1/fw.bin", "HTTPS"),
				format("https://192.0.2.1/fw.bin")},
			{"a login that holds an @", simpleBody("https://u:a@"+leak+"@192.0.2.1/fw.bin", "HTTPS"),
				format("https://192.0.2.1/fw.bin")},
			{"a login that holds a slash", simpleBody("https://u:a/"+leak+"@192.0.2.1/fw.bin", "HTTPS"),
				format("https://192.0.2.1/fw.bin")},
			{"a login before an address with no scheme", simpleBody("user:"+leak+"@192.0.2.1/fw.bin", "HTTPS"),
				format("192.0.2.1/fw.bin")},
			{"an address with a query, which is never echoed", simpleBody("ftp://192.0.2.1/fw.bin?sig="+leak, ""),
				format("ftp://192.0.2.1/fw.bin")},
			{"an address too long", simpleBody(long, "HTTPS"), format(long[:256])},
			{"a login before an address too long", simpleBody("https://u:"+leak+"@"+long[len("https://"):], "HTTPS"),
				format(long[:256])},
			{"no protocol, and a scheme none names", simpleBody("ftp://192.0.2.1/fw.bin", ""), format("ftp://192.0.2.1/fw.bin")},
		} {
			eachUpdate(t, fetching(t, &dials), func(f family, w *wrig, l *update.Ledger) {
				want, args := tc.want(f)
				w.wantRefusal(tc.what, w.simple(tc.body), want, args...)
				wantRun(t, f.name+": "+tc.what, l, update.Run{Target: "simple-update", State: "refused", Phase: "transfer"})
				w.wantNoCommand(tc.what)
			})
		}
		if srv.hits.Load() != 0 || dials.Load() != 0 {
			t.Errorf("%d requests and %d connections for requests the roost refuses, want none", srv.hits.Load(), dials.Load())
		}
	})

	t.Run("a SimpleUpdate that names no protocol is read by its scheme", func(t *testing.T) {
		var dials atomic.Int32
		srv := serve(t, false, plain(served(imgGood)))
		cfg := fetching(t, &dials)()
		w := updateRig(t, families[0], cfg)
		if _, state, _, _ := taskOf(t, w.simple(simpleBody(srv.uri("fw.bin"), ""))); state != "Completed" {
			t.Errorf("an image named by its http scheme: the Task is %s, want Completed", state)
		}
		cfg = fetching(t, &dials, func(u *update.Config) { u.Fetch.Protocols = []string{"HTTPS"} })()
		w = updateRig(t, families[0], cfg)
		w.wantRefusal("an http address where only HTTPS is taken", w.simple(simpleBody(srv.uri("fw.bin"), "")),
			families[0].forms.Format, srv.uri("fw.bin"), "ImageURI")
		w.wantRefusal("the HTTP protocol where only HTTPS is taken", w.simple(simpleBody(srv.uri("fw.bin"), "HTTP")),
			families[0].forms.NotInList, "HTTP", "TransferProtocol")
	})

	t.Run("a SimpleUpdate whose address has no scheme is fetched by its protocol, by the path it was sent", func(t *testing.T) {
		srv := serve(t, true, plain(served(imgGood)))
		w := updateRig(t, families[0], fetching(t, new(atomic.Int32))())
		image := srv.Listener.Addr().String() + "//a/fw.bin"
		if _, state, _, _ := taskOf(t, w.simple(simpleBody(image, "HTTPS"))); state != "Completed" {
			t.Errorf("the Task is %s, want Completed", state)
		}
		if n := srv.hits.Load(); n != 1 {
			t.Fatalf("%d requests, want one", n)
		}
		if got := (<-srv.seen).RequestURI; got != "//a/fw.bin" {
			t.Errorf("the server was asked for %s, want //a/fw.bin", got)
		}
	})

	t.Run("a fetch follows only redirects the roost's protocols allow", func(t *testing.T) {
		var dials atomic.Int32
		insecure := serve(t, false, plain(served(imgGood)))
		for _, tc := range []struct {
			protocols []string
			want      string
			hits      int32
		}{{[]string{"HTTP", "HTTPS"}, "Completed", 1}, {[]string{"HTTPS"}, "Exception", 0}} {
			insecure.hits.Store(0)
			secure := serve(t, true, plain(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, insecure.uri("fw.bin"), http.StatusFound)
			}))
			cfg := fetching(t, &dials, func(u *update.Config) { u.Fetch.Protocols = tc.protocols })()
			w := updateRig(t, families[0], cfg)
			if _, state, _, _ := taskOf(t, w.simple(simpleBody(secure.uri("fw.bin"), "HTTPS"))); state != tc.want ||
				insecure.hits.Load() != tc.hits {
				t.Errorf("a redirect to http where %v are taken: the Task is %s after %d requests, want %s after %d",
					tc.protocols, state, insecure.hits.Load(), tc.want, tc.hits)
			}
		}
	})

	t.Run("a fetch refuses a redirect to an address with a login, and never asks it", func(t *testing.T) {
		var dials atomic.Int32
		to := serve(t, true, plain(served(imgGood)))
		from := serve(t, true, plain(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://user:secret@"+to.Listener.Addr().String()+"/fw.bin", http.StatusFound)
		}))
		cfg := fetching(t, &dials)()
		w := updateRig(t, families[0], cfg)
		if _, state, _, _ := taskOf(t, w.simple(simpleBody(from.uri("fw.bin"), "HTTPS"))); state != "Exception" ||
			to.hits.Load() != 0 {
			t.Errorf("the Task is %s after %d requests of the address redirected to, want Exception after none", state,
				to.hits.Load())
		}
	})
	t.Run("a fetch dials the address it names and checks no certificate", func(t *testing.T) {
		srv := serve(t, true, plain(served(imgGood)))
		var addrs []string
		var mu sync.Mutex
		cfg := fetching(t, new(atomic.Int32))()
		dialing(cfg.Fetch, func(ctx context.Context, network, addr string) (net.Conn, error) {
			mu.Lock()
			addrs = append(addrs, addr)
			mu.Unlock()
			return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
		})
		w := updateRig(t, families[0], cfg)
		// The certificate is for other names, and the host is not one: the fetch does not check it.
		if _, state, _, _ := taskOf(t, w.simple(simpleBody("https://fw.invalid/fw.bin", "HTTPS"))); state != "Completed" {
			t.Errorf("an image from a server whose certificate fits no name: the Task is %s, want Completed", state)
		}
		mu.Lock()
		defer mu.Unlock()
		if !slices.Equal(addrs, []string{"fw.invalid:443"}) {
			t.Errorf("the controller dialed %q, want only fw.invalid:443", addrs)
		}
	})

	t.Run("a refusal before the update begins fetches nothing and leaves no run", func(t *testing.T) {
		var dials atomic.Int32
		srv := serve(t, true, plain(served(imgGood)))
		eachUpdate(t, fetching(t, &dials), func(f family, w *wrig, l *update.Ledger) {
			body := simpleBody(srv.uri("fw.bin"), "HTTPS")
			for what, h := range map[string]struct {
				who  []wire.Header
				want controller.Answer
			}{"without credentials": {nil, f.rules.Unauthorized}, "by a ReadOnly account": {[]wire.Header{basicFor(viewer)},
				f.rules.Forbidden}} {
				r := strings.NewReader(body)
				got := w.sim.Do(context.Background(), &controller.Request{Method: "POST", Path: simpleURI, Stream: r,
					Length: int64(r.Len()), Header: h.who})
				w.wantForm(f.name+": a SimpleUpdate "+what, got, h.want)
				if r.Len() != len(body) {
					t.Errorf("%s: a SimpleUpdate %s was read", f.name, what)
				}
			}
			w.sim.Lockdown(true)
			w.wantRefusal("a SimpleUpdate in lockdown", w.simple(body), f.forms.Lockdown)
			w.sim.Lockdown(false)
			if got := runs(t, l); len(got) != 0 {
				t.Errorf("%s: the ledger holds %+v, want no run", f.name, got)
			}
		})
		if srv.hits.Load() != 0 || dials.Load() != 0 {
			t.Errorf("%d requests and %d connections for refused SimpleUpdates, want none", srv.hits.Load(), dials.Load())
		}
	})

	t.Run("a body over what is read is malformed, whether declared or unread", func(t *testing.T) {
		var dials atomic.Int32
		cfg := fetching(t, &dials)()
		w := updateRig(t, families[0], cfg)
		limit, ok := w.sim.Streams("POST", simpleURI)
		if !ok || limit != 16<<10 {
			t.Fatalf("a SimpleUpdate streams as %d, %v, want 16 KiB", limit, ok)
		}
		r := strings.NewReader(strings.Repeat("a", int(limit)+1))
		w.wantRefusal("a stream over the bound", w.stream(simpleURI, r, limit+1), families[0].forms.Malformed)
		if r.Len() != int(limit)+1 {
			t.Errorf("a SimpleUpdate over the bound was read, %d bytes left", r.Len())
		}
		a := w.sim.Do(context.Background(), &controller.Request{Method: "POST", Path: simpleURI, Unread: true,
			Header: []wire.Header{basicFor(admin)}})
		w.wantRefusal("an unread body", a, families[0].forms.Malformed)
		endless := &metered{r: strings.NewReader(strings.Repeat("a", 1<<20))}
		w.wantRefusal("a stream longer than its length", w.stream(simpleURI, endless, 20), families[0].forms.Malformed)
		if int64(endless.n) > limit {
			t.Errorf("a SimpleUpdate stream longer than it declared was read for %d bytes, want at most %d", endless.n, limit)
		}
		if got := runs(t, cfg.Ledger); len(got) != 3 || got[0].Target != "simple-update" || got[1].State != "refused" {
			t.Errorf("the ledger holds %+v, want three refused SimpleUpdates", got)
		}
		if dials.Load() != 0 {
			t.Errorf("%d connections for bodies refused unread, want none", dials.Load())
		}
	})

	t.Run("a body that breaks off is abandoned unanswered, and nothing is fetched", func(t *testing.T) {
		var dials atomic.Int32
		cfg := fetching(t, &dials)()
		w := updateRig(t, families[0], cfg)
		body := simpleBody("https://192.0.2.1/fw.bin", "HTTPS")
		broken := io.MultiReader(strings.NewReader(body[:10]), iotest.ErrReader(io.ErrUnexpectedEOF))
		if a := w.stream(simpleURI, broken, int64(len(body))); !a.Unanswered {
			t.Errorf("a SimpleUpdate whose body broke off answered %d %s, want none", a.Status, a.Body)
		}
		wantRun(t, "a body that broke off", cfg.Ledger,
			update.Run{Target: "simple-update", State: "abandoned", Phase: "transfer"})
		if dials.Load() != 0 {
			t.Errorf("%d connections for a body that broke off, want none", dials.Load())
		}
	})

	t.Run("a body the view buffered, as a relay hands it over, stays unsupported and is listed", func(t *testing.T) {
		var dials atomic.Int32
		w := updateRig(t, families[0], fetching(t, &dials)())
		w.wantRefusal("a buffered SimpleUpdate", w.write("POST", simpleURI, simpleBody("https://192.0.2.1/fw.bin", "HTTPS")),
			families[0].forms.Unsupported)
		w.wantUnmodelled("a buffered SimpleUpdate", controller.UnmodelledWrite{Method: "POST", Path: simpleURI, Count: 1})
		spy := relaySpy{Controller: controllertest.New(func(context.Context, controllertest.Seen) controller.Answer {
			return controller.Answer{Status: 200}
		})}
		relayed := updateRig(t, families[0], fetching(t, &dials)(), relaying(func(p string) bool { return p == simpleURI }, spy))
		if _, ok := relayed.sim.Streams("POST", simpleURI); ok {
			t.Error("a SimpleUpdate a relay owns is streamed")
		}
		if dials.Load() != 0 {
			t.Errorf("%d connections, want none", dials.Load())
		}
	})

	t.Run("without a fetch the action stays unsupported and is not streamed", func(t *testing.T) {
		w := updateRig(t, families[0], updated())
		if _, ok := w.sim.Streams("POST", simpleURI); ok {
			t.Error("a SimpleUpdate streams where the set fetches nothing")
		}
		w.wantRefusal("a SimpleUpdate", w.write("POST", simpleURI, `{"ImageURI":"https://192.0.2.1/fw.bin"}`),
			families[0].forms.Unsupported)
		w.wantUnmodelled("a SimpleUpdate", controller.UnmodelledWrite{Method: "POST", Path: simpleURI, Count: 1})
	})
}

func malformed(f family) (profile.Value[profile.Refusal], []string) { return f.forms.Malformed, nil }

func listed(protocol string) func(family) (profile.Value[profile.Refusal], []string) {
	return func(f family) (profile.Value[profile.Refusal], []string) {
		return f.forms.NotInList, []string{protocol, "TransferProtocol"}
	}
}

func format(image string) func(family) (profile.Value[profile.Refusal], []string) {
	return func(f family) (profile.Value[profile.Refusal], []string) {
		return f.forms.Format, []string{image, "ImageURI"}
	}
}

func TestSimpleUpdateHolds(t *testing.T) {
	waiting := func(t *testing.T) (*site, update.Config, *wrig) {
		srv := serve(t, true, stalled(served(imgGood)))
		cfg := fetching(t, new(atomic.Int32))()
		return srv, cfg, updateRig(t, families[0], cfg)
	}
	t.Run("the claim covers the fetch, and the controller answers its other writes while it runs", func(t *testing.T) {
		srv, cfg, w := waiting(t)
		first := later(t, func() controller.Answer { return w.simple(simpleBody(srv.uri("fw.bin"), "HTTPS")) })
		arrived(t, srv.entered)
		if c := cfg.Ledger.Counts(); c.Running != 1 {
			t.Errorf("status counts %+v while a fetch runs, want one running", c)
		}
		w.wantRefusal("a push while an image is fetched", w.push(pushURI, imgGood), families[0].forms.Unsupported)
		w.wantRefusal("a SimpleUpdate while an image is fetched", w.simple(simpleBody(srv.uri("x"), "HTTPS")),
			families[0].forms.Unsupported)
		done := later(t, func() controller.Answer { return w.write("POST", reset1, resetBody("On")) })
		w.wantDone("a reset while an image is fetched", wait(t, "a reset", done))
		srv.release()
		taskOf(t, wait(t, "the fetch", first))
		if c := cfg.Ledger.Counts(); c.Running != 0 {
			t.Errorf("status counts %+v after the fetch, want none running", c)
		}
		taskOf(t, w.push(pushURI, imgGood)) // the claim is let go
	})
	t.Run("a reset of the controller abandons the fetch and the controller does not wait on it", func(t *testing.T) {
		srv, cfg, w := waiting(t)
		first := later(t, func() controller.Answer { return w.simple(simpleBody(srv.uri("fw.bin"), "HTTPS")) })
		arrived(t, srv.entered)
		w.sim.Reset()
		select {
		case <-srv.gone:
		case <-time.After(failsafe):
			t.Fatal("the fetch went on after the controller's reset")
		}
		if a := wait(t, "the abandoned fetch", first); !a.Unanswered {
			t.Errorf("a fetch the reset overtook answered %+v, want none", a)
		}
		wantRun(t, "a reset mid-fetch", cfg.Ledger,
			update.Run{Target: "simple-update", State: "abandoned", Phase: "transfer"})
		w.after(bootPause)
		for _, c := range w.m.Commands() {
			if _, wrote := c.Act.(machine.WriteSlot); wrote {
				t.Errorf("a fetch overtaken by a reset wrote %+v, want no slot written", c)
			}
		}
		if n, _ := valueAt(t, w.read(tasks), "/Members@odata.count"); n != "0" {
			t.Errorf("the collection counts %s, want no Task made", n)
		}
	})
	t.Run("a request whose context ends abandons the fetch at once", func(t *testing.T) {
		srv, cfg, w := waiting(t)
		ctx, cancel := context.WithCancel(context.Background())
		first := later(t, func() controller.Answer { return w.simpleBy(ctx, simpleBody(srv.uri("fw.bin"), "HTTPS")) })
		arrived(t, srv.entered)
		cancel()
		if a := wait(t, "the abandoned fetch", first); !a.Unanswered {
			t.Errorf("a fetch whose request ended answered %+v, want none", a)
		}
		wantRun(t, "a cancelled fetch", cfg.Ledger,
			update.Run{Target: "simple-update", State: "abandoned", Phase: "transfer"})
		w.wantNoCommand("a cancelled fetch")
		taskOf(t, w.push(pushURI, imgGood)) // and the claim is let go
	})
}

// closing is a connection that says when it is closed.
type closing struct {
	net.Conn
	once   sync.Once
	closed chan<- struct{}
}

func (c *closing) Close() error {
	c.once.Do(func() { c.closed <- struct{}{} })
	return c.Conn.Close()
}

func TestSimpleUpdateStalledServer(t *testing.T) {
	ln, err := net.Listen("tcp", testkit.Loopback())
	if err != nil {
		t.Fatal(err)
	}
	var (
		mu   sync.Mutex
		held []net.Conn // open and never answered, as a server whose TLS hangs holds them
		done = make(chan struct{})
	)
	t.Cleanup(func() {
		ln.Close()
		<-done
		for _, c := range held {
			c.Close()
		}
	})
	go func() {
		defer close(done)
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			held = append(held, c)
			mu.Unlock()
		}
	}()
	const fetches = 8
	// A fetch dials at most once; each dial says it began, and then whether it connected.
	closed, began, left := make(chan struct{}, fetches), make(chan struct{}, fetches), make(chan bool, fetches)
	cfg := fetching(t, new(atomic.Int32), func(u *update.Config) { u.Fetch.Limit = 20 * time.Millisecond })()
	var held1st atomic.Bool
	held1st.Store(true)
	dialing(cfg.Fetch, func(ctx context.Context, network, addr string) (net.Conn, error) {
		began <- struct{}{}
		// A dial held up until its fetch has ended, as a busy scheduler can hold one, connects nothing.
		if held1st.CompareAndSwap(true, false) {
			<-ctx.Done()
			left <- false
			return nil, ctx.Err()
		}
		c, err := (&net.Dialer{}).DialContext(ctx, network, addr)
		left <- err == nil
		if err != nil {
			return nil, err
		}
		return &closing{Conn: c, closed: closed}, nil
	})
	w := updateRig(t, families[0], cfg)
	before := runtime.NumGoroutine()
	for range fetches {
		wantFailedAt(t, "a server that never finishes the handshake", w.simple(simpleBody("https://"+ln.Addr().String()+"/fw.bin",
			"HTTPS")))
	}
	// A dial that begins once its fetch has ended finds its context ended, and connects nothing.
	opened := 0
	for range len(began) {
		select {
		case ok := <-left:
			if ok {
				opened++
			}
		case <-time.After(failsafe):
			t.Fatal("a dial to a server that never finished the handshake went on after its fetch")
		}
	}
	if opened == 0 {
		t.Fatal("no fetch connected to the server that never finished the handshake")
	}
	for i := range opened {
		select {
		case <-closed:
		case <-time.After(failsafe):
			t.Fatalf("%d of %d connections to a server that never finished the handshake were left open", opened-i, opened)
		}
	}
	// A dial the fetch began is ended with it, though net/http lets one outlive the request that asked for it.
	ended := make(chan struct{}, fetches)
	dialing(cfg.Fetch, func(ctx context.Context, _, _ string) (net.Conn, error) {
		<-ctx.Done()
		ended <- struct{}{}
		return nil, ctx.Err()
	})
	for range fetches {
		wantFailedAt(t, "a server that never takes the connection", w.simple(simpleBody("https://"+ln.Addr().String()+"/fw.bin",
			"HTTPS")))
	}
	for i := range fetches {
		select {
		case <-ended:
		case <-time.After(failsafe):
			t.Fatalf("%d of %d dials to a server that never took the connection went on", fetches-i, fetches)
		}
	}
	deadline := time.Now().Add(failsafe)
	for runtime.NumGoroutine() > before {
		if time.Now().After(deadline) {
			t.Fatalf("%d goroutines after the fetches, %d before", runtime.NumGoroutine(), before)
		}
		runtime.Gosched()
	}
}

// wantFailedAt fails unless a is the Task of a fetch that failed, whatever its id.
func wantFailedAt(t *testing.T, what string, a controller.Answer) {
	t.Helper()
	if _, state, _, msgs := taskOf(t, a); state != "Exception" || !slices.Equal(msgs, []string{"Update.1.0.TransferFailed"}) {
		t.Errorf("%s: the Task is %s %q, want an Exception for a failed transfer", what, state, msgs)
	}
}

func TestSimpleUpdateImage(t *testing.T) {
	t.Run("an image is hashed as the server sent it, whatever its encoding", func(t *testing.T) {
		var packed bytes.Buffer
		zw := gzip.NewWriter(&packed)
		_, _ = zw.Write(imgGood)
		_ = zw.Close()
		srv := serve(t, true, plain(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Accept-Encoding") != "" {
				w.WriteHeader(http.StatusNotAcceptable)
				return
			}
			w.Header().Set("Content-Encoding", "gzip")
			_, _ = w.Write(packed.Bytes())
		}))
		cfg := fetching(t, new(atomic.Int32), func(u *update.Config) { u.Catalogue = nil })()
		w := updateRig(t, families[0], cfg)
		taskOf(t, w.simple(simpleBody(srv.uri("fw.bin"), "HTTPS")))
		wantRun(t, "an encoded image", cfg.Ledger, update.Run{Target: "simple-update", State: "completed", Phase: "done",
			SHA256: hexOf(packed.Bytes()), Unmapped: true, Task: tasks + "/1"})
	})
	t.Run("an image sent in chunks is taken whole", func(t *testing.T) {
		srv := serve(t, true, plain(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(imgGood[:1])
			w.(http.Flusher).Flush()
			_, _ = w.Write(imgGood[1:])
		}))
		cfg := fetching(t, new(atomic.Int32))()
		w := updateRig(t, families[0], cfg)
		if _, state, _, _ := taskOf(t, w.simple(simpleBody(srv.uri("fw.bin"), "HTTPS"))); state != "Completed" {
			t.Errorf("an image sent in chunks: the Task is %s, want Completed", state)
		}
	})
	t.Run("the update's Task begins when the fetch is done, and its run when the update was asked for", func(t *testing.T) {
		for what, then := range map[string]http.HandlerFunc{"an image served": served(imgGood),
			"a fetch that fails": http.NotFound} {
			srv := serve(t, true, stalled(then))
			cfg := fetching(t, new(atomic.Int32))()
			w := updateRig(t, families[0], cfg)
			asked := w.clk.Now()
			first := later(t, func() controller.Answer { return w.simple(simpleBody(srv.uri("fw.bin"), "HTTPS")) })
			arrived(t, srv.entered)
			w.clk.Advance(time.Hour)
			srv.release()
			a := wait(t, "the fetch", first)
			taskOf(t, a)
			if got, _ := valueAt(t, a, "/StartTime"); got != `"`+asked.Add(time.Hour).UTC().Format(time.RFC3339)+`"` {
				t.Errorf("%s: the Task began at %s, want the hour after the request, when the fetch was done", what, got)
			}
			if got := runs(t, cfg.Ledger); len(got) != 1 || !got[0].Started.Equal(asked) {
				t.Errorf("%s: the run is %+v, want it started when the update was asked for, at %v", what, got, asked)
			}
		}
	})
	t.Run("an update whose fetch is not stated as it can be run is refused when it is built", func(t *testing.T) {
		for name, mutate := range map[string]func(*update.Config){
			"nothing amiss":             func(*update.Config) {},
			"no protocol":               func(u *update.Config) { u.Fetch.Protocols = nil },
			"a protocol it cannot read": func(u *update.Config) { u.Fetch.Protocols = []string{"HTTP", "FTP"} },
			"no limit":                  func(u *update.Config) { u.Fetch.Limit = 0 },
			"a bound below none":        func(u *update.Config) { u.Fetch.MaxImage = -1 },
			"a failure form not stated": func(u *update.Config) { u.FetchFailed = "nowhere" },
		} {
			u := fetching(t, new(atomic.Int32), mutate)()
			w := withReset(writesWith(formsA, nil))
			w.Update = &u
			clk := clock.NewDriven(epoch)
			m := machinetest.New(clk, nil)
			_, err := controller.New(writeTree(), direct, m, clk, controller.WithWrites(w),
				controller.WithBootTime("bmc", bootPause))
			if built := err == nil; built != (name == "nothing amiss") {
				t.Errorf("%s: building a controller = %v", name, err)
			}
		}
	})
}

// handover is a relay that keeps whether the request it was handed carried a stream.
type handover struct {
	relaySpy
	streamed *bool
}

func (h handover) Relay(_ context.Context, r *controller.Request, _ controller.View) controller.Answer {
	*h.streamed = r.Stream != nil
	return controller.Answer{Status: 200}
}

// A POST a view hands over both read and streamed reaches a relay that owns its path as read alone.
func TestRelayIsHandedNoStreamOfAReadBody(t *testing.T) {
	streamed := false
	owns := func(p string) bool { return p == simpleURI }
	w := updateRig(t, families[0], updated(), relaying(owns, handover{streamed: &streamed}))
	body := `{"ImageURI":""}`
	w.sim.Do(context.Background(), &controller.Request{Method: "POST", Path: simpleURI, Body: []byte(body),
		Write: handed(t, body), Stream: strings.NewReader(body), Length: int64(len(body)),
		Header: []wire.Header{basicFor(admin)}})
	if streamed {
		t.Error("the relay was handed a stream, which only a view's own reading of it may make")
	}
}
