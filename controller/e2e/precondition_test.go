// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"testing"

	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
)

// stale is the precondition form of the tests: a status no other form of either family gives.
var stale = refusalOf(412, profile.Redfish, "PreconditionFailed")

// tagged is the write tree with the first system tagged as a read gives it, and the manager whose reset restarts the
// controller, advertising one type that is no restart.
func tagged() captured {
	tree := writeTree()
	res := tree[sys1]
	res.Header = append(res.Header, wire.Header{Name: "ETag", Value: `"t1"`})
	tree[sys1] = res
	tree[managerAt] = allowing("GET, PATCH", `{"@odata.id":"`+managerAt+`","Actions":{"#Manager.Reset":{"target":"`+
		managerResetAt+`","ResetType@Redfish.AllowableValues":["GracefulRestart","ForceRestart","ForceOff"]}}}`)
	return tree
}

const (
	managerAt      = "/redfish/v1/Managers/1"
	managerResetAt = managerAt + "/Actions/Manager.Reset"
)

func TestPrecondition(t *testing.T) {
	for _, f := range families {
		t.Run("a PATCH under the tag a read gives is applied, under another refused and nothing changed "+f.name,
			func(t *testing.T) {
				w := writeRigOn(t, f, tagged(), preconditioned(t, stale))
				body := `{"AssetTag":"x"}`
				ifMatch := func(tag string) []wire.Header {
					return []wire.Header{basicFor(admin), {Name: "If-Match", Value: tag}}
				}
				w.wantRefusal("an older tag", w.write("PATCH", sys1, body, ifMatch(`"t0"`)...), stale)
				w.wantRefusal("an older tag on no member of an object", w.write("PATCH", sys1, `{"Boot":{}}`, ifMatch(`"t0"`)...),
					stale)
				w.wantRefusal("a list of older tags", w.write("PATCH", sys1, body, ifMatch(`"t0", W/"t2"`)...), stale)
				w.wantStore("after the stale writes")
				lines := []wire.Header{basicFor(admin), {Name: "If-Match", Value: `"t0"`}, {Name: "If-Match", Value: `"t2"`}}
				w.wantRefusal("two lines of older tags", w.write("PATCH", sys1, body, lines...), stale)
				first := []wire.Header{basicFor(admin), {Name: "If-Match", Value: `"t1"`}, {Name: "If-Match", Value: `"t0"`}}
				if got := w.write("PATCH", sys1, body, first...); got.Status != f.forms.Done.V.Status {
					t.Errorf("If-Match lines naming the current tag first = %d %s, want applied", got.Status, got.Body)
				}
				for _, tag := range []string{`"t1"`, `W/"t1"`, `"t0", "t1"`, "*"} {
					if got := w.write("PATCH", sys1, body, ifMatch(tag)...); got.Status != f.forms.Done.V.Status {
						t.Errorf("If-Match %s = %d %s, want applied", tag, got.Status, got.Body)
					}
				}
				if got := w.write("PATCH", syslog, `{"EnableSyslog":true}`, ifMatch(`"any"`)...); got.Status !=
					f.forms.Done.V.Status {
					t.Errorf("If-Match on a resource served with no tag = %d %s, want applied", got.Status, got.Body)
				}
			})
		t.Run("a family with no precondition form takes If-Match as it comes "+f.name, func(t *testing.T) {
			w := writeRigOn(t, f, tagged())
			got := w.write("PATCH", sys1, `{"AssetTag":"x"}`, basicFor(admin), wire.Header{Name: "If-Match", Value: `"t0"`})
			if got.Status != f.forms.Done.V.Status {
				t.Errorf("a stale tag = %d %s, want applied", got.Status, got.Body)
			}
		})
	}
}

