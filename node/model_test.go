// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/testing/fixtures"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/node/nodetest"
)

// shape is v with each letter and digit as one class, so two values of one format read alike.
func shape(v string) string {
	return strings.Map(func(c rune) rune {
		if c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' {
			return 'x'
		}
		return c
	}, v)
}

func TestModelReplicas(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-051", func(t *testing.T) {
		machines.Sample(t, []string{machines.Platform}, func(t *testing.T, m *machines.M) {
			cfg := identified(t, m)
			var ids [2]map[string]string
			nodes := replicasOf(t, cfg, "lab")
			for i, r := range nodes {
				ids[i] = identityOf(t, m, r)
			}
			was := identityOf(t, m, modelServed(t, cfg))
			if was[m.System()+"#/SerialNumber"] != `"`+plantedSystemSerial+`"` || len(was) < 3 {
				t.Fatalf("the captured identity %v, want the planted serial among at least three classes", was)
			}
			for k, v := range was {
				a, b := ids[0][k], ids[1][k]
				if strings.HasSuffix(k, "#/Model") {
					if a != v || b != v {
						t.Errorf("%s: %s and %s, want the captured %s on each", k, a, b, v)
					}
					continue
				}
				if a == b || a == v || b == v || shape(a) != shape(v) || shape(b) != shape(v) {
					t.Errorf("%s: replicas %s and %s, captured %s; want each its own, in the captured format", k, a, b, v)
				}
			}
			// A bound place shows the replica's own value: the one its captured bodies hold in place of the capture's.
			for i, r := range nodes {
				res, _ := r.n.tree.Store().Resource(m.System())
				if own := strings.Trim(ids[i][m.System()+"#/SerialNumber"], `"`); !strings.Contains(string(res.Body), own) {
					t.Errorf("replica %d serves the serial %s, which its bodies do not hold", i+1, own)
				}
			}
		})
	})
}

// Replicas share what their platform and capture say, and neither an identity nor an act on one is another's.
func TestReplicasApart(t *testing.T) {
	t.Parallel()
	machines.Each(t, []string{machines.Platform, "relay"}, func(t *testing.T, m *machines.M) {
		part, serialAt := machines.Replaceable(t, m.PlatformAt(t, m.Bundles(t)[0]))
		nodes := replicasOf(t, identified(t, m), "lab")
		one, other := nodes[0], nodes[1]
		for i, r := range nodes {
			d, err := generate.Derive(inputsOf(r.n.res, r.n.tree))
			if err != nil {
				t.Fatal(err)
			}
			if mo := r.n.model; !maps.Equal(mo.b.State, d.Binding.State) || !slices.Equal(mo.b.Entries(), d.Binding.Entries()) {
				t.Errorf("replica %d does not start as its own bodies say", i+1)
			}
		}
		was, others := identityOf(t, m, one), identityOf(t, m, other)
		if len(was) == 0 || was[serialAt] == others[serialAt] {
			t.Fatalf("both replicas show the serial %s at the part, want each its own", was[serialAt])
		}
		const last = "SN-REPLACED-LAST"
		done := make(chan struct{})
		go func() {
			defer close(done)
			for i := range 200 {
				serial := last
				if i < 199 {
					serial = fmt.Sprintf("SN-REPLACED-%d", i)
				}
				if got := one.n.model.m.Do(machine.Command{From: machine.Source{Kind: machine.Operator},
					Act: machine.Replace{Component: part, Serial: serial}}); got.Outcome != machine.Applied {
					t.Errorf("Replace = %+v", got)
				}
			}
		}()
		for changing := true; changing; {
			select {
			case <-done:
				changing = false
			default:
			}
			if got := identityOf(t, m, other); !maps.Equal(got, others) {
				t.Fatalf("beside a first replica that changed, the second shows %v, want its own %v", got, others)
			}
		}
		was[serialAt] = `"` + last + `"`
		if got := identityOf(t, m, one); !maps.Equal(got, was) {
			t.Errorf("after its part is replaced the first replica shows %v, want %v", got, was)
		}
	})
}

