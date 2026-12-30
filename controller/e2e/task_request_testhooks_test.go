// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/update"
)

const monitors = "/redfish/v1/TaskService/TaskMonitors"

// secretly are the headers of a request that carries a secret in each place where one can be, beside those that say nothing.
func secretly() []wire.Header {
	return hdr("Host", "bmc.invalid", "User-Agent", "client/1", "accept", "*/*", "X-Api-Key", leak, "Cookie", "s="+leak,
		"Proxy-Authorization", leak, "X-Forwarded-For", leak, "Referer", "https://x.invalid/?t="+leak, "Connection", leak+"@x")
}

var shownHeaders = []any{"Host: bmc.invalid", "User-Agent: client/1", "accept: */*"}

// asking is u whose tasks show their requests and monitors.
func asking(u update.Config) update.Config {
	u.Payload, u.Monitors = platform.PayloadShown, update.Monitors{Before: monitors + "/"}
	return u
}

// wantRequest checks what the answer a, which holds a Task, says of its request, and that nothing of it is a secret.
func wantRequest(t *testing.T, what string, a string, want map[string]any) {
	t.Helper()
	var got struct {
		HidePayload *bool
		Payload     map[string]any
	}
	if err := json.Unmarshal([]byte(a), &got); err != nil {
		t.Fatalf("%s: %q: %v", what, a, err)
	}
	if got.HidePayload == nil || *got.HidePayload || !reflect.DeepEqual(got.Payload, want) {
		t.Errorf("%s shows the request as %v, want %v and HidePayload false", what, got.Payload, want)
	}
	if strings.Contains(a, leak) {
		t.Errorf("%s holds a secret of the request: %s", what, a)
	}
}

func TestTaskShowsItsRequest(t *testing.T) {
	srv, dead := serve(t, true, plain(served(imgGood))), serve(t, true, plain(served(imgGood)))
	dead.Close()
	queries := controller.WithQueries(controller.Reads{From: reader{}, Queries: qServed(2), Bounds: qbound, Bounded: func() {}})
	asJSON := []byte(`{"Password":"` + leak + `"}`)
	push := map[string]any{"HttpOperation": "POST", "TargetUri": pushURI, "HttpHeaders": shownHeaders}
	simple := func(body string) map[string]any {
		return map[string]any{"HttpOperation": "POST", "TargetUri": simpleURI, "HttpHeaders": shownHeaders, "JsonBody": body}
	}
	params := `","TransferProtocol":"HTTPS","Targets":["/redfish/v1/X","u:` + leak + `@x"],"@Redfish.OperationApplyTime":` +
		`"Immediate","Username":"` + leak + `","Password":"` + leak + `","Oem":{"Token":"` + leak + `"}}`
	shown := `","TransferProtocol":"HTTPS","Targets":["/redfish/v1/X"],"@Redfish.OperationApplyTime":"Immediate"}`
	for _, c := range []struct {
		name string
		cfg  func(*update.Config)
		send func(*wrig) controller.Answer
		want map[string]any
	}{
		{"a push", func(u *update.Config) {
			u.Catalogue[sumOf(asJSON)] = u.Catalogue[sumOf(imgGood)]
		}, func(w *wrig) controller.Answer {
			return w.sim.Do(t.Context(), &controller.Request{Method: "POST", Path: pushURI, RawQuery: "t=" + leak,
				Body: asJSON, Header: append(secretly(), basicFor(admin))})
		}, push},
		{"a push refused before its image is read", func(u *update.Config) {
			u.TooLarge, u.MaxImage = "verify-fail", 1
		}, func(w *wrig) controller.Answer { return w.push(pushURI, imgGood, secretly()...) }, push},
		{"a push with no header to show", nil, func(w *wrig) controller.Answer { return w.push(pushURI, imgGood) },
			map[string]any{"HttpOperation": "POST", "TargetUri": pushURI, "HttpHeaders": []any{}}},
		{"a SimpleUpdate", nil, func(w *wrig) controller.Answer {
			return w.simple(`{"ImageURI":"`+srv.uri("fw.bin?sig="+leak+"#"+leak)+params, secretly()...)
		}, simple(`{"ImageURI":"` + srv.uri("fw.bin") + shown)},
		{"a SimpleUpdate of an address that a login may be in", nil, func(w *wrig) controller.Answer {
			return w.simple(`{"ImageURI":"`+srv.uri("u:"+leak+"@x/fw.bin")+params, secretly()...)
		}, simple(`{` + shown[2:])},
		{"a SimpleUpdate that fails", nil, func(w *wrig) controller.Answer {
			return w.simple(simpleBody(dead.uri("fw.bin#"+leak), ""), secretly()...)
		}, simple(simpleBody(dead.uri("fw.bin"), ""))},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := asking(fetching(t, new(atomic.Int32))())
			if c.cfg != nil {
				c.cfg(&cfg)
			}
			w := updateRig(t, families[0], cfg, queries)
			a := c.send(w)
			loc, _, _, _ := taskOf(t, a)
			wantRequest(t, "the answer", string(a.Body), c.want)
			member := w.asViewer(loc, "")
			wantRequest(t, "the Task", member.body, c.want)
			if got := w.asViewer(tasks, qLevels1); !strings.Contains(got.body, `"Members":[`+member.body+`]`) {
				t.Errorf("the Tasks expanded = %s, want them to hold %s", got.body, member.body)
			}
		})
	}
}

