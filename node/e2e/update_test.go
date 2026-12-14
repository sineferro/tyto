// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/testing/machines"
	"github.com/sineferro/tyto/testing/testkit"
)

const (
	imageGood = "tyto-synthetic-image-A"
	imageBad  = "tyto-synthetic-image-B"
	imageNone = "tyto-synthetic-image-C"
	pushURI   = "/redfish/v1/UpdateService/update"
)

// pushImage sends image to the update service's push URI as a client does, as the body of a request.
func pushImage(t *testing.T, r *replay, image string) *wire.Response {
	t.Helper()
	req := r.request("POST", pushURI, r.extra)
	req.Headers = append(req.Headers, wire.Header{Name: "Content-Type", Value: "application/octet-stream"},
		wire.Header{Name: "Content-Length", Value: fmt.Sprint(len(image))})
	req.Body = strings.NewReader(image)
	return r.send(t, req)
}

// updatesOf is the ledger of the node's updates as the operator API serves it.
func updatesOf(t *testing.T, r *replay) controller.UpdateReport {
	t.Helper()
	code, b := adminGet(t, r.n, "/admin/v1/updates", adminSecret)
	var got controller.UpdateReport
	if err := json.Unmarshal(b, &got); code != 200 || err != nil {
		t.Fatalf("updates = %d %q (%v), want 200 and a report", code, b, err)
	}
	return got
}

// updateCounts is the updates member of the node's status, none where it has none.
func updateCounts(t *testing.T, r *replay) *controller.UpdateCounts {
	t.Helper()
	code, b := adminGet(t, r.n, "/admin/v1/status", adminSecret)
	var got struct{ Updates *controller.UpdateCounts }
	if err := json.Unmarshal(b, &got); code != 200 || err != nil {
		t.Fatalf("status = %d %q (%v), want 200 and a JSON body", code, b, err)
	}
	return got.Updates
}