func TestModelListeners(t *testing.T) {
	t.Run("T-MODEL-074", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "relay"}, func(t *testing.T, m *machines.M) {
			var mu sync.Mutex
			var bound []string
			type binder = func(network, addr string) (net.Listener, error)
			recorded := func(bind binder) binder {
				return func(network, addr string) (net.Listener, error) {
					mu.Lock()
					bound = append(bound, network+" "+addr)
					mu.Unlock()
					return bind(network, addr)
				}
			}
			was, wasShared := listen, listenShared
			listen, listenShared = recorded(was), recorded(wasShared)
			t.Cleanup(func() { listen, listenShared = was, wasShared })
			cfg := modelledCfg(t, m, m.Bundles(t)[0])
			modelServed(t, cfg)
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(bound, []string{"tcp " + cfg.RedfishAddr, "tcp " + cfg.AdminAddr}) {
				t.Errorf("the node bound %v, want the Redfish and operator listeners alone", bound)
			}
		})
	})
}

// editedCfg is capturedCfg modelled on a copy of m's platform tree that edit has changed, at bundle.
func editedCfg(t *testing.T, m *machines.M, bundle string, edit func(tree string)) rig {
	t.Helper()
	cfg := capturedCfg(t, m)
	cfg.roost, cfg.Platform, cfg.Bundle = m.EditedRoost(t, edit), m.Machine.Platform, bundle
	return cfg
}

// A host and a controller run on the timings the hardware states, listed as stated; where it states none, on the
// defaults, listed as provisional. Each leg restates the hardware whatever the machine states.
func TestStatedTimings(t *testing.T) {
	t.Parallel()
	machines.Each(t, []string{machines.Platform, "relay"}, func(t *testing.T, m *machines.M) {
		bundle := m.Bundles(t)[0]
		host := nodetest.OnlyKey(t, "computers", m.PlatformAt(t, bundle).Hardware.Computers)
		bmc := string(answerer.BMC)
		restated := func(hosts map[string]any, boot any) rig {
			return editedCfg(t, m, bundle, func(tree string) {
				hardwareEdited(t, tree, func(hw map[string]any) {
					hw["hosts"] = map[string]any{host: map[string]any{"complete": "OSRunning"}}
					if hosts != nil {
						hw["hosts"] = hosts
					}
					wiring := hw["wiring"].(map[string]any)
					wiring[bmc].(map[string]any)["boot"] = boot
					if boot == nil {
						delete(wiring[bmc].(map[string]any), "boot")
					}
				})
			})
		}
		r := modelServed(t, restated(map[string]any{host: map[string]any{"post": []any{
			map[string]any{"state": "StepA", "for": "3s"}, map[string]any{"state": "StepB", "for": "4s"}},
			"complete": "OSRunning", "shutdownTime": "5s", "powerTime": "6s"}}, "45s"))
		rows := listedRows(t, r.n)
		for name, want := range map[string][2]string{
			"host POST sequence": {"manual", "StepA 3s, StepB 4s, boot complete"},
			"host OS response":   {"manual", string(machine.OSHonours) + " after 5s"},
			"host power delay":   {"manual", "6s"},
			"controller boot":    {"manual", "45s"},
		} {
			if rows[name] != want {
				t.Errorf("%s: %v, want %v", name, rows[name], want)
			}
		}
		h := r.n.model.host
		if h.Shutdown != 5*time.Second || !slices.Equal(h.Post, []machine.Step{{State: "StepA", For: 3 * time.Second},
			{State: "StepB", For: 4 * time.Second}, {State: h.Complete}}) || r.n.model.bootTime("bmc") != 45*time.Second {
			t.Errorf("host %+v, controller boot %v; want them as stated", h, r.n.model.bootTime("bmc"))
		}

		defaulted := listedRows(t, modelServed(t, restated(nil, nil)).n)
		for name, want := range map[string][2]string{
			"host POST sequence": {"provisional",
				"PrimaryProcessorInitializationStarted, MemoryInitializationStarted, boot complete, 1s each"},
			"host OS response": {"provisional", string(machine.OSHonours) + " after 1s"},
			"host power delay": {"provisional", "2s"},
			"controller boot":  {"provisional", "30s"},
		} {
			if defaulted[name] != want {
				t.Errorf("%s by default: %v, want %v", name, defaulted[name], want)
			}
		}
	})
}

