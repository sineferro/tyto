// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/characterize/admission"
	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/identity"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/fixtures"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/node"
	"github.com/sineferro/tyto/node/blueprint"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/operator"
)

// The BMC's own body forms are in use only where its bodies are rebound: a modelled node lists the ETag form no capture
// gave, and a replay of the same capture does not.
func TestModelListsOwnBodyForms(t *testing.T) {
	t.Parallel()
	machines.Sample(t, []string{machines.Platform}, func(t *testing.T, m *machines.M) {
		if p, _ := m.Families(t).Select(profile.Key{Family: m.Machine.Family}); p.Bodies.ETag.From == profile.Capture {
			t.Fatalf("the family of %s gives its ETag form from the capture, so no row can show it", m.Name)
		}
		listed := func(n *node.Node) bool {
			return slices.ContainsFunc(n.Validity().Source, func(s operator.Sourced) bool { return s.Name == "etag form" })
		}
		if !listed(firstModelled(t, m).n) {
			t.Error("a modelled node does not list the ETag form it writes")
		}
		if listed(serving(t, capturedCfg(t, m))) {
			t.Error("a replay lists an ETag form it does not write")
		}
	})
}

func TestModelReset(t *testing.T) {
	t.Parallel()
	allowable := "/Actions/#ComputerSystem.Reset/ResetType@Redfish.AllowableValues"
	t.Run("a reset the capture allows is refused where no reset capability runs", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "relay"}, func(t *testing.T, m *machines.M) {
			bare := editedCfg(t, m, m.Bundles(t)[0], func(tree string) {
				files, err := filepath.Glob(filepath.Join(tree, "controllers", "*", "*.yaml"))
				testkit.Must(t, err)
				if len(files) == 0 {
					t.Fatal("the tree holds no set to strip of its capabilities")
				}
				for _, f := range files {
					unswitched(t, f)
				}
			})
			cfg := planted(t, m, bare, map[string]map[string]any{
				m.System(): {allowable: []string{"On", "ForceOff"}}})
			got := modelServed(t, cfg).Fetch(t, "POST", m.System()+"/Actions/ComputerSystem.Reset", `{"ResetType":"ForceOff"}`)
			if got.Status/100 == 2 {
				t.Errorf("a reset with no reset capability = %d, want refused", got.Status)
			}
		})
	})
}

// keptTags is table with the ETag rule of every profile of family one that keeps the captured tag.
func keptTags(table profile.Table, family string) profile.Table {
	keep := func(p profile.Profile) profile.Profile {
		p.Bodies.ETag = manual(profile.ETag{Kept: true})
		return p
	}
	table.Defaults = maps.Clone(table.Defaults)
	table.Defaults[family] = keep(table.Defaults[family])
	table.Images = maps.Clone(table.Images)
	for k, p := range table.Images {
		if k.Family == family {
			table.Images[k] = keep(p)
		}
	}
	return table
}

// ruleOf is the ETag rule of the BMC's profile that cfg's node serves its capture on. A key no level holds is
// served on the family's defaults, so only a family the table lacks is no rule.
func ruleOf(t *testing.T, cfg rig) profile.ETag {
	t.Helper()
	if !cfg.Profiles.Has(cfg.Capture.Family()) {
		t.Fatalf("no profile of family %q", cfg.Capture.Family())
	}
	res, err := cfg.Resolved(t)
	if err != nil {
		t.Fatal(err)
	}
	return res.Profile().Profile.Bodies.ETag.V
}