// A service that says nothing of the requests, or hides them, shows none of one.
func TestTaskHidesItsRequest(t *testing.T) {
	for payload, want := range map[string]string{"": "", platform.PayloadHidden: "true"} {
		cfg := updated()
		cfg.Payload = payload
		w := updateRig(t, families[0], cfg)
		a := w.push(pushURI, imgGood, secretly()...)
		loc, _, _, _ := taskOf(t, a)
		for _, a := range []controller.Answer{a, w.read(loc)} {
			hides, _ := valueAt(t, a, "/HidePayload")
			if hides != want || strings.Contains(string(a.Body), `"Payload"`) || strings.Contains(string(a.Body), "TaskMonitor") {
				t.Errorf("payload %q: the Task is %s, want HidePayload %q, and no Payload nor monitor", payload, a.Body, want)
			}
		}
	}
}

// The request of a Task that runs is shown from the answer to its end, on the next controller too.
func TestRunningTaskShowsItsRequest(t *testing.T) {
	want := map[string]any{"HttpOperation": "POST", "TargetUri": pushURI, "HttpHeaders": shownHeaders}
	for name, image := range map[string][]byte{"taken": imgGood, "refused as it verifies": imgBad} {
		t.Run(name, func(t *testing.T) {
			cfg := asking(phased())
			cfg.Refusals["bad-image"] = cfg.Refusals["verify-fail"]
			f := flashRigOf(t, cfg)
			a := f.push(pushURI, image, secretly()...)
			loc, state, _, _ := taskOf(t, a)
			if state != "Running" {
				t.Fatalf("the Task is %s, want it running", state)
			}
			wantRequest(t, "the answer", string(a.Body), want)
			f.after(verifyFor)
			wantRequest(t, "the Task after its verify", string(f.read(loc).Body), want)
			to := f.successor(t, cfg)
			to.sim.Continue(f.sim)
			wantRequest(t, "the Task on the next controller", string(to.read(loc).Body), want)
			hiding := cfg
			hiding.Payload = platform.PayloadHidden
			last := f.successor(t, hiding)
			last.sim.Continue(to.sim)
			if got, _ := valueAt(t, last.read(loc), "/Payload"); got != "" {
				t.Errorf("a controller that hides the request shows %s", got)
			}
		})
	}
	t.Run("fetched after the answer", func(t *testing.T) {
		srv := serve(t, true, stalled(served(imgGood)))
		f := flashRigOf(t, asking(afterwards(t)))
		body := simpleBody(srv.uri("fw.bin"), "HTTPS")
		want := map[string]any{"HttpOperation": "POST", "TargetUri": simpleURI, "HttpHeaders": shownHeaders, "JsonBody": body}
		a := f.simple(body, secretly()...)
		loc, _, _, _ := taskOf(t, a)
		wantRequest(t, "the answer", string(a.Body), want)
		wantRequest(t, "the Task", string(f.read(loc).Body), want)
		arrived(t, srv.entered)
	})
}