func TestUpdateNode(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-343", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "firmware-update"}, func(t *testing.T, m *machines.M) {
			r := firstModelled(t, m)
			got := pushImage(t, r, imageGood)
			loc, _ := wire.Get(got.Headers, "Location")
			if got.Status != 202 || loc == "" {
				t.Fatalf("push of an image the images name = %d, Location %q, want 202 and a Location", got.Status, loc)
			}
			task := r.fetch(t, "GET", loc)
			var tk struct{ TaskState, TaskStatus string }
			if err := json.Unmarshal(task.Body, &tk); task.Status != 200 || err != nil || tk.TaskState != "Completed" {
				t.Errorf("the Task = %d %s (%v), want a completed one", task.Status, task.Body, err)
			}
			rep := updatesOf(t, r)
			if len(rep.Runs) != 1 || rep.Runs[0].State != controller.RunCompleted || rep.Runs[0].Task != loc ||
				rep.Runs[0].Sets["bmc.image"] != "IMG-ALPHA-STD-L2.bin" {
				t.Errorf("the ledger holds %+v, want one completed run that set the BMC image", rep.Runs)
			}
			if c := updateCounts(t, r); c != nil {
				t.Errorf("status counts %+v after a taken update, want none", c)
			}
		})
	})
	t.Run("an image the images refuse is refused in the form the set names, and status counts it", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "firmware-update"}, func(t *testing.T, m *machines.M) {
			r := firstModelled(t, m)
			if got := pushImage(t, r, imageBad); got.Status != 400 {
				t.Errorf("push of an image the images refuse = %d %.200s, want 400", got.Status, got.Body)
			}
			got := pushImage(t, r, imageNone)
			loc, _ := wire.Get(got.Headers, "Location")
			task := r.fetch(t, "GET", loc)
			if got.Status != 202 || !strings.Contains(string(task.Body), "Exception") ||
				!strings.Contains(string(task.Body), "ImageVerificationFailed") {
				t.Errorf("push of an image no digest names = %d, Task %s, want a Task that ends in an exception", got.Status,
					task.Body)
			}
			if c := updateCounts(t, r); c == nil || c.Refused != 2 {
				t.Errorf("status counts %+v, want two refused", c)
			}
		})
	})
	t.Run("an expectation wins over the images, and a node that takes no updates refuses it as a conflict", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform}, func(t *testing.T, m *machines.M) {
			r := firstModelled(t, m)
			body := fmt.Sprintf(`{"sha256":"%x","refuse":"bad-image"}`, sumOf(imageGood))
			code, _ := adminSend(t, r.n, "POST", "/admin/v1/update/expect", body)
			if !m.Has("firmware-update") {
				if code != 409 {
					t.Errorf("expect of a node that takes no update = %d, want 409", code)
				}
				return
			}
			if code != 200 {
				t.Fatalf("expect = %d, want 200", code)
			}
			if code, _ := adminSend(t, r.n, "POST", "/admin/v1/update/expect", body); code != 409 {
				t.Errorf("a second expectation of one digest = %d, want 409", code)
			}
			if got := pushImage(t, r, imageGood); got.Status != 400 {
				t.Errorf("push of an image the operator expects refused = %d, want 400", got.Status)
			}
			if code, _ := adminSend(t, r.n, "POST", "/admin/v1/update/expect/clear", `{"all":true}`); code != 204 {
				t.Fatalf("clear = %d, want 204", code)
			}
			if got := pushImage(t, r, imageGood); got.Status != 202 {
				t.Errorf("push after the clear = %d, want 202", got.Status)
			}
		})
	})
	t.Run("a reset of the controller loses its Tasks and not the node's ledger", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "firmware-update"}, func(t *testing.T, m *machines.M) {
			r := firstModelled(t, m)
			loc, _ := wire.Get(pushImage(t, r, imageGood).Headers, "Location")
			if code, _ := adminSend(t, r.n, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`); code != 204 {
				t.Fatalf("reset = %d", code)
			}
			r.clk.Advance(bootOf(t, m, "bmc"))
			if got := r.fetch(t, "GET", loc); got.Status != 404 {
				t.Errorf("the Task after the reset = %d, want 404", got.Status)
			}
			if rep := updatesOf(t, r); len(rep.Runs) != 1 {
				t.Errorf("the ledger holds %+v after the reset, want its run kept", rep.Runs)
			}
		})
	})
}

func sumOf(s string) [32]byte { return sha256.Sum256([]byte(s)) }

// running waits until the node's ledger holds an update under way.
func running(t *testing.T, r *replay) {
	t.Helper()
	for range 10000 {
		if c := updateCounts(t, r); c != nil && c.Running == 1 {
			return
		}
		runtime.Gosched()
	}
	t.Fatal("no update came to run")
}

// settled waits for no update to run.
func settled(t *testing.T, r *replay) {
	t.Helper()
	for range 10000 {
		if c := updateCounts(t, r); c == nil || c.Running == 0 {
			return
		}
		runtime.Gosched()
	}
	t.Fatal("an update went on running")
}

func TestUpdateAcrossLevels(t *testing.T) {
	update := func(t *testing.T) *replay { return levelledOf(t, machines.Named(t, "uplevels"), nil) }
	t.Run("a move abandons an upload under way rather than wait for it", func(t *testing.T) {
		r := update(t)
		c, err := tls.Dial("tcp", r.n.RedfishAddr().String(), &tls.Config{InsecureSkipVerify: true})
		testkit.Must(t, err)
		defer c.Close()
		req := r.request("POST", pushURI, r.extra)
		req.Headers = append(req.Headers, wire.Header{Name: "Content-Length", Value: "1000"})
		testkit.Must(t, wire.WriteRequestHead(c, req))
		_, err = io.WriteString(c, "0123456789") // and then nothing: a client stalled mid-image
		testkit.Must(t, err)
		running(t, r)
		began := time.Now()
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
		if took := time.Since(began); took > 5*time.Second {
			t.Errorf("the move took %v, want it not to wait on the stalled upload", took)
		}
		if rep := updatesOf(t, r); len(rep.Runs) != 1 || rep.Runs[0].State != controller.RunAbandoned {
			t.Errorf("the ledger holds %+v after the move, want the upload abandoned", rep.Runs)
		}
		if got := pushImage(t, r, imageGood); got.Status != 202 {
			t.Errorf("a push at the new level = %d, want taken", got.Status)
		}
	})
	t.Run("a scheduled move fired by a lone advance abandons an upload under way rather than wait for it", func(t *testing.T) {
		r := update(t)
		adminWant(t, r.n, 200, "POST", "/admin/v1/schedule/add", `{"after":"1m","act":"level","body":{"bundle":"b2"}}`)
		c, err := tls.Dial("tcp", r.n.RedfishAddr().String(), &tls.Config{InsecureSkipVerify: true})
		testkit.Must(t, err)
		defer c.Close()
		req := r.request("POST", pushURI, r.extra)
		req.Headers = append(req.Headers, wire.Header{Name: "Content-Length", Value: "1000"})
		testkit.Must(t, wire.WriteRequestHead(c, req))
		_, err = io.WriteString(c, "0123456789")
		testkit.Must(t, err)
		running(t, r)
		adminWant(t, r.n, 200, "POST", "/admin/v1/clock/advance", `{"by":"2m"}`)
		if rep := updatesOf(t, r); len(rep.Runs) != 1 || rep.Runs[0].State != controller.RunAbandoned {
			t.Errorf("the ledger holds %+v after the scheduled move, want the upload abandoned", rep.Runs)
		}
		if got := pushImage(t, r, imageGood); got.Status != 202 {
			t.Errorf("a push at the new level = %d, want taken", got.Status)
		}
	})
	t.Run("a Task id is never given twice, across a level that takes no updates", func(t *testing.T) {
		r := update(t)
		first, _ := wire.Get(pushImage(t, r, imageGood).Headers, "Location")
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b3"}`)
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b1"}`)
		if again, _ := wire.Get(pushImage(t, r, imageGood).Headers, "Location"); again == first || again == "" {
			t.Errorf("the Task after the moves is at %q, want a Location other than the first's %q", again, first)
		}
	})
	t.Run("expectations and moves run concurrently", func(t *testing.T) {
		r := update(t)
		stop, done := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(done)
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				body := fmt.Sprintf(`{"sha256":"%064x","refuse":"bad-image"}`, i)
				if code, _ := adminSend(t, r.n, "POST", "/admin/v1/update/expect", body); code != 200 && code != 409 {
					t.Errorf("an expect during moves = %d, want 200 or 409", code)
				}
				if code, _ := adminSend(t, r.n, "POST", "/admin/v1/update/expect/clear", `{"all":true}`); code != 204 &&
					code != 409 {
					t.Errorf("a clear during moves = %d, want 204 or 409", code)
				}
			}
		}()
		for _, b := range []string{"b3", "b1", "b2", "b3", "b1"} {
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"`+b+`"}`)
		}
		close(stop)
		nodetest.Within(t, done)
	})
	t.Run("an expectation names a refusal a set states, and a node that takes no updates clears none", func(t *testing.T) {
		r := update(t)
		expect := func(refuse string) int {
			code, _ := adminSend(t, r.n, "POST", "/admin/v1/update/expect", fmt.Sprintf(`{"sha256":"%x","refuse":"%s"}`,
				sumOf(imageNone), refuse))
			return code
		}
		if code := expect("nowhere"); code != 400 {
			t.Errorf("an expectation of a refusal no set states = %d, want 400", code)
		}
		if code := expect("bad-image"); code != 200 {
			t.Errorf("an expectation of a stated refusal = %d, want 200", code)
		}
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b3"}`)
		for _, body := range []string{`{"all":true}`, `{"id":1}`} {
			if code, _ := adminSend(t, r.n, "POST", "/admin/v1/update/expect/clear", body); code != 409 {
				t.Errorf("a clear %s at a level that takes no updates = %d, want 409", body, code)
			}
		}
	})
}

