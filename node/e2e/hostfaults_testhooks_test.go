// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"slices"
	"testing"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/machine"
)

// noBootState is the state the edited hosts end their POST at when they find nothing to boot.
const noBootState = "SetupEntered"

// withNoBoot states noBootState as the no-boot state of the host of the platform tree named.
func withNoBoot(platform string) machines.Change {
	return machines.Replace("platforms/"+platform+"/hardware.yaml", "computers:\n  host: {}\n",
		"computers:\n  host: {}\nhosts:\n  host: {noBoot: "+noBootState+"}\n")
}

// hostServed serves the machine named, modelled on its first bundle with the changes made to its roost, its system
// showing its boot progress.
func hostServed(t *testing.T, name string, changes ...machines.Change) (*replay, *machines.M) {
	t.Helper()
	m := machines.Named(t, name)
	cfg := planted(t, m, levelRig(t, name, changes...), map[string]map[string]any{
		m.System(): {"/BootProgress": map[string]any{"LastState": hostComplete(t, m)}}})
	return modelServed(t, cfg), m
}

// hostFault arms or clears the host fault named on the node's host, through the operator API, and gives the status.
func hostFault(t *testing.T, r *replay, act, fault, state string) int {
	t.Helper()
	body := `{"computer":"host","fault":"` + fault + `"`
	if state != "" {
		body += `,"state":"` + state + `"`
	}
	code, _ := adminSend(t, r.n, "POST", "/admin/v1/machine/"+act, body+"}")
	return code
}

// armHost arms fault on the host, failing unless it is taken.
func armHost(t *testing.T, r *replay, fault, state string) {
	t.Helper()
	if code := hostFault(t, r, "host-fault", fault, state); code != 204 {
		t.Fatalf("arming %s at %q = %d, want 204", fault, state, code)
	}
}

// clearHost clears fault on the host, failing unless it is taken.
func clearHost(t *testing.T, r *replay, fault string) {
	t.Helper()
	if code := hostFault(t, r, "host-clear", fault, ""); code != 204 {
		t.Fatalf("clearing %s = %d, want 204", fault, code)
	}
}

// resetTo asks the system m serves for the reset type named, failing unless it is taken.
func resetTo(t *testing.T, r *replay, m *machines.M, resetType string) {
	t.Helper()
	got := r.Fetch(t, "POST", m.System()+"/Actions/ComputerSystem.Reset", `{"ResetType":"`+resetType+`"}`)
	if got.Status/100 != 2 {
		t.Fatalf("reset %s = %d %s", resetType, got.Status, got.Body)
	}
}

// hourOn advances the node's clock by an hour, past any POST and power change.
func hourOn(t *testing.T, r *replay) {
	t.Helper()
	advancedBy(t, r.n, "1h")
}

// overridden sets a one-time boot override to target on the system m serves.
func overridden(t *testing.T, r *replay, m *machines.M, target string) {
	t.Helper()
	body := `{"Boot":{"BootSourceOverrideEnabled":"Once","BootSourceOverrideTarget":"` + target + `"}}`
	if got := r.Fetch(t, "PATCH", m.System(), body); got.Status/100 != 2 {
		t.Fatalf("PATCH the override = %d %s", got.Status, got.Body)
	}
}

// biosAt is the value of the BIOS attribute named, in the current settings or the settings object.
func biosAt(t *testing.T, r *replay, m *machines.M, settings bool, name string) string {
	t.Helper()
	path := m.System() + "/Bios"
	if settings {
		path += "/Settings"
	}
	return pointed(t, r.Fetch(t, "GET", path).Body, "/Attributes/"+name)
}