// A monitor answers 202 with its Task while that runs, and then what the update came to.
func TestTaskMonitor(t *testing.T) {
	monitor := func(w *wrig, p string) controller.Answer { return w.do("GET", p, "", basicFor(admin)) }
	cfg := asking(phased())
	cfg.Phases.TaskAtApply = true
	f := flashRigOf(t, cfg)
	loc, _, _, _ := taskOf(t, f.push(pushURI, imgGood))
	at, _ := valueAt(t, f.read(loc), "/TaskMonitor")
	at = strings.Trim(at, `"`)
	if at != monitors+"/1" {
		t.Fatalf("the Task's monitor is at %s, want %s/1", at, monitors)
	}
	for _, p := range []string{at, at + "/"} {
		if got := monitor(f.wrig, p); got.Status != 202 || string(got.Body) != string(f.read(loc).Body) {
			t.Errorf("GET %s while the Task runs = %d %s, want 202 with the Task", p, got.Status, got.Body)
		}
	}
	f.after(verifyFor)
	f.applyDone("v2")
	f.settles(t, update.RunRunning, update.PhaseActivate)
	f.wantDone("the monitor of a Task that completed", monitor(f.wrig, at))

	cfg = asking(updated())
	cfg.TooLarge, cfg.MaxImage = "verify-fail", 1
	forms := withReset(writesWith(formsA, nil))
	forms.Update = &cfg
	tree := writeTree()
	tree[monitors+"/2"] = allowing("GET", `{"of":"a Task captured"}`)
	w := writeRigOn(t, families[0], tree, controller.WithWrites(forms))
	taskOf(t, w.push(pushURI, imgGood))
	w.wantRefusal("the monitor of a Task that failed", monitor(w, at), refusalOf(500, profile.Redfish, "GeneralError"))
	for _, p := range []string{monitors + "/2", monitors + "/1/x", monitors} {
		if got := monitor(w, p); got.Status != 404 {
			t.Errorf("GET %s = %d %s, want 404", p, got.Status, got.Body)
		}
	}
	if got := w.do("GET", at, "", wire.Header{}); got.Status != 401 {
		t.Errorf("the monitor without credentials = %d, want 401", got.Status)
	}
}

// A monitor may be below its own Task.
func TestTaskMonitorBelowItsTask(t *testing.T) {
	monitor := func(w *wrig, p string) controller.Answer { return w.do("GET", p, "", basicFor(admin)) }
	cfg := asking(phased())
	cfg.Monitors = update.Monitors{Before: tasks + "/", After: "/Monitor"}
	f := flashRigOf(t, cfg)
	loc, _, _, _ := taskOf(t, f.push(pushURI, imgGood))
	if at, _ := valueAt(t, f.read(loc), "/TaskMonitor"); at != `"`+loc+`/Monitor"` {
		t.Errorf("the monitor below its Task is at %s, want %s/Monitor", at, loc)
	}
	if got := monitor(f.wrig, loc+"/Monitor"); got.Status != 202 || string(got.Body) != string(f.read(loc).Body) {
		t.Errorf("the monitor below its Task = %d %s, want 202 with the Task", got.Status, got.Body)
	}
	for _, p := range []string{tasks + "/9/Monitor", loc + "/x/Monitor", loc + "/Monitor/x"} {
		if got := monitor(f.wrig, p); got.Status != 404 {
			t.Errorf("GET %s = %d %s, want 404", p, got.Status, got.Body)
		}
	}
}