// simpleOf is the path of the update service's SimpleUpdate action, as the node's own capture names it.
func simpleOf(t *testing.T, r *replay) string {
	t.Helper()
	var svc struct {
		Actions map[string]struct{ Target string }
	}
	got := r.fetch(t, "GET", "/redfish/v1/UpdateService")
	if err := json.Unmarshal(got.Body, &svc); err != nil || svc.Actions["#UpdateService.SimpleUpdate"].Target == "" {
		t.Fatalf("the update service = %d %.200s (%v), want a SimpleUpdate action", got.Status, got.Body, err)
	}
	return svc.Actions["#UpdateService.SimpleUpdate"].Target
}

// imageServer serves image over TLS on loopback, to whatever asks.
func imageServer(t *testing.T, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := testkit.Unstarted(t, h)
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

func simpleBody(srv *httptest.Server, image string) string {
	return fmt.Sprintf(`{"ImageURI":"%s/%s","TransferProtocol":"HTTPS"}`, srv.URL, image)
}

func TestSimpleUpdateNode(t *testing.T) {
	t.Parallel()
	t.Run("a SimpleUpdate fetches its image and judges it, and a failed fetch is a failed Task", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "firmware-update"}, func(t *testing.T, m *machines.M) {
			srv := imageServer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/"+imageGood {
					http.NotFound(w, r)
					return
				}
				_, _ = io.WriteString(w, imageGood)
			})
			r := firstModelled(t, m)
			simple := simpleOf(t, r)
			got := r.fetch(t, "POST", simple, simpleBody(srv, imageGood))
			loc, _ := wire.Get(got.Headers, "Location")
			task := r.fetch(t, "GET", loc)
			if got.Status != 202 || !strings.Contains(string(task.Body), "Completed") {
				t.Fatalf("a SimpleUpdate of an image the images name = %d, Task %s, want 202 and a completed one", got.Status,
					task.Body)
			}
			got = r.fetch(t, "POST", simple, simpleBody(srv, "missing"))
			loc, _ = wire.Get(got.Headers, "Location")
			task = r.fetch(t, "GET", loc)
			if got.Status != 202 || !strings.Contains(string(task.Body), "Update.1.0.TransferFailed") ||
				strings.Contains(string(task.Body), srv.Listener.Addr().String()) {
				t.Errorf("a SimpleUpdate of an image the server lacks = %d, Task %s, want a Task that ended in a failed transfer",
					got.Status, task.Body)
			}
			rep := updatesOf(t, r)
			if len(rep.Runs) != 2 || rep.Runs[0].Target != "simple-update" || rep.Runs[0].State != controller.RunCompleted ||
				rep.Runs[0].Sets["bmc.image"] != "IMG-ALPHA-STD-L2.bin" || rep.Runs[1].State != controller.RunRefused ||
				rep.Runs[1].Phase != "transfer" {
				t.Errorf("the ledger holds %+v, want a completed SimpleUpdate and one refused in the transfer", rep.Runs)
			}
			if c := updateCounts(t, r); c == nil || c.Refused != 1 {
				t.Errorf("status counts %+v, want one refused", c)
			}
		})
	})
	t.Run("an address the controller does not read is the family's refusal", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "firmware-update"}, func(t *testing.T, m *machines.M) {
			r := firstModelled(t, m)
			for _, body := range []string{`{"ImageURI":"https://192.0.2.1/x","TransferProtocol":"FTP"}`,
				`{"ImageURI":"not an address"}`, `{}`} {
				if got := r.fetch(t, "POST", simpleOf(t, r), body); got.Status != 400 {
					t.Errorf("a SimpleUpdate of %s = %d %.200s, want 400", body, got.Status, got.Body)
				}
			}
		})
	})
}