// A body the binding moves is tagged by the BMC's own rule: a fresh tag of the digits its machine writes, one for each
// body, a body as captured keeps its captured tag, and none is marked as a pin's; where the family keeps a batch stamp,
// a changed body keeps it.
func TestModelTags(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-233", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "relay"}, func(t *testing.T, m *machines.M) {
			sensor, _ := m.Sensor(t, m.PlatformAt(t, m.Bundles(t)[0]))
			read := func(r *replay, rule profile.ETag, steps int) (changed int, tags map[string]string, same int) {
				tags = map[string]string{}
				for range steps {
					a := r.Fetch(t, "GET", sensor)
					tag, _ := value(a.Headers, "ETag")
					if lastRead(t, requestsAt(t, r.n), sensor).Pinned {
						t.Error("a body only the binding moved is marked as a pin's")
					}
					captured, _ := r.store.Resource(sensor)
					switch {
					case bytes.Equal(a.Body, captured.Body):
						same++
						if tag != capturedTag(captured.Headers) {
							t.Errorf("the body as captured is tagged %s, want %s", tag, capturedTag(captured.Headers))
						}
					default:
						changed++
						want := rule.Tag(nil, "", capturedTag(captured.Headers), captured.Body, a.Body)
						if tag != want || rule.Kept != (tag == capturedTag(captured.Headers)) {
							t.Errorf("a changed body is tagged %s, want %s by the family's rule (kept %v)", tag, want, rule.Kept)
						}
					}
					if prev, ok := tags[string(a.Body)]; ok && prev != tag {
						t.Errorf("one body tagged %s and %s", prev, tag)
					}
					tags[string(a.Body)] = tag
					r.clk.Advance(time.Second)
				}
				return changed, tags, same
			}
			t.Run("fresh", func(t *testing.T) {
				cfg := modelledCfg(t, m, m.Bundles(t)[0])
				changed, tags, same := read(modelServed(t, cfg), ruleOf(t, cfg), 30)
				if same == 0 || changed == 0 || len(slices.Compact(slices.Sorted(maps.Values(tags)))) < 2 {
					t.Errorf("30 steps gave tags %v, %d bodies changed, %d as captured; want both, and tags that follow the body",
						tags, changed, same)
				}
			})
			t.Run("kept", func(t *testing.T) {
				cfg := modelledCfg(t, m, m.Bundles(t)[0])
				cfg.Profiles = keptTags(cfg.Profiles, m.Machine.Family)
				rule := ruleOf(t, cfg)
				if !rule.Kept {
					t.Fatal("the family's rule does not keep the captured tag")
				}
				if changed, _, _ := read(modelServed(t, cfg), rule, 30); changed == 0 {
					t.Error("the sensor never moved in 30 steps")
				}
			})
		})
	})
}

// TestModelledIdentity serves two replicas of a modelled node whose boot options and mirrored order name a MAC, each
// through its own controller and capabilities: a replica's own MAC stands in every text and in the write it makes.
func TestModelledIdentity(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-211", func(t *testing.T) {
		m := machines.Named(t, "boot")
		options, second, mirror := m.Path("BootOption", 0), m.Path("BootOption", 1), m.Path("SyntheticBootOrder", 0)
		nic := cmp.Or(m.Manager(), m.System())
		cfg := planted(t, m, modelledCfg(t, m, m.Bundles(t)[0]), map[string]map[string]any{
			nic:     {"/MACAddress": plantedColon},
			options: {"/DisplayName": "Device " + plantedColon}, second: {"/DisplayName": "Device " + plantedBare},
			mirror: {"/Order": []string{"Device " + plantedColon, "Device " + plantedBare}},
		})
		var macs []string
		for k, r := range replicasOf(t, cfg, "deployment-211") {
			own := strings.Trim(servedLiteral(t, r, nic, "/MACAddress"), `"`)
			text := func(path, pointer string) string { return strings.Trim(servedLiteral(t, r, path, pointer), `"`) }
			if len(identity.Hex(own)) != 12 || strings.Count(own, ":") != 5 || strings.EqualFold(own, plantedColon) {
				t.Fatalf("replica %d: the NIC reads %q, want a MAC of its own in colon form", k+1, own)
			}
			macs = append(macs, own)
			bare := strings.ReplaceAll(own, ":", "")
			if got := text(options, "/DisplayName"); got != "Device "+own {
				t.Errorf("replica %d: the boot option names %q, want its NIC's MAC %s", k+1, got, own)
			}
			if got := text(second, "/DisplayName"); got != "Device "+bare {
				t.Errorf("replica %d: the second boot option names %q, want its NIC's MAC bare, %s", k+1, got, bare)
			}
			order := servedLiteral(t, r, mirror, "/Order")
			if strings.Contains(order, plantedColon) || strings.Contains(order, plantedBare) ||
				!strings.Contains(order, own) || !strings.Contains(order, bare) {
				t.Errorf("replica %d: the mirrored order reads %s, want its NIC's MAC in both notations, not the capture's",
					k+1, order)
			}
			swap := `{"Boot":{"BootOrder":["Boot000B","Boot000A"]}}`
			if got := r.Fetch(t, "PATCH", m.System(), swap); got.Status/100 != 2 {
				t.Fatalf("replica %d: PATCH of its own boot order = %d %s", k+1, got.Status, got.Body)
			}
			if got := servedLiteral(t, r, mirror, "/Order"); !strings.HasPrefix(got, `["Device `+bare+`"`) {
				t.Errorf("replica %d: after the staged write the mirrored order reads %s, want its own second entry first", k+1,
					got)
			}
		}
		if strings.EqualFold(macs[0], macs[1]) {
			t.Errorf("both replicas serve the MAC %s", macs[0])
		}
	})
}

