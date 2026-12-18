// SPDX-License-Identifier: BSD-3-Clause

package serve

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/node"
	"github.com/sineferro/tyto/roost"
	"github.com/sineferro/tyto/testing/machines"
	"github.com/sineferro/tyto/testing/testkit"
)

// holding is tyto's own roost with the capture of each of the machines' trees taken from a sanitized capture of the roost
// named after the machine, the crawl of the machine, and the machine gone.
func holding(t *testing.T, names ...string) string {
	t.Helper()
	var changes []machines.Change
	for _, n := range names {
		changes = append(changes, machines.Captured(n, n+"cap", "plain"),
			machines.Replace(setOf(n), "captures: [{machine: "+n+"}]", "captures: [{sanitized: "+n+"cap}]"),
			machines.Remove("machines/"+n+".yaml"))
	}
	return machines.Crafted(t, changes...)
}

func setOf(tree string) string { return "platforms/" + tree + "/controllers/bmc/L1.yaml" }

func TestCheckRoostSanitized(t *testing.T) {
	t.Run("T-MODEL-242", func(t *testing.T) {
		t.Run("a roost whose sanitized capture is held is checked in silence", func(t *testing.T) {
			absent, err := CheckRoost(holding(t, "stage"))
			if err != nil || len(absent) != 0 {
				t.Errorf("CheckRoost = %v, %v; want it taken, nothing absent", absent, err)
			}
		})
		absentRoost := func(t *testing.T, more ...machines.Change) string {
			t.Helper()
			dir := holding(t, "stage")
			if err := os.RemoveAll(filepath.Join(dir, "captures", "sanitized", "stagecap")); err != nil {
				t.Fatal(err)
			}
			for _, c := range more {
				if err := c(dir); err != nil {
					t.Fatal(err)
				}
			}
			return dir
		}
		t.Run("a capture the checkout does not hold is listed by its set, and the roost is taken", func(t *testing.T) {
			absent, err := CheckRoost(absentRoost(t))
			if want := []string{setOf("stage") + " names a capture this checkout does not hold"}; err != nil ||
				!slices.Equal(absent, want) {
				t.Errorf("CheckRoost = %v, %v; want %v listed and no error", absent, err, want)
			}
		})
		t.Run("serving it is refused as a capture the roost lacks", func(t *testing.T) {
			r, err := roost.Open(absentRoost(t))
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			_, err = admission.Resolve(r, admission.Request{Platform: "stage"})
			if !refusedAs(err, admission.KindCapture) || !errors.Is(err, importer.ErrAbsent) {
				t.Errorf("Resolve = %v, want a refusal of the capture, absent", err)
			}
		})
		t.Run("a failure of another set, checked after the absent one, still ends the check", func(t *testing.T) {
			absent, err := CheckRoost(absentRoost(t, machines.NoBMC("stored")...))
			if !refusedAs(err, admission.KindTemplates) || !strings.HasPrefix(err.Error(), "platforms/stored is refused") ||
				len(absent) != 0 {
				t.Errorf("CheckRoost = %v, %v; want the stored tree refused", absent, err)
			}
		})
		t.Run("a failure of the same set beside its absent capture ends the check, naming the set", func(t *testing.T) {
			dir := absentRoost(t, machines.Replace(setOf("stage"), "captures: [{sanitized: stagecap}]",
				"captures: [{sanitized: stagecap, defects: [{path: /etc/passwd, breaks: duplicate-name}]}]"))
			absent, err := CheckRoost(dir)
			if !refusedAs(err, admission.KindCapture) || errors.Is(err, importer.ErrAbsent) ||
				!strings.HasPrefix(err.Error(), setOf("stage")+" is refused") || len(absent) != 0 {
				t.Errorf("CheckRoost = %v, %v; want the declaration at %s refused", absent, err, setOf("stage"))
			}
		})
		t.Run("serving its tree with a capture directory in the capture's place is taken", func(t *testing.T) {
			dir := holding(t, "stage")
			replay := filepath.Join(t.TempDir(), "stagecap")
			if err := os.Rename(filepath.Join(dir, "captures", "sanitized", "stagecap"), replay); err != nil {
				t.Fatal(err)
			}
			launched(t, replay, "--replay", "x", "--roost", dir, "--platform", "stage", "--family", "plain", "--addr",
				testkit.Loopback(), "--admin-addr", testkit.Loopback())
			if code, _, stderr := ranServe(t, "", "--roost", dir, "--platform", "stage", "--family", "plain", "--addr",
				testkit.Loopback(), "--admin-addr", testkit.Loopback()); code == 0 || !strings.Contains(stderr, "capture") {
				t.Errorf("serving the tree alone exits %d (stderr %q), want it refused", code, stderr)
			}
		})
	})
}

