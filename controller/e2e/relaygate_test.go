// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/machinetest"
	"github.com/sineferro/tyto/platform/profile"
)

// bootGated is a relay to owner that is open while host is on at its boot complete, as a node's is: the controller
// behind it stays up on standby power, but the way to it needs the host's firmware.
type bootGated struct {
	owner    *controller.Sim
	host     string
	complete string
}

func (g bootGated) Open(snap machine.Instant) bool {
	return machine.BootComplete(snap, g.host, g.complete)
}

func (g bootGated) Relay(ctx context.Context, r *controller.Request, snap machine.Instant) controller.Answer {
	return g.owner.Answer(ctx, r, snap)
}

func (g bootGated) Failure(path string, status int, _ machine.Instant) controller.Answer {
	return g.owner.Failure(path, status)
}

func (bootGated) NotReady() []byte { return nil }

func (bootGated) Queries() profile.Queries { return profile.Queries{} }

func (bootGated) Owner() *controller.Sim { return nil }

// owned is a controller's capture of the paths it answers.
type owned map[string]controller.Resource

func (o owned) Captured(path string) (controller.Resource, bool) {
	r, ok := o[path]
	return r, ok
}

func (owned) Query(string, string) (controller.Resource, bool) { return controller.Resource{}, false }

func (owned) Example(profile.Form) (controller.Resource, bool) { return controller.Resource{}, false }

func (owned) Head() []wire.Header { return []wire.Header{{Name: "Pragma", Value: "no-cache"}} }

// counted is a controller's capture that counts how often it is read.
type counted struct {
	owned
	reads *atomic.Int32
}

func (c counted) Captured(path string) (controller.Resource, bool) {
	c.reads.Add(1)
	return c.owned.Captured(path)
}

const (
	booting  = "PrimaryProcessorInitializationStarted"
	complete = "SystemHardwareInitializationComplete"
)

var (
	hostPower = machine.Region("host", machine.PowerRegion)
	hostBoot  = machine.Region("host", machine.BootProgress)
)

func hostAt(power, boot string) []machine.Change {
	return []machine.Change{{Key: hostPower, Value: machine.Value{Text: power, Validity: machine.Valid}},
		{Key: hostBoot, Value: machine.Value{Text: boot, Validity: machine.Valid}}}
}

var (
	relayErrs = profile.Errors{NotFound: profile.Value[profile.Form]{V: profile.Redfish},
		Envelope: profile.Value[profile.Envelope]{V: profile.Direct}, Code: profile.Value[string]{V: "Base.1.6.2."},
		MessageID: profile.Value[string]{V: "Base.1.6.2."}}
	bmcErrs = profile.Errors{NotFound: profile.Value[profile.Form]{V: profile.Empty},
		Envelope: profile.Value[profile.Envelope]{V: profile.Wrapped}, Code: profile.Value[string]{V: "Base.1.4.0."},
		MessageID: profile.Value[string]{V: "Base.1.4."}}
)

// bmcOwn is the relaying controller's capture: its service root and its head.
type bmcOwn struct{ head []wire.Header }

func (bmcOwn) Captured(path string) (controller.Resource, bool) {
	if path == "/redfish/v1" {
		return controller.Resource{Status: 200, Body: []byte("{}")}, true
	}
	return controller.Resource{}, false
}

func (bmcOwn) Query(string, string) (controller.Resource, bool) { return controller.Resource{}, false }

func (bmcOwn) Example(profile.Form) (controller.Resource, bool) { return controller.Resource{}, false }

func (b bmcOwn) Head() []wire.Header { return b.head }

