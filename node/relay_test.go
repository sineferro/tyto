// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"context"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/belief"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/machinetest"
	"github.com/sineferro/tyto/machine/null"
)

// capturedBy is one controller's capture, by path, with no queries and a head of its own.
type capturedBy map[string]controller.Resource

func (c capturedBy) Captured(path string) (controller.Resource, bool) {
	r, ok := c[path]
	return r, ok
}

func (capturedBy) Query(string, string) (controller.Resource, bool) {
	return controller.Resource{}, false
}

func (capturedBy) Example(profile.Form) (controller.Resource, bool) {
	return controller.Resource{}, false
}

func (capturedBy) Head() []wire.Header {
	return []wire.Header{{Name: "Cache-Control", Value: "no-store"}}
}

// The owner's head, ETag and bytes pass through a relay as the capture holds them, and only the Date is the relay's,
// skew behind it; what the owner does not hold is the owner's not-found at the relay's Date.
func TestRelayDatesTheOwnersAnswers(t *testing.T) {
	t.Parallel()
	gpu := controller.Resource{Status: 200, Body: []byte(`{"Id":"GPU_1","Name":"GPU"}`), Header: []wire.Header{
		{Name: "ETag", Value: `"5e0c9a7b31"`}, {Name: "Allow", Value: "GET, PATCH"}, {Name: "X-Served-By", Value: "owner"},
		{Name: "Cache-Control", Value: "no-store"}, {Name: "Date", Value: "Mon, 01 Dec 2025 08:00:00 GMT"},
		{Name: "Content-Length", Value: "27"}}}
	clk := clock.NewDriven(time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC))
	m := null.New(clk)
	errs := profile.Errors{NotFound: profile.Value[profile.Form]{V: profile.Redfish},
		Envelope: profile.Value[profile.Envelope]{V: profile.Direct}, Code: profile.Value[string]{V: "Base.1.6.2."},
		MessageID: profile.Value[string]{V: "Base.1.6.2."}}
	owner, err := controller.New(capturedBy{"/gpu": gpu}, errs, m, clk)
	if err != nil {
		t.Fatal(err)
	}
	const skew = 4 * time.Second
	r := &relay{rc: owner, skew: skew, view: belief.Truth}
	clk.Advance(time.Minute)
	now := clk.Now()
	do := func(req *controller.Request) controller.Answer {
		return r.Relay(context.Background(), req, controller.Live(m.View()))
	}
	t.Run("the owner's head, ETag and bytes pass through, and only the Date is the relay's", func(t *testing.T) {
		got := do(&controller.Request{Method: "GET", Path: "/gpu"})
		direct := owner.Do(context.Background(), &controller.Request{Method: "GET", Path: "/gpu"})
		want := append([]wire.Header{}, gpu.Header...)
		want[4].Value = now.Add(-skew).Format(http.TimeFormat)
		if got.Status != 200 || string(got.Body) != string(gpu.Body) || !reflect.DeepEqual(got.Header, want) {
			t.Errorf("relayed = %d %v %q, want %v and the owner's bytes", got.Status, got.Header, got.Body, want)
		}
		if direct.Header[4].Value != now.Format(http.TimeFormat) {
			t.Errorf("the owner's own Date is %q, want the clock's", direct.Header[4].Value)
		}
	})
	t.Run("what the owner does not hold is the owner's not-found, at the relay's Date", func(t *testing.T) {
		got := do(&controller.Request{Method: "GET", Path: "/gpu/Absent"})
		want := []wire.Header{{Name: "Cache-Control", Value: "no-store"}, {Name: "Content-Type", Value: "application/json"},
			{Name: "Date", Value: now.Add(-skew).Format(http.TimeFormat)}}
		if got.Status != 404 || !reflect.DeepEqual(got.Header, want) {
			t.Errorf("relayed miss = %d %v, want 404 on the owner's head with the relay's Date", got.Status, got.Header)
		}
	})
}

// A relay that waits on no host is open whatever the host does, and one that waits on a host opens at its boot complete
// alone.
func TestRelayOpens(t *testing.T) {
	t.Parallel()
	const done = "Complete"
	clk := clock.NewDriven(time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC))
	off := machinetest.New(clk, map[statekey.Key]machine.Value{
		statekey.Region("host", statekey.PowerRegion): {Text: statekey.PowerOff, Validity: machine.Valid}})
	if !(&relay{}).Open(off.View()) {
		t.Error("a relay that waits on no host is shut while the host is off")
	}
	if (&relay{host: "host", ready: done}).Open(off.View()) {
		t.Error("a relay that waits on the host is open while the host is off")
	}
	on := machinetest.New(clk, map[statekey.Key]machine.Value{
		statekey.Region("host", statekey.PowerRegion):  {Text: statekey.PowerOn, Validity: machine.Valid},
		statekey.Region("host", statekey.BootProgress): {Text: done, Validity: machine.Valid}})
	if !(&relay{host: "host", ready: done}).Open(on.View()) {
		t.Error("a relay that waits on the host is shut at its boot complete")
	}
	if (&relay{host: "host", ready: done, down: true}).Open(on.View()) {
		t.Error("a relay marked down is open")
	}
}