func TestModelUnmodelled(t *testing.T) {
	t.Parallel()
	t.Run("status lists the unmodelled writes, and those past the list", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "relay"}, func(t *testing.T, m *machines.M) {
			r := firstModelled(t, m)
			if rows, over := unmodelledOf(t, r.n); len(rows) != 0 || over != 0 {
				t.Fatalf("before any write status lists %+v and %d", rows, over)
			}
			sys := m.System()
			if got := r.Fetch(t, "PATCH", sys, `{"AssetTag":"tag-1"}`); got.Status/100 == 2 {
				t.Fatalf("an unmodelled PATCH = %d, want refused", got.Status)
			}
			rows, over := unmodelledOf(t, r.n)
			if !reflect.DeepEqual(rows,
				[]controller.UnmodelledWrite{{Method: "PATCH", Path: sys, Property: "AssetTag", Count: 1}}) ||
				over != 0 {
				t.Errorf("status lists %+v and %d, want the one write", rows, over)
			}
			for i := range 17 {
				var props []string
				for j := range 64 {
					props = append(props, fmt.Sprintf(`"P%02d_%02d":1`, i, j))
				}
				if got := r.Fetch(t, "PATCH", sys, "{"+strings.Join(props, ",")+"}"); got.Status/100 == 2 {
					t.Fatalf("PATCH %d = %d", i, got.Status)
				}
			}
			rows, over = unmodelledOf(t, r.n)
			if len(rows) != 1024 || over != 1+17*64-1024 {
				t.Errorf("status lists %d writes and %d over, want 1024 and the rest counted", len(rows), over)
			}
		})
	})
}

// A modelled node judges writes as its family does, so it cannot also pin them; a replay can, and a model without pins runs.
func TestModelCannotPin(t *testing.T) {
	t.Parallel()
	m := machines.Named(t, "stage")
	for _, c := range []struct {
		name  string
		model bool
		pin   bool
		want  admission.Kind
	}{
		{"a model with pins is refused", true, true, blueprint.KindPin},
		{"a model without pins starts", true, false, admission.Kind{}},
		{"a replay with pins starts", false, true, admission.Kind{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := capturedCfg(t, m)
			if c.model {
				cfg = modelledCfg(t, m, m.Bundles(t)[0])
			}
			cfg.PinWrites = c.pin
			n, err := cfg.New(t, clock.NewDriven(epoch))
			if err == nil {
				n.Close()
			}
			if got := refusalKind(err); got != c.want || (n == nil) != (c.want != (admission.Kind{})) {
				t.Errorf("New = %v, %v; want kind %q", n, err, c.want)
			}
		})
	}
}