// An authored POST state is the machine's own text at a boot progress: neither the machine's word for one not started
// nor the surface's form of it.
func TestPostStateWords(t *testing.T) {
	t.Parallel()
	m := machines.Named(t, "relay")
	bundle := m.Bundles(t)[0]
	posted := func(state string) rig {
		return editedCfg(t, m, bundle, func(tree string) {
			hardwareEdited(t, tree, func(hw map[string]any) {
				hw["hosts"] = map[string]any{"host": map[string]any{"post": []any{
					map[string]any{"state": state, "for": "1s"}, map[string]any{"state": "Memory", "for": "1s"}},
					"complete": "OSRunning"}}
			})
		})
	}
	n, err := posted("Init").New(t, clock.NewDriven(epoch))
	if err != nil {
		t.Fatalf("a POST state Init: %v", err)
	}
	if post := n.model.host.Post; len(post) == 0 || post[0].State != "Init" {
		t.Errorf("the host's POST %+v, want it to start at Init", post)
	}
	n.Close()
	for _, state := range []string{machine.BootNone, "None"} {
		if n, err := posted(state).New(t, clock.NewDriven(epoch)); refusalKind(err) != admission.KindModel || n != nil {
			t.Errorf("a POST state %s: %v, want the model refused", state, err)
		}
	}
}

// derivedRows are the rows Derive gives in, by name.
func derivedRows(t *testing.T, in generate.Inputs) map[string]string {
	t.Helper()
	d, err := generate.Derive(in)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, s := range d.Rows {
		out[s.Name] = fmt.Sprint(s.Value)
	}
	return out
}

// Each row is absent on a machine that lacks what it stands in for: the scenarios have the machines that have it list it.
func TestStandInRows(t *testing.T) {
	t.Parallel()
	machines.Each(t, []string{machines.Platform}, func(t *testing.T, m *machines.M) {
		r := firstModelled(t, m)
		rows := listedRows(t, r.n)
		for _, c := range []struct{ has, row string }{
			{"staged-settings", "BIOS attribute registry"},
			{"metric-report", "report phase"},
			{"host-off", "host-off readings"},
		} {
			if _, listed := rows[c.row]; listed && !m.Has(c.has) {
				t.Errorf("with no %s the node lists %q", c.has, c.row)
			}
		}
		for name := range rows {
			if strings.HasSuffix(name, " settings stored") && !m.Has("stored-settings") {
				t.Errorf("with no stored settings the node lists %q", name)
			}
		}
		if !m.Has("host-off") {
			return
		}
		pl := *r.n.model.pl
		pl.Hardware.Signals = map[string]platform.Signal{}
		gating := 0
		for id, s := range r.n.model.pl.Hardware.Signals {
			if strings.HasPrefix(s.From, "on(") {
				gating++
			} else {
				pl.Hardware.Signals[id] = s
			}
		}
		if gating == 0 {
			t.Fatal("the platform gates no signal by the host's power")
		}
		in := inputsOf(r.n.res, r.n.tree)
		in.Platform = &pl
		if v, ok := derivedRows(t, in)["host-off readings"]; ok {
			t.Errorf("with no signal gated by the host's power the node lists %q", v)
		}
	})
}