// stalledFetch is a SimpleUpdate sent on a connection of its own to a server that holds the fetch until its client
// goes, and the server's word that it went.
func stalledFetch(t *testing.T, r *replay) (c *tls.Conn, entered, gone chan struct{}) {
	t.Helper()
	entered, gone = make(chan struct{}, 1), make(chan struct{})
	srv := imageServer(t, func(_ http.ResponseWriter, req *http.Request) {
		entered <- struct{}{}
		<-req.Context().Done()
		close(gone)
	})
	c, err := tls.Dial("tcp", r.n.RedfishAddr().String(), &tls.Config{InsecureSkipVerify: true})
	testkit.Must(t, err)
	t.Cleanup(func() { c.Close() })
	body := simpleBody(srv, "image")
	req := r.request("POST", simpleOf(t, r), r.extra, body)
	testkit.Must(t, wire.WriteRequestHead(c, req))
	_, err = io.WriteString(c, body)
	testkit.Must(t, err)
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the fetch never reached the server")
	}
	return c, entered, gone
}

func TestSimpleUpdateAcrossLevels(t *testing.T) {
	t.Parallel()
	update := func(t *testing.T) *replay { return levelledOf(t, machines.Named(t, "uplevels"), nil) }
	for what, end := range map[string]func(t *testing.T, r *replay){
		"a move": func(t *testing.T, r *replay) {
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
		},
		"a reset of the controller": func(t *testing.T, r *replay) {
			adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
		},
		"a move a lone advance fires": func(t *testing.T, r *replay) {
			adminWant(t, r.n, 200, "POST", "/admin/v1/schedule/add", `{"after":"1m","act":"level","body":{"bundle":"b2"}}`)
			adminWant(t, r.n, 200, "POST", "/admin/v1/clock/advance", `{"by":"2m"}`)
		},
		"a reset of the controller a lone advance fires": func(t *testing.T, r *replay) {
			adminWant(t, r.n, 200, "POST", "/admin/v1/schedule/add",
				`{"after":"1m","act":"controller-reset","body":{"controller":"bmc"}}`)
			adminWant(t, r.n, 200, "POST", "/admin/v1/clock/advance", `{"by":"2m"}`)
		},
	} {
		t.Run(what+" abandons a fetch under way rather than wait for it", func(t *testing.T) {
			r := update(t)
			c, _, gone := stalledFetch(t, r)
			running(t, r)
			end(t, r)
			select {
			case <-gone:
			case <-time.After(10 * time.Second):
				t.Fatal("the fetch went on after it was overtaken")
			}
			testkit.Must(t, c.SetReadDeadline(time.Now().Add(10*time.Second)))
			if b, _ := io.ReadAll(c); len(b) != 0 {
				t.Errorf("an abandoned SimpleUpdate was answered %.100q, want nothing", b)
			}
			if rep := updatesOf(t, r); len(rep.Runs) != 1 || rep.Runs[0].State != controller.RunAbandoned ||
				rep.Runs[0].Target != "simple-update" {
				t.Errorf("the ledger holds %+v, want the SimpleUpdate abandoned", rep.Runs)
			}
		})
	}
}