// holding is a hold of signal at value, as the operator API takes it.
func holding(signal, value string) string {
	return fmt.Sprintf(`{"signal":%q,"value":%q}`, signal, value)
}

// derivedHost is the host computer c of pl runs, and its power delays, as a start on pl derives them.
func derivedHost(t testing.TB, pl *platform.Platform, c string) (machine.Host, machine.Delays) {
	t.Helper()
	bare := *pl
	bare.Sets = nil // a stated row needs a capture to bind to, and a host's timings need none
	d, err := generate.Derive(generate.Inputs{Platform: &bare})
	if err != nil {
		t.Fatal(err)
	}
	h, ok := d.Hosts[c]
	if !ok {
		t.Fatalf("computer %s runs no host", c)
	}
	return h, d.Delays[c]
}

// hostOfM is the host m's one computer runs, and its power delays, as derived on m's first bundle.
func hostOfM(t *testing.T, m *machines.M) (machine.Host, machine.Delays) {
	t.Helper()
	pl := m.PlatformAt(t, m.Bundles(t)[0])
	return derivedHost(t, pl, nodetest.OnlyKey(t, "computers", pl.Hardware.Computers))
}

// powerOf is how long m's host takes to power on or off.
func powerOf(t *testing.T, m *machines.M) time.Duration {
	t.Helper()
	_, d := hostOfM(t, m)
	return d.On
}

const heldReading = "36.25"

// atPrecision is held as a reading of the captured one's precision: rounded half up to its decimals.
func atPrecision(t *testing.T, held, captured string) string {
	t.Helper()
	v, err := strconv.ParseFloat(held, 64)
	if err != nil {
		t.Fatal(err)
	}
	_, frac, _ := strings.Cut(captured, ".")
	scale := math.Pow(10, float64(len(frac)))
	return strconv.FormatFloat(math.Floor(v*scale+0.5)/scale, 'f', len(frac), 64)
}

// A signal fixed in exponent form holds a reading past what any other can: it is served as captured, its report entry
// too, over ticks, a snapshot and a restore; held, it is written in the captured form; and it takes no offset.
func TestFixedReading(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-463", func(t *testing.T) {
		const inlet, hardware, made = "/redfish/v1/Chassis/1/Sensors/Inlet", "platforms/relay/hardware.yaml",
			"machines/relay.yaml"
		const report = "/redfish/v1/TelemetryService/MetricReports/Board_0"
		for lit, held := range map[string]struct{ at, shown string }{"1.50e-254": {"0.000035", "3.50e-005"},
			"-9.25E+300": {"2.5e400", "2.50E+400"}, "1e-400": {"7.00E-400", "7e-400"}} {
			t.Run(lit, func(t *testing.T) {
				t.Parallel()
				cfg := func() rig {
					return levelRig(t, "relay", machines.Replace(hardware, "noise(24.5, 0.5)", lit),
						machines.Replace(made, "Reading: 24.5, ReadingUnits", "Reading: "+lit+", ReadingUnits"),
						machines.Replace(made, `MetricValue: "24.500000"`, `MetricValue: "`+lit+`"`))
				}
				r := modelServed(t, cfg())
				shows := func(r *replay, when, want string) {
					t.Helper()
					if got := servedLiteral(t, r, inlet, "/Reading"); got != want {
						t.Errorf("%s the sensor reads %s, want %s", when, got, want)
					}
					if got := servedLiteral(t, r, report, "/MetricValues/1/MetricValue"); got != `"`+want+`"` {
						t.Errorf("%s the report entry reads %s, want %s", when, got, want)
					}
				}
				shows(r, "at the start", lit)
				r.clk.Advance(2 * time.Minute)
				shows(r, "after two minutes", lit)
				for _, by := range []string{"1", "1e3"} {
					if code, _ := adminSend(t, r.n, "POST", "/admin/v1/machine/offset",
						fmt.Sprintf(`{"signal":"chassis.inlet0","by":%q}`, by)); code != 400 {
						t.Errorf("an offset by %s = %d, want 400", by, code)
					}
				}
				snap := snapshotOf(t, r.n)
				operated(t, r.n, "hold", holding("chassis.inlet0", held.at))
				r.clk.Advance(2 * time.Minute)
				shows(r, "held", held.shown)
				fresh := modelServed(t, cfg())
				for when, r := range map[string]*replay{"restored over a hold": r, "restored on another node": fresh} {
					if code, body := adminSend(t, r.n, "POST", "/admin/v1/restore", snap); code != 204 {
						t.Fatalf("%s: restore = %d %s", when, code, body)
					}
					shows(r, when, lit)
					r.clk.Advance(2 * time.Minute)
					shows(r, when+", after two minutes", lit)
				}
			})
		}
	})
}

