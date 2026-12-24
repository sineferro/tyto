// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"errors"
	"fmt"
	"net"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/ingest/recorded"
	"github.com/sineferro/tyto/internal/testca"
	"github.com/sineferro/tyto/testing/admitted"
	"github.com/sineferro/tyto/testing/machines"
	"github.com/sineferro/tyto/testing/testkit"
)

// checkErr is Check's verdict on the start of a node of m modelled at bundle, with the switches on turned on in the capture.
func checkErr(t *testing.T, m *machines.M, bundle string, on ...string) error {
	t.Helper()
	return modelledCfg(t, m, bundle, on...).Check(t)
}

// startErr is what a start of that node says: nil when it starts.
func startErr(t *testing.T, m *machines.M, bundle string, on ...string) error {
	t.Helper()
	n, err := modelledCfg(t, m, bundle, on...).New(t, clock.NewDriven(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)))
	if err == nil {
		n.Close()
	}
	return err
}

// bound is what Bind says of a start already resolved: nil when its node binds.
func bound(t *testing.T, res *admission.Resolved) error {
	t.Helper()
	nodes, err := Bind(res, Config{RedfishAddr: testkit.Loopback(), AdminAddr: testkit.Loopback(),
		IPMIAddr: testkit.Loopback(), AdminToken: adminSecret},
		Replicas{Count: 1}, clock.NewDriven(epoch))
	for _, n := range nodes {
		n.Close()
	}
	return err
}

// A case that names a bundle alone starts the machine with the switches of its start there, as the roost starts it.
func TestCaseTakesStartSwitches(t *testing.T) {
	t.Parallel()
	m := machines.Named(t, "levels")
	if on := m.On(t, "b2"); len(on) == 0 {
		t.Fatal("the levels machine starts at b2 with no switches: the case below tests nothing")
	}
	if err := checkErr(t, m, "b2"); err != nil {
		t.Errorf("Check at b2: %v", err)
	}
}

// Check refuses what Bind refuses, and takes what Bind takes: the same start of a crafted roost goes to both, and each
// refusal is the same one.
func TestCheckAgreesWithBind(t *testing.T) {
	t.Parallel()
	agree := func(t *testing.T, res *admission.Resolved, resolveErr error) (checked error) {
		t.Helper()
		if resolveErr != nil {
			return resolveErr
		}
		checked, started := Check(res), bound(t, res)
		if refusalKind(checked) != refusalKind(started) || causeOf(checked) != causeOf(started) {
			t.Errorf("Check = %v (%s), Bind = %v (%s): want both to take it, or both to refuse it alike", checked,
				causeOf(checked), started, causeOf(started))
		}
		return checked
	}
	var mu sync.Mutex
	reached := map[admission.Kind]bool{}
	t.Run("crafted", func(t *testing.T) {
		for _, c := range machines.ModelCases() {
			t.Run(c.Name, func(t *testing.T) {
				t.Parallel()
				dir := machines.Crafted(t, c.Changes...)
				starts, err := machines.Starts(dir)
				if err != nil {
					t.Fatal(err)
				}
				refused := false
				for _, s := range starts {
					if s.Machine != c.Machine {
						continue
					}
					res, err := admitted.Resolved(dir, admission.For(s))
					if got := agree(t, res, err); got != nil {
						refused = true
						mu.Lock()
						reached[refusalKind(got)] = true
						mu.Unlock()
						if refusalKind(got) != admission.Kind(c.Refusal) {
							t.Errorf("at %s the start is refused as %q, want %q", s.Bundle, refusalKind(got), c.Refusal)
						}
					}
				}
				if refused != (c.Refusal != machines.Taken) {
					t.Errorf("a start of the machine is refused at some bundle: %v, want %v", refused,
						c.Refusal != machines.Taken)
				}
			})
		}
	})
	for _, k := range []machines.Refusal{machines.Model, machines.Writes, machines.Relays, machines.Join, machines.Templates} {
		if !reached[admission.Kind(k)] {
			t.Errorf("no crafted case reaches %q", k)
		}
	}
	t.Run("every start of the test roost is taken or refused alike", func(t *testing.T) {
		starts, err := machines.Starts("")
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range starts {
			res, err := admitted.Resolved("", admission.For(s))
			if got := agree(t, res, err); got != nil {
				t.Errorf("%v: %v", s, got)
			}
		}
	})
}