func TestHostFaults(t *testing.T) {
	t.Parallel()
	t.Run("T-FAULT-007", func(t *testing.T) {
		r, m := hostServed(t, "stage")
		complete := quoted(hostComplete(t, m))
		armHost(t, r, "settings-unconsumed", "")
		if got := r.Fetch(t, "PATCH", m.System()+"/Bios/Settings", `{"Attributes":{"BootMode":"Hybrid"}}`); got.Status/100 != 2 {
			t.Fatalf("PATCH the settings = %d %s", got.Status, got.Body)
		}
		resetTo(t, r, m, "ForceRestart")
		hourOn(t, r)
		if s, _ := progressOf(t, m, r); s != complete {
			t.Errorf("under the fault the host's POST ends at %s, want it booted at %s", s, complete)
		}
		if got := biosAt(t, r, m, true, "BootMode"); got != `"Hybrid"` {
			t.Errorf("after a POST under the fault the settings object holds %s, want the staged value kept", got)
		}
		if got := biosAt(t, r, m, false, "BootMode"); got != `"UEFI"` {
			t.Errorf("after a POST under the fault the current setting is %s, want it as it was", got)
		}
		clearHost(t, r, "settings-unconsumed")
		resetTo(t, r, m, "ForceRestart")
		hourOn(t, r)
		if got := biosAt(t, r, m, false, "BootMode"); got != `"Hybrid"` {
			t.Errorf("cleared, the next POST leaves the current setting %s, want the staged value applied", got)
		}
		if got := biosAt(t, r, m, true, "BootMode"); got != "null" {
			t.Errorf("cleared, the next POST leaves the settings object holding %s, want it consumed", got)
		}
		if code := hostFault(t, r, "host-fault", "settings-unconsumed", "MemoryInitializationStarted"); code != 400 {
			t.Errorf("arming the fault with a state = %d, want 400", code)
		}
	})
	t.Run("T-FAULT-009", func(t *testing.T) {
		hung := func(t *testing.T, arm func(r *replay, state string)) {
			t.Helper()
			r, m := hostServed(t, "boot")
			state := posted(t, m)[0].State
			resetTo(t, r, m, "ForceOff")
			hourOn(t, r)
			overridden(t, r, m, "Pxe")
			arm(r, state)
			resetTo(t, r, m, "On")
			hourOn(t, r)
			if s, _ := progressOf(t, m, r); s != quoted(state) {
				t.Errorf("hung, the host's POST stands at %s, want %s", s, state)
			}
			if got := servedLiteral(t, r, m.System(), "/PowerState"); got != `"On"` {
				t.Errorf("hung, the system's power state is %s, want On", got)
			}
			if got := servedLiteral(t, r, m.System(), "/Boot/BootSourceOverrideEnabled"); got != `"Once"` {
				t.Errorf("hung, the override is %s, want it unconsumed", got)
			}
			clearHost(t, r, "post-hang")
			hourOn(t, r)
			if s, _ := progressOf(t, m, r); s != quoted(hostComplete(t, m)) {
				t.Errorf("cleared, the host's POST stands at %s, want it booted", s)
			}
			if got := servedLiteral(t, r, m.System(), "/Boot/BootSourceOverrideEnabled"); got != `"Disabled"` {
				t.Errorf("cleared, the override is %s, want it consumed at the boot", got)
			}
		}
		t.Run("armed by act", func(t *testing.T) {
			hung(t, func(r *replay, state string) { armHost(t, r, "post-hang", state) })
		})
		t.Run("armed by schedule", func(t *testing.T) {
			hung(t, func(r *replay, state string) {
				id := scheduled(t, r.n, "1m", "machine-host-fault",
					`{"computer":"host","fault":"post-hang","state":"`+state+`"}`)
				advancedBy(t, r.n, "1m")
				if e := slotOf(t, r.n, id); e.State != "fired" || e.Status != 204 {
					t.Fatalf("the scheduled hang is %+v, want fired and answered 204", e)
				}
			})
		})
		t.Run("at a state the POST does not have", func(t *testing.T) {
			r, m := hostServed(t, "boot")
			for _, state := range []string{"NoSuchState", hostComplete(t, m), ""} {
				if code := hostFault(t, r, "host-fault", "post-hang", state); code != 400 {
					t.Errorf("a hang at %q = %d, want 400", state, code)
				}
			}
			if v, held := r.n.Machine().View().Value(statekey.Faulted("host", statekey.FaultPostHang)); held {
				t.Errorf("refused hangs left the machine hung at %q", v.Text)
			}
		})
	})
	t.Run("T-FAULT-010", func(t *testing.T) {
		r, m := hostServed(t, "boot")
		ignored := func() string {
			v, _ := r.n.Machine().View().Value(statekey.Region("host", bootIgnored))
			return v.Text
		}
		armHost(t, r, "override-ignored-once", "")
		overridden(t, r, m, "Pxe")
		resetTo(t, r, m, "ForceRestart")
		hourOn(t, r)
		if got := servedLiteral(t, r, m.System(), "/Boot/BootSourceOverrideEnabled"); got != `"Disabled"` {
			t.Errorf("the boot under the fault leaves the override %s, want it shown spent", got)
		}
		if got := servedLiteral(t, r, m.System(), "/Boot/BootSourceOverrideTarget"); got != `"None"` {
			t.Errorf("the boot under the fault leaves the target %s, want None, as of any override spent", got)
		}
		if got := ignored(); got != "Pxe" {
			t.Errorf("the boot under the fault records %q ignored, want Pxe: it booted the default device", got)
		}
		overridden(t, r, m, "Hdd")
		resetTo(t, r, m, "ForceRestart")
		hourOn(t, r)
		if got := ignored(); got != "" {
			t.Errorf("the next boot records %q ignored, want none: the fault was spent", got)
		}
		if v, _ := r.n.Machine().View().Value(statekey.Region("host", statekey.BootConsumed)); v.Text != "Hdd" {
			t.Errorf("the next boot consumed %q, want the override it honoured, Hdd", v.Text)
		}
	})
	t.Run("T-FAULT-011", func(t *testing.T) {
		r, m := hostServed(t, "stage", withNoBoot("stage"))
		code := m.System() + "/Oem/Synthetic/PostCode"
		booted := servedLiteral(t, r, code, "/PostCode")
		resetTo(t, r, m, "ForceOff")
		hourOn(t, r)
		armHost(t, r, "no-bootable-device", "")
		resetTo(t, r, m, "On")
		var seen []string
		for range 30 {
			advancedBy(t, r.n, "1s")
			if s, _ := progressOf(t, m, r); len(seen) == 0 || seen[len(seen)-1] != s {
				seen = append(seen, s)
			}
		}
		if len(seen) < 2 || seen[len(seen)-1] != quoted(noBootState) ||
			!slices.Contains(seen, quoted("MemoryInitializationStarted")) {
			t.Errorf("with nothing to boot the host's POST went %v, want it through its states to %s", seen, noBootState)
		}
		for _, s := range seen {
			if s == quoted(hostComplete(t, m)) {
				t.Errorf("with nothing to boot the host's POST reached boot complete: %v", seen)
			}
		}
		hourOn(t, r)
		if s, _ := progressOf(t, m, r); s != quoted(noBootState) {
			t.Errorf("an hour on the host's POST stands at %s, want %s", s, noBootState)
		}
		if got := servedLiteral(t, r, code, "/PostCode"); got == booted {
			t.Errorf("with nothing to boot the post code is %s, the booted one", got)
		}
		if code, body := adminSend(t, r.n, "POST", "/admin/v1/restore", snapshotOf(t, r.n)); code != 204 {
			t.Fatalf("restoring a host with nothing to boot = %d %s, want 204", code, body)
		}
		hourOn(t, r)
		if s, _ := progressOf(t, m, r); s != quoted(noBootState) {
			t.Errorf("restored, the host's POST stands at %s, want %s", s, noBootState)
		}
		clearHost(t, r, "no-bootable-device")
		resetTo(t, r, m, "ForceOff")
		hourOn(t, r)
		resetTo(t, r, m, "On")
		hourOn(t, r)
		if s, _ := progressOf(t, m, r); s != quoted(hostComplete(t, m)) {
			t.Errorf("cleared and power-cycled, the host's POST stands at %s, want it booted", s)
		}
		if got := servedLiteral(t, r, code, "/PostCode"); got != booted {
			t.Errorf("cleared and power-cycled, the post code is %s, want the booted %s", got, booted)
		}
		other, _ := hostServed(t, "boot")
		if code := hostFault(t, other, "host-fault", "no-bootable-device", ""); code != 400 {
			t.Errorf("arming the fault on a host that states no no-boot state = %d, want 400", code)
		}
	})
	t.Run("a clear of a fault not armed changes nothing", func(t *testing.T) {
		r, _ := hostServed(t, "stage", withNoBoot("stage"))
		for _, fault := range machine.HostFaults {
			if b := operatedBatches(t, r.n, "host-clear", `{"computer":"host","fault":"`+fault+`"}`); len(b) != 0 {
				t.Errorf("clearing %s, not armed, changed the machine: %+v", fault, b)
			}
		}
	})
	t.Run("host faults on what is no host, or of no word, are refused", func(t *testing.T) {
		r, _ := hostServed(t, "stage", withNoBoot("stage"))
		for _, body := range []string{`{"computer":"nowhere","fault":"settings-unconsumed"}`,
			`{"computer":"host","fault":"no-such-fault"}`, `{"computer":"host","fault":"override-ignored-once","state":"x"}`} {
			if code, _ := adminSend(t, r.n, "POST", "/admin/v1/machine/host-fault", body); code/100 != 4 {
				t.Errorf("host-fault %s = %d, want a refusal", body, code)
			}
		}
	})
}

// bootIgnored is the mailbox item that records the target a boot ignored.
const bootIgnored = "boot-ignored"

// hostComplete is the state m's host completes its boot at.
func hostComplete(t *testing.T, m *machines.M) string {
	t.Helper()
	h, _ := hostOfM(t, m)
	return h.Complete
}