func TestSimpleUpdateClientGone(t *testing.T) {
	t.Parallel()
	r := levelledOf(t, machines.Named(t, "uplevels"), nil)
	entered, gone, free := make(chan struct{}, 1), make(chan struct{}), make(chan struct{})
	defer close(free)
	srv := imageServer(t, func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/stalled" {
			_, _ = io.WriteString(w, imageGood)
			return
		}
		entered <- struct{}{}
		select {
		case <-free:
			_, _ = io.WriteString(w, imageGood)
		case <-req.Context().Done():
			close(gone)
		}
	})
	c, err := tls.Dial("tcp", r.n.RedfishAddr().String(), &tls.Config{InsecureSkipVerify: true})
	testkit.Must(t, err)
	body := simpleBody(srv, "stalled")
	testkit.Must(t, wire.WriteRequestHead(c, r.request("POST", simpleOf(t, r), r.extra, body)))
	_, err = io.WriteString(c, body)
	testkit.Must(t, err)
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the fetch never reached the server")
	}
	running(t, r)
	c.Close()
	select {
	case <-gone:
	case <-time.After(10 * time.Second):
		t.Fatal("the fetch went on after its client went")
	}
	settled(t, r)
	if rep := updatesOf(t, r); len(rep.Runs) != 1 || rep.Runs[0].State != controller.RunAbandoned ||
		rep.Runs[0].Task != "" || len(rep.Runs[0].Sets) != 0 {
		t.Errorf("the ledger holds %+v, want the SimpleUpdate abandoned with no Task and no slot written", rep.Runs)
	}
	if got := r.fetch(t, "POST", simpleOf(t, r), simpleBody(srv, imageGood)); got.Status != 202 {
		t.Errorf("a SimpleUpdate once the first client went = %d %.200s, want taken", got.Status, got.Body)
	}
}