func TestModelPins(t *testing.T) {
	t.Parallel()
	bmc := string(answerer.BMC)
	t.Run("T-MODEL-290", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "sensors"}, func(t *testing.T, m *machines.M) {
			sensor, signal := m.Sensor(t, m.PlatformAt(t, m.Bundles(t)[0]))
			r := firstModelled(t, m)
			operated(t, r.n, "hold", holding(signal, heldReading))
			if code := pinAt(t, r.n, "set", pinJSON(bmc, sensor, "/Reading", "", "", pinnedReading)); code != 204 {
				t.Fatalf("pin = %d", code)
			}
			snap := snapshotOf(t, r.n)
			var top map[string]json.RawMessage
			if err := json.Unmarshal([]byte(snap), &top); err != nil {
				t.Fatal(err)
			}
			if _, ok := top["pins"]; ok || strings.Contains(snap, pinnedReading) || !strings.Contains(snap, heldReading) {
				t.Errorf("the snapshot %.300s, want the machine's value and no pin", snap)
			}
			if code := pinAt(t, r.n, "clear", pinJSON(bmc, sensor, "/Reading", "", "", "")); code != 204 {
				t.Fatalf("clear = %d", code)
			}
		})
	})
	t.Run("a restore drops the pins", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "sensors"}, func(t *testing.T, m *machines.M) {
			sensor := m.Path("Sensor", 0)
			pinned := atPrecision(t, pinnedReading, m.Declared(t, sensor, "/Reading"))
			r := firstModelled(t, m)
			snap := snapshotOf(t, r.n)
			if code := pinAt(t, r.n, "set", pinJSON(bmc, sensor, "/Reading", "", "", pinnedReading)); code != 204 {
				t.Fatalf("pin = %d", code)
			}
			if code, body := adminSend(t, r.n, "POST", "/admin/v1/restore", snap); code != 204 {
				t.Fatalf("restore = %d %s", code, body)
			}
			if pins := r.n.Validity().Pins; len(pins) != 0 {
				t.Errorf("after a restore the pins %+v, want none", pins)
			}
			if got := servedLiteral(t, r, sensor, "/Reading"); got == pinned {
				t.Error("after a restore the pin is still served")
			}
		})
	})
}

// posted is the states m's host holds in its POST before it completes, each with how long.
func posted(t *testing.T, m *machines.M) []machine.Step {
	t.Helper()
	h, _ := hostOfM(t, m)
	return h.Post[:len(h.Post)-1]
}