// A start of a sanitized capture the platform cannot model is refused naming its tree's bundle and the capture, and why
// in fixed words: the row of a set that refused it, by its index and file.
func TestCheckRoostUnmodelled(t *testing.T) {
	t.Run("T-ROOST-102", func(t *testing.T) {
		const where = "platforms/stage/bundles/b1.yaml with the capture stagecap is refused: " +
			"the platform cannot model the capture: "
		const power = `  - {at: "/redfish/v1/Systems/1#/PowerState", source: host.power}` + "\n"
		for _, c := range []struct {
			name, rows, want string
		}{
			{"a row of a set that matches no place of the capture", power +
				`  - {at: "/redfish/v1/Systems/1#/Zq9canary", source: "q:zq9canary"}` + "\n",
				"row 1 of controllers/bmc/L1.yaml matches no captured place"},
		} {
			t.Run(c.name, func(t *testing.T) {
				dir := holding(t, "stage")
				if err := machines.Replace(setOf("stage"), "stated:\n"+power, "stated:\n"+c.rows)(dir); err != nil {
					t.Fatal(err)
				}
				_, err := CheckRoost(dir)
				if !refusedAs(err, admission.KindModel) || err.Error() != where+c.want {
					t.Errorf("CheckRoost = %v, want %q", err, where+c.want)
				}
			})
		}
	})
}

func TestCheckRoostBudget(t *testing.T) {
	dir := holding(t, "boot", "stage")
	var total int64
	for _, n := range []string{"boot", "stage"} {
		r, err := roost.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		_, rep, err := importer.ImportRoot(r.Dir(), n+"cap", importer.Options{})
		r.Close()
		if err != nil || rep.Read == 0 {
			t.Fatalf("ImportRoot of %s = %v, read %d", n, err, rep.Read)
		}
		total += rep.Read
	}
	was := checkCaptureBytes
	t.Cleanup(func() { checkCaptureBytes = was })
	t.Run("captures read within the budget together are taken", func(t *testing.T) {
		checkCaptureBytes = total
		if absent, err := CheckRoost(dir); err != nil || len(absent) != 0 {
			t.Errorf("CheckRoost = %v, %v with exactly the bytes of both", absent, err)
		}
	})
	t.Run("a budget that holds each alone and not both refuses the later, in fixed words", func(t *testing.T) {
		checkCaptureBytes = total - 1
		const want = "platforms/stage/controllers/bmc/L1.yaml is refused: the capture it names is missing or " +
			"refused: importer: the input passes a limit"
		if _, err := CheckRoost(dir); err == nil || err.Error() != want {
			t.Errorf("CheckRoost = %v, want %q", err, want)
		}
	})
}

// A system the capture holds as a declared defect is no system of the inventory: its serial is not read out of it.
func TestInventoryDefect(t *testing.T) {
	t.Parallel()
	const defectAt = "/redfish/v1/Systems/9"
	text := `{"@odata.type":"#ComputerSystem.v1_29_0.ComputerSystem","Name":"a","Name":"b","SerialNumber":"DEFECT9"}`
	dir := machines.Crafted(t, machines.Replace("machines/stage.yaml", "  - path: /redfish/v1/Systems\n",
		"  - path: "+defectAt+"\n    style: bmc\n    allow: GET\n    contentType: application/json\n    text: '"+text+"'\n"+
			"  - path: /redfish/v1/Systems\n"),
		machines.Replace(setOf("stage"), "captures: [{machine: stage}]",
			"captures: [{machine: stage, defects: [{path: \""+defectAt+"\", breaks: duplicate-name}]}]"))
	r, err := roost.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	res, err := admission.Resolve(r, admission.Request{Platform: "stage"})
	if err != nil {
		t.Fatalf("Resolve = %v", err)
	}
	a := controller.Account{UserName: "admin", Password: "inventory-test-password", RoleID: "Administrator"}
	nodes, err := node.Bind(res, node.Config{RedfishAddr: testkit.Loopback(), AdminAddr: testkit.Loopback(),
		IPMIAddr: testkit.Loopback(), AdminToken: strings.Repeat("t", 32), Seed: []byte("inventory"),
		Accounts: []controller.Account{a}},
		node.Replicas{Count: 1}, clock.NewDriven(time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)))
	if err != nil {
		t.Fatal(err)
	}
	defer closed(nodes)
	got := inventory(nodes[0], 1, a).Systems
	if len(got) == 0 || slices.ContainsFunc(got, func(s system) bool { return s.Path == defectAt }) {
		t.Errorf("the inventory lists systems %+v, want the strict ones and not %s", got, defectAt)
	}
}
