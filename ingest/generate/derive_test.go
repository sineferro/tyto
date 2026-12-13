// SPDX-License-Identifier: BSD-3-Clause

package generate_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/platform/profile"
)

// hosted is a platform whose BMC powers one computer that has a boot progress, stating what hosts and wiring say.
func hosted(hosts map[string]platform.Host, boot time.Duration) *platform.Platform {
	var stated *time.Duration
	if boot != 0 {
		stated = &boot
	}
	return &platform.Platform{Hardware: platform.Hardware{
		Computers:  map[string]platform.Computer{"host": {}},
		Wiring:     map[string]platform.Wiring{"bmc": {Power: "host", Boot: stated}},
		Statechart: map[string]platform.Chart{"host": {Regions: []string{machine.PowerRegion, machine.BootProgress}}},
		Hosts:      hosts}}
}

func rowsOf(d generate.Derived) map[string]profile.Sourced {
	out := map[string]profile.Sourced{}
	for _, r := range append(d.Rows, d.Boot) {
		out[r.Name] = r
	}
	return out
}

func TestDeriveDefaults(t *testing.T) {
	t.Run("what the platform states is a manual row, and the host runs on it", func(t *testing.T) {
		stated := map[string]platform.Host{"host": {Post: []platform.PostStep{{State: "PrimaryProcessorInitializationStarted",
			For: 2 * time.Second}, {State: "MemoryInitializationStarted", For: 2 * time.Second}},
			ShutdownTime: new(3 * time.Second), PowerTime: new(4 * time.Second)}}
		d, err := generate.Derive(generate.Inputs{Platform: hosted(stated, 7*time.Second)})
		if err != nil {
			t.Fatal(err)
		}
		rows := rowsOf(d)
		for name, want := range map[string]profile.Sourced{
			"host POST sequence": {Name: "host POST sequence", From: profile.Manual,
				Value: "PrimaryProcessorInitializationStarted, MemoryInitializationStarted, boot complete, 2s each"},
			"host OS response": {Name: "host OS response", From: profile.Manual, Value: "honours after 3s"},
			"host power delay": {Name: "host power delay", From: profile.Manual, Value: "4s"},
			"controller boot":  {Name: "controller boot", From: profile.Manual, Value: "7s"},
		} {
			if got := rows[name]; got != want {
				t.Errorf("%s = %+v, want %+v", name, got, want)
			}
		}
		if h := d.Hosts["host"]; h.Shutdown != 3*time.Second || len(h.Post) != 3 || h.Post[0].For != 2*time.Second {
			t.Errorf("the host = %+v, want the stated POST and shutdown", h)
		}
		if dl := d.Delays["host"]; dl.On != 4*time.Second || dl.Off != 4*time.Second {
			t.Errorf("the host's delays = %+v, want 4s each way", d.Delays["host"])
		}
	})
	t.Run("what it does not state is a provisional row at the default", func(t *testing.T) {
		d, err := generate.Derive(generate.Inputs{Platform: hosted(nil, 0)})
		if err != nil {
			t.Fatal(err)
		}
		rows := rowsOf(d)
		for name, want := range map[string]string{
			"host POST sequence": "PrimaryProcessorInitializationStarted, MemoryInitializationStarted, boot complete, 1s each",
			"host OS response":   "honours after 1s", "host power delay": "2s", "controller boot": "30s",
		} {
			if got := rows[name]; got.Value != want || got.From != profile.Provisional {
				t.Errorf("%s = %+v, want %q provisional", name, got, want)
			}
		}
		if dl := d.Delays["host"]; dl.On != 2*time.Second || dl.Off != 2*time.Second {
			t.Errorf("the host's delays = %+v, want 2s each way", d.Delays["host"])
		}
	})
}

// The host-off readings are listed for the signals the host's power gates, and not when none is; a report phase is
// listed only where the capture holds a report entry.
func TestDeriveRows(t *testing.T) {
	power := machine.Region("host", machine.PowerRegion)
	pl := hosted(nil, 0)
	pl.Hardware.Signals = map[string]platform.Signal{"cpu1.temp0": {From: "on(" + power.String() + ", 40, 0)"},
		"fan1": {From: "1"}}
	d, err := generate.Derive(generate.Inputs{Platform: pl})
	if err != nil {
		t.Fatal(err)
	}
	got := rowsOf(d)["host-off readings"]
	text, _ := got.Value.(string)
	if !strings.Contains(text, "cpu1.temp0") || strings.Contains(text, "fan1") ||
		got.From != profile.Provisional {
		t.Errorf("host-off readings = %+v, want the gated signal alone, provisional", got)
	}
	pl.Hardware.Signals = map[string]platform.Signal{"fan1": {From: "1"}}
	d, err = generate.Derive(generate.Inputs{Platform: pl})
	if err != nil {
		t.Fatal(err)
	}
	rows := rowsOf(d)
	for _, name := range []string{"host-off readings", "report phase"} {
		if got, ok := rows[name]; ok {
			t.Errorf("with nothing to list the node lists %s as %+v", name, got)
		}
	}
}