// The post code the BMC shows follows the host's POST: off while the host is off, the platform's initialisation codes in
// turn, one for each POST state, and the captured code once the host has booted.
func TestPostCodeFollowsPost(t *testing.T) {
	t.Parallel()
	machines.Each(t, []string{machines.Platform, "post-code"}, func(t *testing.T, m *machines.M) {
		pl := m.PlatformAt(t, m.Bundles(t)[0])
		code := pl.Sets["bmc"].Capabilities.PostCode
		path := strings.NewReplacer("{system}", m.System(), "{manager}", m.Manager()).Replace(code.Resource)
		r := firstModelled(t, m)
		shown := func() string {
			t.Helper()
			return pointed(t, r.Fetch(t, "GET", path).Body, code.Pointer)
		}
		want := []string{quoted(code.Off)}
		for i := range posted(t, m) {
			want = append(want, quoted(code.Init[i%len(code.Init)]))
		}
		want = append(want, m.Declared(t, path, code.Pointer))
		heldFor(t, m, r)
		r.clk.Advance(10 * time.Second)
		got := []string{shown()}
		pressedFor(t, m, r)
		for range 10 {
			r.clk.Advance(time.Second)
			if c := shown(); c != got[len(got)-1] {
				got = append(got, c)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("the post code showed %q through a power cycle, want %q", got, want)
		}
	})
}

// pointed is the JSON at pointer in body, as text.
func pointed(t *testing.T, body []byte, pointer string) string {
	t.Helper()
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatalf("%.200q is not JSON: %v", body, err)
	}
	for _, seg := range strings.Split(pointer, "/")[1:] {
		o, _ := v.(map[string]any)
		v = o[seg]
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// reachedAt is when the capture the progress cases plant says the system reached its last state.
const reachedAt = "2025-12-01T07:00:00Z"

// progressing is the settings of a node of m whose system shows its boot progress as running since reachedAt, or with no
// time of it where withTime is false: a block the machine files carry none of.
func progressing(t *testing.T, m *machines.M, withTime bool) rig {
	t.Helper()
	shown := map[string]any{"LastState": "OSRunning"}
	if withTime {
		shown["LastStateTime"] = reachedAt
	}
	bundle := m.Bundles(t)[0]
	computer := nodetest.OnlyKey(t, "computers", m.PlatformAt(t, bundle).Hardware.Computers)
	cfg := editedCfg(t, m, bundle, func(tree string) {
		hardwareEdited(t, tree, func(hw map[string]any) {
			hosts, _ := hw["hosts"].(map[string]any)
			if hosts == nil {
				hosts = map[string]any{}
			}
			stated, _ := hosts[computer].(map[string]any)
			if stated == nil {
				stated = map[string]any{}
			}
			stated["complete"], hosts[computer], hw["hosts"] = "OSRunning", stated, hosts
		})
	})
	return planted(t, m, cfg, map[string]map[string]any{m.System(): {"/BootProgress": shown, "/PowerState": "On"}})
}

// progressOf is the system's boot progress as the node serves it: its last state, and when it was reached, "" where
// the body shows none.
func progressOf(t *testing.T, m *machines.M, r *replay) (state, at string) {
	t.Helper()
	got := r.Fetch(t, "GET", m.System())
	if got.Status != 200 {
		t.Fatalf("GET the system = %d", got.Status)
	}
	return pointed(t, got.Body, "/BootProgress/LastState"), pointed(t, got.Body, "/BootProgress/LastStateTime")
}

// pressedFor presses the power button of m's computer through r's operator API.
func pressedFor(t *testing.T, m *machines.M, r *replay) {
	t.Helper()
	computer := nodetest.OnlyKey(t, "computers", m.PlatformAt(t, m.Bundles(t)[0]).Hardware.Computers)
	operated(t, r.n, "button", `{"computer":"`+computer+`"}`)
}

// heldFor holds the power button of m's computer through r's operator API.
func heldFor(t *testing.T, m *machines.M, r *replay) {
	t.Helper()
	computer := nodetest.OnlyKey(t, "computers", m.PlatformAt(t, m.Bundles(t)[0]).Hardware.Computers)
	operated(t, r.n, "button-hold", `{"computer":"`+computer+`"}`)
}

// cycled has off take r's host off and on bring it back, reading the boot progress each second from the power-on, and
// returns each state it saw with the instant it was reached, once each.
func cycled(t *testing.T, m *machines.M, r *replay, off, on func()) (states, times []string) {
	t.Helper()
	off()
	r.clk.Advance(10 * time.Second)
	was, wasAt := progressOf(t, m, r)
	states, times = append(states, was), append(times, wasAt)
	on()
	for range 10 {
		r.clk.Advance(time.Second)
		s, at := progressOf(t, m, r)
		if s != states[len(states)-1] {
			states, times = append(states, s), append(times, at)
		}
	}
	return states, times
}

func quoted(s string) string { return `"` + s + `"` }

// The system shows its host's boot progress as the machine holds it, and, where the capture shows it, when it was
// reached. The platform states the state the host boots to, which the capture shows.
func TestBootProgress(t *testing.T) {
	t.Parallel()
	wanted := func(t *testing.T, m *machines.M) (states []string, at []time.Time) {
		t.Helper()
		on := epoch.Add(10 * time.Second)
		states, at = []string{quoted("None")}, []time.Time{epoch.Add(powerOf(t, m))}
		reached := on.Add(powerOf(t, m))
		for _, s := range posted(t, m) {
			states, at, reached = append(states, quoted(s.State)), append(at, reached), reached.Add(s.For)
		}
		return append(states, quoted("OSRunning")), append(at, reached)
	}
	t.Run("through a power cycle the system shows each POST state and the instant it was entered", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform}, func(t *testing.T, m *machines.M) {
			r := modelServed(t, progressing(t, m, true))
			if s, at := progressOf(t, m, r); s != quoted("OSRunning") || at != quoted(reachedAt) {
				t.Errorf("before the cycle the system shows %s at %s, want the captured state and time", s, at)
			}
			states, times := cycled(t, m, r, func() { heldFor(t, m, r) }, func() { pressedFor(t, m, r) })
			want, at := wanted(t, m)
			if !slices.Equal(states, want) {
				t.Fatalf("the system showed %v, want %v", states, want)
			}
			for i := range want {
				if w := quoted(at[i].UTC().Format(time.RFC3339)); times[i] != w {
					t.Errorf("%s reached at %s, want %s", states[i], times[i], w)
				}
			}
		})
	})
	t.Run("a capture that shows no time of the last state gets none, the state moving all the same", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform}, func(t *testing.T, m *machines.M) {
			r := modelServed(t, progressing(t, m, false))
			states, times := cycled(t, m, r, func() { heldFor(t, m, r) }, func() { pressedFor(t, m, r) })
			if want, _ := wanted(t, m); !slices.Equal(states, want) {
				t.Errorf("the system showed %v, want %v", states, want)
			}
			for _, at := range times {
				if at != "null" && at != "" {
					t.Errorf("the system shows a time of its last state, %s, which the capture does not", at)
				}
			}
		})
	})
}