// The aliases a node binds by are its family's, among the families the node is given: a legacy member joins the sensor
// that gives the number it names where the family says which member that is, and joins nothing where it says none.
func TestAliasesAreTheFamilys(t *testing.T) {
	t.Parallel()
	machines.Each(t, []string{machines.Platform, "sensors"}, func(t *testing.T, m *machines.M) {
		const number = "/Oem/Vendor/SensorNumber"
		sensor, thermal := m.Path("Sensor", 0), path.Dir(path.Dir(m.Path("Sensor", 0)))+"/Thermal"
		dump := redumped(t, m.Crawl(t, fixtures.CrawlDir), func(recs []answerer.Record) []answerer.Record {
			i := recordAt(t, recs, sensor)
			var sensorBody, oem map[string]json.RawMessage
			testkit.Must(t, json.Unmarshal(recs[i].Body, &sensorBody))
			if sensorBody["Oem"] != nil {
				testkit.Must(t, json.Unmarshal(sensorBody["Oem"], &oem))
			}
			if oem == nil {
				oem = map[string]json.RawMessage{}
			}
			oem["Vendor"] = json.RawMessage(`{"SensorNumber":7}`)
			sensorBody["Oem"], _ = json.Marshal(oem)
			var jerr error
			recs[i].Body, jerr = json.Marshal(sensorBody)
			testkit.Must(t, jerr)
			legacy := recs[i]
			legacy.Path = thermal
			legacy.Body = []byte(`{"@odata.type":"#Thermal.v1_6_2.Thermal",` +
				`"Temperatures":[{"SensorNumber":7,"ReadingCelsius":24}]}`)
			if at := slices.IndexFunc(recs, func(r answerer.Record) bool { return r.Path == thermal }); at >= 0 {
				// A machine that has the legacy resource keeps what it says and gains the member the case needs.
				var body map[string]json.RawMessage
				testkit.Must(t, json.Unmarshal(recs[at].Body, &body))
				var members []json.RawMessage
				testkit.Must(t, json.Unmarshal(body["Temperatures"], &members))
				body["Temperatures"], _ = json.Marshal(append(members, json.RawMessage(`{"SensorNumber":7,"ReadingCelsius":24}`)))
				var err error
				recs[at].Body, err = json.Marshal(body)
				testkit.Must(t, err)
				return recs
			}
			return append(recs, legacy)
		})
		quantities := func(table profile.Table) int {
			cfg := rig{RedfishAddr: testkit.Loopback(), AdminAddr: testkit.Loopback(), AdminToken: adminSecret,
				Seed:    []byte("aliases"),
				Capture: importedAs(t, dump, m.Machine.Family, table), Profiles: table, Platform: m.Machine.Platform,
				Bundle: m.Bundles(t)[0], roost: m.Roost}
			return len(servingOn(t, cfg, clock.NewDriven(epoch)).model.b.Table.Quantities)
		}
		// A family that names the member its legacy sensors are joined by has them joined without the pointer asked for;
		// the case is of what the pointer adds, so the baseline is the family saying none.
		bound := func(table profile.Table, pointer string) profile.Table {
			table.Rules = maps.Clone(table.Rules)
			rules := table.Rules[m.Machine.Family]
			rules.Aliases = profile.Aliases{SensorNumber: pointer}
			table.Rules[m.Machine.Family] = rules
			return table
		}
		without, with := bound(m.Families(t), ""), bound(m.Families(t), number)
		if a, b := quantities(with), quantities(without); a == 0 || b <= a {
			t.Errorf("%d quantities bound with the family's number pointer and %d without it, want more without", a, b)
		}
	})
}

func TestShownKeys(t *testing.T) {
	t.Parallel()
	t.Run("each controller compares the keys its own bodies show, and the absent and dark faults of each part shown",
		func(t *testing.T) {
			power, temp := machine.Region("host", machine.PowerRegion), machine.Quantity("temp")
			mo := &blueprint{derived: generate.Derived{Binding: generate.Binding{Rows: []generate.Row{
				{Controller: "bmc", Source: generate.Source(power.String())},
				{Controller: "bmc", Source: "c:fan1"},
				{Controller: "sat", Source: generate.Source(temp.String())},
			}}}}
			want := []machine.Key{machine.Faulted("fan1", machine.FaultAbsent), machine.Faulted("fan1", machine.FaultDark), power}
			slices.SortFunc(want, cmp.Compare[machine.Key])
			if got := mo.shownKeys("bmc"); !slices.Equal(got, want) {
				t.Errorf("the BMC compares %v, want %v", got, want)
			}
			if got := mo.shownKeys("sat"); !slices.Equal(got, []machine.Key{temp}) {
				t.Errorf("the relay compares %v, want only %v", got, temp)
			}
			if got := mo.shownKeys("none"); len(got) != 0 {
				t.Errorf("a controller with no bodies compares %v", got)
			}
		})
}

func TestSamples(t *testing.T) {
	t.Parallel()
	t.Run("a copy keeps the entries it may, each within its bytes", func(t *testing.T) {
		var held []controller.ReportValue
		for i := range maxSamples + 5 {
			held = append(held, controller.ReportValue{ID: strconv.Itoa(i), Value: machine.Value{Text: "1"}})
		}
		wide := controller.ReportValue{ID: "wide", Value: machine.Value{Text: strings.Repeat("9", maxSampleText+1)}}
		held = append([]controller.ReportValue{wide}, held...)
		held[1].Value.Text = strings.Repeat("9", maxSampleText)
		got := samplesOf(held)
		if len(got) != maxSamples {
			t.Errorf("%d samples, want %d", len(got), maxSamples)
		}
		if _, ok := got["wide"]; ok {
			t.Error("a value past its bytes was kept")
		}
		if _, ok := got["0"]; !ok {
			t.Error("a value of exactly the bytes was dropped")
		}
	})
}