func TestManagerReset(t *testing.T) {
	for _, f := range families {
		t.Run("a restart is answered, then nothing until the boot ends, sessions gone "+f.name, func(t *testing.T) {
			w := writeRigOn(t, f, tagged(), managing(t, managerAt))
			token, _ := w.login(admin)
			if got := w.write("POST", managerResetAt, `{"ResetType":"GracefulRestart"}`); got.Status !=
				f.forms.Done.V.Status || got.Unanswered {
				t.Fatalf("the reset = %+v, want the family's done form", got)
			}
			if got := w.do("GET", sys1, "", basicFor(admin)); !got.Unanswered || got.Status != 0 {
				t.Errorf("a read during the boot = %d, want no answer", got.Status)
			}
			w.after(bootPause - 1)
			if got := w.do("GET", sys1, "", basicFor(admin)); !got.Unanswered {
				t.Errorf("a read just before the boot ends = %d, want no answer", got.Status)
			}
			w.after(1)
			if got := w.do("GET", sys1, "", basicFor(admin)); got.Unanswered || got.Status != 200 {
				t.Errorf("a read once booted = %d unanswered %v, want 200", got.Status, got.Unanswered)
			}
			if got := w.do("GET", sys1, "", bearing(token)); got.Status != f.rules.Unauthorized.Status {
				t.Errorf("the token from before the reset = %d, want refused", got.Status)
			}
			w.wantUnmodelled("after the restart")
		})
		t.Run("a restore leaves a controller down after its reset answering "+f.name, func(t *testing.T) {
			w := writeRigOn(t, f, tagged(), managing(t, managerAt))
			saved := w.sim.Save()
			w.write("POST", managerResetAt, `{"ResetType":"ForceRestart"}`)
			if got := w.do("GET", sys1, "", basicFor(admin)); !got.Unanswered {
				t.Fatalf("a read after the reset = %d, want none", got.Status)
			}
			testkit.Must(t, w.sim.Restore(saved))
			if got := w.do("GET", sys1, "", basicFor(admin)); got.Unanswered || got.Status != 200 {
				t.Errorf("a read after the restore = %d unanswered %v, want 200", got.Status, got.Unanswered)
			}
		})
		t.Run("a type not advertised refused, one that is no restart listed, the service up "+f.name, func(t *testing.T) {
			w := writeRigOn(t, f, tagged(), managing(t, managerAt))
			w.wantRefusal("an unadvertised type", w.write("POST", managerResetAt, `{"ResetType":"PowerCycle"}`),
				f.forms.NotInList,
				"PowerCycle", "ResetType")
			w.wantRefusal("a list", w.write("POST", managerResetAt, `{"ResetType":["GracefulRestart"]}`), f.forms.TypeError,
				`["GracefulRestart"]`, "ResetType")
			w.wantRefusal("no type", w.write("POST", managerResetAt, `{"Other":"x"}`), f.forms.Malformed)
			w.wantRefusal("a type no restart", w.write("POST", managerResetAt, `{"ResetType":"ForceOff"}`),
				f.forms.Unsupported)
			w.wantUnmodelled("after the refusals", controller.UnmodelledWrite{Method: "POST", Path: managerResetAt,
				Property: "ResetType", Count: 1})
			if got := w.do("GET", sys1, "", basicFor(admin)); got.Unanswered || got.Status != 200 {
				t.Errorf("a read after the refused resets = %d, want the service up", got.Status)
			}
		})
		t.Run("a manager advertising no types restarts by either restart, and no system reset is taken as one "+f.name,
			func(t *testing.T) {
				tree := tagged()
				tree[managerAt] = allowing("GET", `{"@odata.id":"`+managerAt+`","Actions":{"#Manager.Reset":{"target":"`+
					managerResetAt+`"}}}`)
				w := writeRigOn(t, f, tree, managing(t, managerAt))
				w.wantRefusal("a system reset its system advertises no types for", w.write("POST", reset3,
					resetBody("GracefulRestart")), f.forms.NotInList, "GracefulRestart", "ResetType")
				w.wantDone("a restart of a manager advertising none", w.write("POST", managerResetAt,
					`{"ResetType":"ForceRestart"}`))
				w.wantDown("a read after the restart", w.do("GET", sys1, "", basicFor(admin)))
			})
		t.Run("a reset in lockdown is refused in the lockdown form, the service up "+f.name, func(t *testing.T) {
			w := writeRigOn(t, f, tagged(), managing(t, managerAt))
			w.sim.Lockdown(true)
			w.wantRefusal("a reset in lockdown", w.write("POST", managerResetAt, `{"ResetType":"GracefulRestart"}`),
				f.forms.Lockdown)
			if got := w.do("GET", sys1, "", basicFor(admin)); got.Unanswered || got.Status != 200 {
				t.Errorf("a read after the refused reset = %d, want the service up", got.Status)
			}
		})
		t.Run("a controller with no manager named takes the reset as any other action "+f.name, func(t *testing.T) {
			w := writeRigOn(t, f, tagged())
			got := w.write("POST", managerResetAt, `{"ResetType":"GracefulRestart"}`)
			if got.Status == f.forms.Done.V.Status || got.Unanswered {
				t.Errorf("the reset = %d, want it refused as an action no family carries out", got.Status)
			}
			if r := w.do("GET", sys1, "", basicFor(admin)); r.Unanswered {
				t.Error("the controller went down")
			}
		})
	}
}

func TestStorable(t *testing.T) {
	t.Run("a controller keeps what its rules store or an action keeps, nothing read-only, bound or unjudged", func(t *testing.T) {
		ws := writesWith(formsA, &recBinder{})
		ws.Properties = map[controller.Place]controller.WriteRule{
			{Path: syslog, Pointer: "/A"}: {Class: controller.WriteStored},
			{Path: syslog, Pointer: "/B"}: {Class: controller.WriteActed},
			{Path: syslog, Pointer: "/C"}: {Class: controller.WriteBound},
			{Path: syslog, Pointer: "/D"}: {Class: controller.WriteStored, ReadOnly: true},
			{Path: syslog, Pointer: "/E"}: {Class: controller.WriteEffect},
		}
		w := writeRigOn(t, families[0], writeTree(), controller.WithWrites(ws))
		if got := w.sim.Storable(); got != 2 {
			t.Errorf("%d storable places, want the stored and the acted", got)
		}
	})
	t.Run("a controller that judges no writes keeps nothing", func(t *testing.T) {
		if got := rigged(t, rulesA, treeWith(1), "seed-storable").sim.Storable(); got != 0 {
			t.Errorf("%d storable places with no writes", got)
		}
	})
}