// A start that Resolve did not make is no start: Check and Bind refuse it, and a Resolved holds nothing a caller could set.
func TestCheckRefusesWhatResolveDidNotMake(t *testing.T) {
	t.Parallel()
	cfg := Config{RedfishAddr: testkit.Loopback(), AdminAddr: testkit.Loopback(),
		IPMIAddr: testkit.Loopback(), AdminToken: adminSecret}
	for name, res := range map[string]*admission.Resolved{"none": nil, "a zero one": {}} {
		if err := Check(res); !errors.Is(err, ErrConfig) {
			t.Errorf("%s: Check = %v, want ErrConfig", name, err)
		}
		if nodes, err := Bind(res, cfg, Replicas{Count: 1}, clock.NewDriven(epoch)); !errors.Is(err, ErrConfig) || nodes != nil {
			t.Errorf("%s: Bind = %v, %v, want ErrConfig", name, nodes, err)
		}
		if n, err := New(res, cfg, clock.NewDriven(epoch)); !errors.Is(err, ErrConfig) || n != nil {
			t.Errorf("%s: New = %v, %v, want ErrConfig", name, n, err)
		}
	}
	t.Run("one Resolve made is a start", func(t *testing.T) {
		res, err := rootCfg(t, testkit.Loopback()).resolved(t)
		if err != nil || Check(res) != nil || bound(t, res) != nil {
			t.Errorf("a resolved start is refused: %v", err)
		}
	})
	t.Run("a Resolved has no field a test could set", func(t *testing.T) {
		if typ := reflect.TypeFor[admission.Resolved](); slices.ContainsFunc(reflect.VisibleFields(typ),
			func(f reflect.StructField) bool { return f.IsExported() }) {
			t.Error("Resolved has an exported field")
		}
	})
}

// causeOf is the words of err's cause, which a refusal's own words leave out.
func causeOf(err error) string {
	if cause := errors.Unwrap(err); cause != nil {
		return cause.Error()
	}
	return ""
}

// recordsRig is the rig of a node of m modelled on its first bundle over its capture with the resources at drop left out
// and each record's headers changed by heads when it is given.
func recordsRig(t *testing.T, m *machines.M, drop []string, heads func([]importer.Record)) rig {
	t.Helper()
	x, err := m.Machine.Expand(nil)
	if err != nil {
		t.Fatal(err)
	}
	recs := slices.DeleteFunc(machines.Records(x), func(r importer.Record) bool { return slices.Contains(drop, r.Path) })
	if heads != nil {
		heads(recs)
	}
	cfg := modelledCfg(t, m, m.Bundles(t)[0])
	cfg.Capture = importedAs(t, dumped(t, recs), m.Machine.Family, cfg.Profiles)
	return cfg
}

// Check takes the capture it is given as the importer makes it of the machine's resources.
func TestCheckCaptured(t *testing.T) {
	m := machines.Named(t, "stage")
	if err := recordsRig(t, m, nil, nil).Check(t); err != nil {
		t.Fatalf("Check over the whole capture: %v", err)
	}
	for _, path := range []string{m.System() + "/Bios", m.System() + "/Oem/Synthetic/PostCode", m.System()} {
		t.Run("a capture without "+path+" is refused", func(t *testing.T) {
			if err := recordsRig(t, m, []string{path}, nil).Check(t); refusalKind(err) != admission.KindModel {
				t.Errorf("Check = %v, want the model refused", err)
			}
		})
	}
	t.Run("a capture whose answers tell no controller is the BMC's", func(t *testing.T) {
		bare := func(recs []importer.Record) {
			for i := range recs {
				recs[i].Headers = nil
			}
		}
		if err := recordsRig(t, m, nil, bare).Check(t); err != nil {
			t.Errorf("Check = %v", err)
		}
	})
	t.Run("a model Check builds is stopped, taken or refused", func(t *testing.T) {
		whole := recordsRig(t, m, nil, nil)
		refused := recordsRig(t, m, []string{m.System() + "/Oem/Synthetic/PostCode"}, nil)
		before := runtime.NumGoroutine()
		for range 5 {
			if err := whole.Check(t); err != nil {
				t.Fatal(err)
			}
			if err := refused.Check(t); refusalKind(err) != admission.KindModel {
				t.Fatalf("Check over a capture without its post code = %v", err)
			}
		}
		if left := runtime.NumGoroutine() - before; left > 3 {
			t.Errorf("%d goroutines left running by 10 checks", left)
		}
	})
}