// built is the controller New returns, failing the test on its error.
func built(t *testing.T, src controller.Recorded, errs profile.Errors, m machine.Machine, clk clock.Clock,
	opts ...controller.Option) *controller.Sim {
	t.Helper()
	s, err := controller.New(src, errs, m, clk, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// The relay to a controller on standby power is gated by the host: shut while the host is off and through POST,
// open at boot complete. The controller behind it answers all the while. Tested against a scripted machine.
func TestHostGate(t *testing.T) {
	t.Run("T-MODEL-061", func(t *testing.T) {
		out, err := exec.Command("go", "list", "-deps", "-test", "github.com/sineferro/tyto/controller/...").Output()
		if err != nil {
			t.Fatal(err)
		}
		const module = "github.com/sineferro/tyto/"
		deps := strings.Fields(string(out))
		if !slices.Contains(deps, module+"machine/machinetest") {
			t.Fatalf("the controller's tests do not use the scripted machine: %v", deps)
		}
		for _, d := range deps {
			// The answerer holds the record type the fixtures and the roost hand over, and imports nothing above it.
			if d == module+"ingest/answerer" {
				continue
			}
			for _, layer := range []string{"view", "operator", "node", "host", "ingest"} {
				if rest, ok := strings.CutPrefix(d, module+layer); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
					t.Errorf("the controller's tests pull in %s", d)
				}
			}
		}

		clk := clock.NewDriven(epoch)
		m := machinetest.New(clk, map[machine.Key]machine.Value{
			hostPower: {Text: machine.PowerOff, Validity: machine.Valid},
			hostBoot:  {Text: machine.BootNone, Validity: machine.Valid}})
		reads := &atomic.Int32{}
		gpu := controller.Resource{Status: 200, Body: []byte(`{"Id":"GPU_1"}`), Header: []wire.Header{{Name: "ETag",
			Value: `"0A1B2C3D"`}, {Name: "Date", Value: "x"}}}
		relayCtl := built(t, counted{owned{"/redfish/v1/Relayed/gpu": gpu}, reads}, relayErrs, m, clk)
		bmcHead := []wire.Header{{Name: "Cache-Control", Value: "private"},
			{Name: "Content-Type", Value: "application/json; charset=UTF-8"}}
		bmc := built(t, bmcOwn{head: bmcHead}, bmcErrs, m, clk, controller.WithRelays(func(p string) controller.Relayer {
			if !strings.HasPrefix(p, "/redfish/v1/Relayed") {
				return nil
			}
			return bootGated{owner: relayCtl, host: "host", complete: complete}
		}))
		ask := func(c *controller.Sim, method string) controller.Answer {
			return c.Do(context.Background(), &controller.Request{Method: method, Path: "/redfish/v1/Relayed/gpu"})
		}
		shut := func(why string) {
			t.Helper()
			before := reads.Load()
			for _, method := range []string{"GET", "PATCH"} {
				got := ask(bmc, method)
				want := append(slices.Clone(bmcHead), wire.Header{Name: "Date",
					Value: m.View().Now().Format(http.TimeFormat)})
				var body struct {
					Error struct{ Code string } `json:"error"`
				}
				if got.Status != http.StatusServiceUnavailable || !reflect.DeepEqual(got.Header, want) ||
					json.Unmarshal(got.Body, &body) != nil || body.Error.Code != "Base.1.4.0.GeneralError" {
					t.Errorf("%s: %s through the relay = %d %v %s, want 503 on the BMC's own head and error", why,
						method, got.Status, got.Header, got.Body)
				}
			}
			if reads.Load() != before {
				t.Errorf("%s: the shut relay reached the controller behind it", why)
			}
			if got := ask(relayCtl, "GET"); got.Status != 200 || string(got.Body) != string(gpu.Body) {
				t.Errorf("%s: the controller on standby answers %d %s, want its own 200", why, got.Status, got.Body)
			}
		}
		open := func(why string) {
			t.Helper()
			before := reads.Load()
			if got := ask(bmc, "GET"); got.Status != 200 || string(got.Body) != string(gpu.Body) || reads.Load() == before {
				t.Errorf("%s: through the relay = %d %s, want the relayed 200", why, got.Status, got.Body)
			}
		}
		shut("host off")
		clk.Advance(time.Second)
		m.Publish(machine.Command{}, hostAt(machine.PoweringOn, machine.BootNone)...)
		shut("powering on")
		m.Publish(machine.Command{}, hostAt(machine.PowerOn, booting)...)
		shut("through POST")
		clk.Advance(time.Second)
		m.Publish(machine.Command{}, hostAt(machine.PowerOn, complete)...)
		open("at boot complete")
		m.Publish(machine.Command{}, hostAt(machine.PoweringOff, complete)...)
		shut("powering off")
		m.Publish(machine.Command{}, hostAt(machine.PowerOff, machine.BootNone)...)
		shut("off again")
		if got := bmc.Do(context.Background(), &controller.Request{Method: "GET", Path: "/redfish/v1"}); got.Status != 200 {
			t.Errorf("the BMC's own resource with the host off = %d, want 200", got.Status)
		}
	})
}
