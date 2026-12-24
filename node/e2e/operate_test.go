// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"fmt"
	"path"
	"strings"
	"testing"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/scenario"
)

// A snapshot holds the accounts, so a restore brings back a changed password and leaves no other standing.
func TestSnapshotAccounts(t *testing.T) {
	t.Parallel()
	machines.Each(t, []string{machines.Platform, "relay"}, func(t *testing.T, m *machines.M) {
		account := path.Dir(m.Path("ManagerAccount", 0)) + "/1" // the node's own account, beside the capture's
		r := firstModelled(t, m)
		if got := r.Fetch(t, "PATCH", account, `{"Password":"changed-pw-4567"}`); got.Status/100 != 2 {
			t.Fatalf("PATCH the password = %d %s", got.Status, got.Body)
		}
		snap := snapshotOf(t, r.n)
		if !strings.Contains(snap, `"accounts":[`) || strings.Contains(snap, "changed-pw-4567") {
			t.Fatalf("snapshot %.600s, want the accounts by digest alone", snap)
		}
		changed := *r
		changed.Account.Password = "changed-pw-4567"
		if got := changed.Fetch(t, "PATCH", account, `{"Password":"third-pw-8901"}`); got.Status/100 != 2 {
			t.Fatalf("PATCH again = %d %s", got.Status, got.Body)
		}
		if code, body := adminSend(t, r.n, "POST", "/admin/v1/restore", snap); code != 204 {
			t.Fatalf("restore = %d %s", code, body)
		}
		if got := changed.Fetch(t, "GET", m.System()); got.Status != 200 {
			t.Errorf("after the restore the snapshot's password reads %d, want 200", got.Status)
		}
		for _, pw := range []string{replayAccount.Password, "third-pw-8901"} {
			other := *r
			other.Account.Password = pw
			if got := other.Fetch(t, "GET", m.System()); got.Status != 401 {
				t.Errorf("after the restore %s reads %d, want 401", pw, got.Status)
			}
		}
	})
}

func TestOperatorActs(t *testing.T) {
	t.Parallel()
	m := machines.Named(t, "levels")
	t.Run("T-MODEL-249", func(t *testing.T) {
		t.Run("every act documents exactly one success, and the engine's own act is among them", func(t *testing.T) {
			var found bool
			for _, a := range operator.Acts() {
				var wins []int
				for _, c := range a.Statuses {
					if c/100 == 2 {
						wins = append(wins, c)
					}
				}
				if len(wins) != 1 || wins[0] != a.Success {
					t.Errorf("%s documents %v with a success of %d, want exactly one 2xx", a.Name, a.Statuses, a.Success)
				}
				found = found || a.Name == scenario.ClockAdvance
			}
			if !found {
				t.Errorf("%s is no act of the operator API", scenario.ClockAdvance)
			}
		})
		t.Run("a node serves each act at the method and path its table gives", func(t *testing.T) {
			s := servedMachine(t, m, bundleStep{Bundle: "b1"}, epoch)
			for _, a := range operator.Acts() {
				if code, _ := adminSend(t, s.r.n, a.Method, a.Path, `{}`); code != 400 {
					t.Errorf("%s %s with an empty body = %d; want 400, not a route it lacks", a.Method, a.Path, code)
				}
			}
		})
		t.Run("a node that replays holds no machine act", func(t *testing.T) {
			n := replayNode(t, sessionCapture(300), clock.NewDriven(epoch), nil)
			if code, _ := adminSend(t, n, "POST", "/admin/v1/machine/button", `{"computer":"host"}`); code != 404 {
				t.Errorf("a machine act on a replay node = %d, want 404", code)
			}
		})
	})
}

// storedOffset is the machine with stored settings, served modelled on its first bundle, and the manager whose offset the
// platform keeps as written.
func storedOffset(t *testing.T) (r *replay, manager string) {
	t.Helper()
	m := machines.Named(t, "stored")
	return firstModelled(t, m), m.Manager()
}

func TestStoreRoundTrip(t *testing.T) {
	t.Parallel()
	restored := func(t *testing.T, r *replay) {
		t.Helper()
		snap := snapshotOf(t, r.n)
		if code, body := adminSend(t, r.n, "POST", "/admin/v1/restore", snap); code != 204 {
			t.Fatalf("the node's own snapshot restores %d %s, want 204", code, body)
		}
	}
	t.Run("a snapshot taken after a stored setting restores whole", func(t *testing.T) {
		r, manager := storedOffset(t)
		if got := r.Fetch(t, "PATCH", manager, `{"DateTimeLocalOffset":"+04:00"}`); got.Status/100 != 2 {
			t.Fatalf("PATCH = %d %s", got.Status, got.Body)
		}
		restored(t, r)
		if got := servedLiteral(t, r, manager, "/DateTimeLocalOffset"); got != `"+04:00"` {
			t.Errorf("after the restore the offset reads %s", got)
		}
	})
	t.Run("a snapshot taken after a virtual media insert restores whole", func(t *testing.T) {
		m := machines.Named(t, "media")
		r := firstModelled(t, m)
		slot := m.Path("VirtualMedia", 0)
		const image = "http://192.0.2.9/a.iso"
		body := `{"Image":"` + image + `","TransferProtocolType":"HTTP"}`
		if got := r.Fetch(t, "POST", slot+"/Actions/VirtualMedia.InsertMedia", body); got.Status/100 != 2 {
			t.Fatalf("insert = %d %s", got.Status, got.Body)
		}
		restored(t, r)
		if got := servedLiteral(t, r, slot, "/Image"); got != `"`+image+`"` {
			t.Errorf("after the restore the slot's image reads %s", got)
		}
	})
}

// TestControllerResetActivatesFirmware pins that an operator's reset of a controller activates the firmware its
// platform realises by a controller reset, and only that one controller's.
func TestControllerResetActivatesFirmware(t *testing.T) {
	t.Parallel()
	machines.Each(t, []string{machines.Platform, "relay"}, func(t *testing.T, m *machines.M) {
		pl := m.PlatformAt(t, m.Bundles(t)[0])
		r := firstModelled(t, m)
		bmc := componentOf(t, pl, "bmc")
		image := pl.Hardware.Components[bmc].Firmware[0]
		accel, _ := machines.Replaceable(t, pl)
		accelImage := pl.Hardware.Components[accel].Firmware[0]
		operated(t, r.n, "firmware", fmt.Sprintf(`{"component":%q,"firmware":%q,"slot":"pending","version":"7.7"}`, bmc, image))
		operated(t, r.n, "firmware", fmt.Sprintf(`{"component":%q,"firmware":%q,"slot":"pending","version":"8.8"}`, accel,
			accelImage))
		if code, body := adminSend(t, r.n, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`); code != 204 {
			t.Fatalf("reset of the BMC = %d %s", code, body)
		}
		if v := machineAt(t, r.n, machine.Slot(bmc, image, machine.Active)); v.Text != "7.7" {
			t.Errorf("the BMC's image holds %+v after its reset, want the written version active", v)
		}
		if v := machineAt(t, r.n, machine.Slot(bmc, image, machine.Pending)); v.Text != "" {
			t.Errorf("the BMC's pending slot holds %+v after its reset, want it empty", v)
		}
		if v := machineAt(t, r.n, machine.Slot(accel, accelImage, machine.Pending)); v.Text != "8.8" {
			t.Errorf("the accelerator's pending image holds %+v, want it kept: its reset is an AC cycle", v)
		}
	})
}