// A modelled node that New refuses late, its machine made and its first life begun or not, leaves nothing running.
func TestNewRefusedStops(t *testing.T) {
	taken, err := net.Listen("tcp", testkit.Loopback())
	testkit.Must(t, err)
	defer taken.Close()
	ca, err := testca.New("deploy-a")
	testkit.Must(t, err)
	m := machines.Named(t, "uplevels")
	for name, c := range map[string]struct {
		edit func(*Config)
		want error
	}{
		"a test CA for a node that attests nothing": {func(c *Config) { c.TestCA = ca }, ErrTestCA},
		"a Redfish address that is taken":           {func(c *Config) { c.RedfishAddr = taken.Addr().String() }, ErrListen},
		"an admin address that is taken":            {func(c *Config) { c.AdminAddr = taken.Addr().String() }, ErrListen},
	} {
		t.Run(name, func(t *testing.T) {
			r := modelledCfg(t, m, m.Bundles(t)[0])
			res, err := r.resolved(t)
			testkit.Must(t, err)
			cfg := r.config()
			c.edit(&cfg)
			before := runtime.NumGoroutine()
			for range 10 {
				if n, err := New(res, cfg, clock.NewDriven(epoch)); n != nil || !errors.Is(err, c.want) {
					t.Fatalf("New = %v, %v; want %v", n, err, c.want)
				}
			}
			for late := time.After(failsafe); runtime.NumGoroutine() > before; runtime.Gosched() {
				select {
				case <-late:
					t.Fatalf("%d goroutines left running by 10 refused nodes", runtime.NumGoroutine()-before)
				default:
				}
			}
		})
	}
}

// A capture the relayed controller's head tells from the BMC's, a family whose relays are missing, and a model that
// would refuse: the relay is refused first, as a node refuses it.
func TestCheckRefusesTheRelayFirst(t *testing.T) {
	t.Parallel()
	for _, c := range machines.ModelCases() {
		if !strings.Contains(c.Name, "the relay is refused first") {
			continue
		}
		ms, err := machines.Of(machines.Crafted(t, c.Changes...))
		if err != nil {
			t.Fatal(err)
		}
		m := ms[slices.IndexFunc(ms, func(m *machines.M) bool { return m.Name == c.Machine })]
		if err := checkErr(t, m, m.Bundles(t)[0]); refusalKind(err) != admission.KindRelays {
			t.Errorf("Check = %v, want the relays refused and not the model", err)
		}
		return
	}
	t.Fatal("no such case")
}

// A relayed controller whose stored settings are named by pointer keeps what a client writes at them, over the paths its
// own capture holds: the write is taken and the bytes served after it are the written ones, and another property is
// refused as before. A snapshot holds the write, so a restore brings it back.
func TestRelayedStoredPointers(t *testing.T) {
	t.Parallel()
	m, dimm := pointedRelay(t)
	bundle := m.Bundles(t)[0]
	if err := errors.Join(startErr(t, m, bundle), checkErr(t, m, bundle)); err != nil {
		t.Fatal(err)
	}
	r := modelServed(t, modelledCfg(t, m, bundle))
	if got := servedLiteral(t, r, dimm, "/CapacityMiB"); got != "1024" {
		t.Fatalf("CapacityMiB is %s before the write, want 1024", got)
	}
	if got := r.fetch(t, "PATCH", dimm, `{"CapacityMiB":2048}`); got.Status/100 != 2 {
		t.Fatalf("PATCH of the pointed property = %d %s, want it taken", got.Status, got.Body)
	}
	if got := servedLiteral(t, r, dimm, "/CapacityMiB"); got != "2048" {
		t.Errorf("CapacityMiB is %s after the write, want 2048", got)
	}
	if got := r.fetch(t, "PATCH", dimm, `{"Name":"x"}`); got.Status/100 == 2 {
		t.Errorf("PATCH of a property no pointer names = %d, want it refused", got.Status)
	}
	if got := servedLiteral(t, r, dimm, "/Name"); got != `"Dimm"` {
		t.Errorf("Name is %s, want it unchanged", got)
	}
	snap := snapshotOf(t, r.n)
	if got := r.fetch(t, "PATCH", dimm, `{"CapacityMiB":4096}`); got.Status/100 != 2 {
		t.Fatalf("PATCH after the snapshot = %d %s, want it taken", got.Status, got.Body)
	}
	if code, body := adminSend(t, r.n, "POST", "/admin/v1/restore", snap); code != 204 {
		t.Fatalf("restore = %d %s", code, body)
	}
	if got := servedLiteral(t, r, dimm, "/CapacityMiB"); got != "2048" {
		t.Errorf("CapacityMiB is %s after the restore, want the 2048 the snapshot holds", got)
	}
}