// replayOf serves the capture of m, with the switches on turned on, as the family m is of, and no model.
func replayOf(t *testing.T, m *machines.M, on ...string) *replay {
	t.Helper()
	s, err := importedMachine(t, m, fixtures.CrawlDir, on, m.Families(t))
	if err != nil {
		t.Fatalf("machine %s: %v", m.Name, err)
	}
	return replaying(t, s, m.Families(t))
}

// A modelled node leaves the host power the machine file declares as the capture has it: the model is admitted on the
// capture. It is a guard that modelling disturbs nothing, not an oracle of what the model binds, which is the case below.
func TestMachineModelServes(t *testing.T) {
	t.Parallel()
	machines.Each(t, []string{machines.Platform}, func(t *testing.T, m *machines.M) {
		r := firstModelled(t, m)
		if r.n.Validity().Mode.Run != operator.RunModelled {
			t.Fatal("the node serves no model")
		}
		system := m.System()
		if got, want := servedLiteral(t, r, system, "/PowerState"), m.Declared(t, system, "/PowerState"); got != want {
			t.Errorf("%s PowerState = %s, the machine declares %s", system, got, want)
		}
	})
}

// The relay machine's tree binds the firmware versions of both controllers to the bundle and the host power of both
// systems to the machine, each of which the capture agrees with by construction. A bundle whose images are not the
// capture's, and a capture whose power state is not the machine's, are what tell a binding from the capture.
func TestRelayModelServes(t *testing.T) {
	t.Parallel()
	m := machines.Named(t, "relay")
	first := m.Bundles(t)[0]
	pl := m.PlatformAt(t, first)
	bmc, ctl, accel := componentOf(t, pl, "bmc"), componentOf(t, pl, "relay-controller"), componentOf(t, pl, "accelerator")
	image := func(c string) string {
		return pl.Hardware.Components[c].Kind + "." + pl.Hardware.Components[c].Firmware[0]
	}
	const bmcImage, ctlImage, accelImage = "7.1", "7.2", "7.3"
	t.Run("a bundle's images are what the machine runs and the versions show, not the capture's", func(t *testing.T) {
		cfg := editedCfg(t, m, "b2", func(tree string) {
			levels := pl.Bundle.Controllers
			nodetest.WriteAt(t, tree, "bundles/b2.yaml", "apiVersion: roost/v1\nkind: Bundle\ncontrollers: {bmc: "+
				levels[string(answerer.BMC)]+", "+string(m.RelayAnswerer(t))+": "+levels[string(m.RelayAnswerer(t))]+
				"}\ncomponents: {"+image(bmc)+": \""+bmcImage+"\", "+image(ctl)+": \""+ctlImage+"\", "+image(accel)+": \""+
				accelImage+"\"}\n")
		})
		r := modelServed(t, cfg)
		for path, want := range map[string]string{m.Inventory(): bmcImage, m.Behind("SoftwareInventory", 0): ctlImage} {
			if got := servedLiteral(t, r, path, "/Version"); got != `"`+want+`"` {
				t.Errorf("%s reads %s, want the bundle's %s: the capture holds %s", path, got, want,
					m.Declared(t, path, "/Version"))
			}
		}
		slot := statekey.Slot(accel, pl.Hardware.Components[accel].Firmware[0], statekey.Active)
		if v := machineAt(t, r.n, slot); v.Text != accelImage {
			t.Errorf("the machine runs %s at %+v, want the bundle's %s", accel, v, accelImage)
		}
		if v := machineAt(t, modelServed(t, modelledCfg(t, m, first)).n, slot); v.Text != pl.Bundle.Components[image(accel)] {
			t.Errorf("the first bundle runs %s at %+v, want %s", accel, v, pl.Bundle.Components[image(accel)])
		}
	})
	t.Run("a capture whose power state is not the machine's is refused for each system", func(t *testing.T) {
		for _, path := range []string{m.System(), m.Relayed(0)} {
			cfg := planted(t, m, modelledCfg(t, m, first), map[string]map[string]any{path: {"/PowerState": "Off"}})
			if n, err := cfg.New(t, clock.NewDriven(epoch)); refusalKind(err) != admission.KindModel || n != nil {
				t.Errorf("New with %s shown Off = %v; want the capture refused as one the platform cannot model", path, err)
			}
		}
	})
}

// Without a platform tree a machine's capture is served as it was taken, with no model behind it.
func TestReplayOfMachine(t *testing.T) {
	t.Parallel()
	m := machines.Named(t, "relay")
	r := replayOf(t, m)
	if r.n.Validity().Mode.Run != operator.RunReplay {
		t.Error("the node serves a model, want the capture alone")
	}
	if got, want := servedLiteral(t, r, m.System(), "/PowerState"), m.Declared(t, m.System(), "/PowerState"); got != want {
		t.Errorf("%s PowerState = %s, the machine declares %s", m.System(), got, want)
	}
}