// pointedRelay is the relay machine with its relayed controller's memory module writable at CapacityMiB, a stored
// setting named by pointer, and the module's path.
func pointedRelay(t *testing.T) (*machines.M, string) {
	t.Helper()
	const dimm = "/redfish/v1/Systems/Board_0/Memory/Dimm_0"
	return craftedRelay(t,
		machines.Replace("platforms/relay/controllers/satellite/L1.yaml", "{resources: ["+dimm+"]}",
			"{pointers: [{pointer: /CapacityMiB, kind: number}]}"),
		machines.Replace("machines/relay.yaml", "    path: "+dimm+"\n    style: relay\n    allow: GET\n",
			"    path: "+dimm+"\n    style: relay\n    allow: GET, PATCH\n")), dimm
}

// craftedRelay is the relay machine of a test roost made with changes.
func craftedRelay(t *testing.T, changes ...machines.Change) *machines.M {
	t.Helper()
	ms, err := machines.Of(machines.Crafted(t, changes...))
	if err != nil {
		t.Fatal(err)
	}
	return ms[slices.IndexFunc(ms, func(m *machines.M) bool { return m.Name == "relay" })]
}

// Only a family that gives no form for a write is the writes refusal: any other failure of a controller to build is no
// refusal at all, and is left as the controller reports it.
func TestControllerFailureIsNoRefusal(t *testing.T) {
	t.Parallel()
	m := machines.Named(t, "plain")
	started := func(accounts int) error {
		cfg := capturedCfg(t, m)
		cfg.Accounts = nil
		for i := range accounts {
			cfg.Accounts = append(cfg.Accounts, controller.Account{UserName: fmt.Sprintf("user%d", i), Password: "pw",
				RoleID: replayAccount.RoleID})
		}
		n, err := cfg.New(t, clock.NewDriven(epoch))
		if err == nil {
			n.Close()
		}
		return err
	}
	if err := started(controller.MaxAccounts); err != nil {
		t.Fatalf("New with %d accounts = %v, want it to start", controller.MaxAccounts, err)
	}
	if err := started(controller.MaxAccounts + 1); err == nil || refusalKind(err) != "other" {
		t.Errorf("New with %d accounts = %v, want an error that is no refusal", controller.MaxAccounts+1, err)
	}
}

// A model reads the bodies the capture holds, not copies of them, so that a start of a large capture holds it once.
func TestInputsShareTheCapture(t *testing.T) {
	t.Parallel()
	m := machines.Named(t, "relay")
	res, err := modelledCfg(t, m, m.Bundles(t)[0]).resolved(t)
	if err != nil {
		t.Fatal(err)
	}
	held := map[string]*byte{}
	for r := range res.Store().Lent() {
		held[r.Path] = &r.Body[0]
	}
	in := inputsOf(res, recorded.New(res.Store())).Resources
	if len(in) == 0 {
		t.Fatal("the model reads nothing: the case below tests nothing")
	}
	for _, r := range in {
		if &r.Body[0] != held[r.Path] {
			t.Errorf("%s: the model reads a copy of the body", r.Path)
		}
	}
}
