// SPDX-License-Identifier: BSD-3-Clause

package capability_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/libhootl/redfish"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/build"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/capability"
	"github.com/sineferro/tyto/controller/update"
	"github.com/sineferro/tyto/machine"
)

var epoch = time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)

// The host's POST, as the rig walks it, and how long it takes to power on.
const (
	cpuInit  = "PrimaryProcessorInitializationStarted"
	complete = "SystemHardwareInitializationComplete"
	powerOn  = time.Second
)

var (
	postSteps = []machine.Step{{State: cpuInit, For: 2 * time.Second},
		{State: "MemoryInitializationStarted", For: 3 * time.Second}, {State: complete}}
	operator = machine.Source{Kind: machine.Operator}

	admin  = controller.Account{UserName: "admin-a", Password: "pw-a-01234", RoleID: "Administrator"}
	oper   = controller.Account{UserName: "oper-b", Password: "pw-b-56789", RoleID: "Operator"}
	reader = controller.Account{UserName: "reader-c", Password: "pw-c-24680", RoleID: "ReadOnly"}
)

// bmc is a roost machine's BMC with the capabilities its platform tree names, on a machine whose host is off.
type bmc struct {
	t         *testing.T
	clk       *clock.Driven
	m         *machine.Core
	sim       *controller.Sim
	errs      profile.Writes
	forbidden int
	mach      *machines.M
	caps      platform.Capabilities
	system    string
	tree      *build.Tree
	set       *capability.Set
	enums     map[string][]string
}

// enumsOf are the values the staged settings list for the attributes they enumerate.
func enumsOf(c platform.Capabilities) map[string][]string {
	if c.StagedSettings == nil {
		return nil
	}
	return c.StagedSettings.Enumerations
}

// tuning changes the capabilities a rig runs, where a case needs a parameter its machine does not give.
type tuning func(*platform.Capabilities)

// served is a machine's tree as its BMC answers a read: each body as its controller heads it, and each failure.
type served struct{ tree *build.Tree }

// draws gives the heads their seeded values: none matter to a case, only that they are there.
type draws struct{}

func (draws) Draw(string, string) int            { return 0 }
func (draws) Hex(_, _ string, digits int) string { return strings.Repeat("0", digits) }

func (s served) Captured(p string) (controller.Resource, bool) {
	if body, ok := s.tree.Files[p]; ok {
		var hs []wire.Header
		for _, h := range s.tree.Head(p, body, epoch, draws{}) {
			hs = append(hs, wire.Header{Name: h[0], Value: h[1]})
		}
		return controller.Resource{Status: 200, Header: hs, Body: body}, true
	}
	for _, f := range s.tree.Failing {
		if f.Path == p {
			return controller.Resource{Status: f.Status, Body: f.Body,
				Header: []wire.Header{{Name: "Content-Type", Value: "application/json"}}}, true
		}
	}
	return controller.Resource{}, false
}

func (served) Query(string, string) (controller.Resource, bool) { return controller.Resource{}, false }
func (served) Example(profile.Form) (controller.Resource, bool) { return controller.Resource{}, false }
func (served) Head() []wire.Header {
	return []wire.Header{{Name: "Content-Type", Value: "application/json"}}
}

// bmcOf is machine mach's BMC at its platform tree's first bundle, its host off, the capabilities tuned as asked.
func bmcOf(t *testing.T, mach *machines.M, tune ...tuning) *bmc {
	t.Helper()
	return bmcAt(t, mach, mach.Bundles(t)[0], tune...)
}

// bmcAt is bmcOf at bundle.
func bmcAt(t *testing.T, mach *machines.M, bundle string, tune ...tuning) *bmc {
	t.Helper()
	pl, table := mach.PlatformAt(t, bundle), mach.Families(t)
	tree := mach.Tree(t)
	set := pl.Sets["bmc"]
	computer := pl.Hardware.Wiring["bmc"].Power
	hosts := map[string]machine.Host{computer: {Post: postSteps, Complete: complete, OS: machine.OSHonours}}
	var restore []machine.Command
	for id, src := range pl.Hardware.Power.Sources {
		if src.External {
			restore = append(restore, machine.Command{From: machine.Source{Kind: machine.Operator},
				Act: machine.Feed{Feed: id, On: true}})
		}
	}
	state, _, err := machine.Settle(machine.Config{SKU: pl.Hardware.SKU, Hardware: &pl.Hardware, Hosts: hosts, History: 1 << 12},
		restore)
	if err != nil {
		t.Fatal(err)
	}
	valid := func(text string) machine.Value { return machine.Value{Text: text, Validity: machine.Valid} }
	state[statekey.Region(statekey.Unit, statekey.PowerRegion)] = valid(statekey.Standby)
	state[statekey.Region(computer, statekey.PowerRegion)] = valid(statekey.PowerOff)
	state[statekey.Region(computer, statekey.BootProgress)] = valid(statekey.BootNone)
	clk := clock.NewDriven(epoch)
	m, err := machine.New(machine.Config{SKU: pl.Hardware.SKU, Hardware: &pl.Hardware, Clock: clk, History: 1 << 12,
		State: state, Delays: map[string]machine.Delays{computer: {On: powerOn}}, Hosts: hosts})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Stop)
	own, system := served{tree}, mach.System()
	var paths, post []string
	for p := range tree.Files {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	for _, s := range postSteps {
		post = append(post, s.State)
	}
	caps := set.Capabilities
	for _, f := range tune {
		f(&caps)
	}
	cs, err := capability.New(capability.Context{ID: "bmc", Source: own, Paths: paths, System: system, Computer: computer,
		Post: post, Complete: complete, Enumerations: enumsOf(caps), Hardware: &pl.Hardware, Images: pl.Images.Entries,
		Ledger: update.NewLedger(), Systems: map[string]string{system: computer}}, caps)
	if err != nil {
		t.Fatal(err)
	}
	p := table.Defaults[mach.Machine.Family]
	s := p.Sessions
	sim, err := controller.New(own, p.Errors, m, clk,
		controller.WithSessions(controller.Sessions{Seed: []byte("seed-capability"), Profile: s,
			Accounts: []controller.Account{admin, oper, reader}}),
		controller.WithWrites(cs.Writes(controller.Writes{Systems: map[string]string{system: computer},
			Forms: p.Writes, Manager: capability.ManagerOf(own, system)})),
		controller.WithBootTime("bmc", 0))
	if err != nil {
		t.Fatal(err)
	}
	return &bmc{t: t, clk: clk, m: m, sim: sim, errs: p.Writes, forbidden: s.Forbidden.V.Status, mach: mach, caps: caps,
		system: system, tree: tree, set: cs, enums: enumsOf(caps)}
}

func basic(a controller.Account) wire.Header {
	return wire.Header{Name: "Authorization",
		Value: "Basic " + base64.StdEncoding.EncodeToString([]byte(a.UserName+":"+a.Password))}
}

// send is a request as the view hands it over, by who.
func (b *bmc) send(method, path, body string, who controller.Account) controller.Answer {
	b.t.Helper()
	r := &controller.Request{Method: method, Path: path, Body: []byte(body), Header: []wire.Header{basic(who)}}
	if method != "GET" {
		if sets, ok := redfish.ReadPatch([]byte(body)); ok {
			r.Write = &controller.Write{Props: sets}
		}
	}
	return b.sim.Do(context.Background(), r)
}

func (b *bmc) write(method, path, body string) controller.Answer {
	b.t.Helper()
	return b.send(method, path, body, admin)
}

// read is the body at path, decoded; it fails the test unless the read is answered 200.
func (b *bmc) read(path string) map[string]any {
	b.t.Helper()
	a := b.send("GET", path, "", admin)
	if a.Status != 200 {
		b.t.Fatalf("GET %s = %d %q", path, a.Status, a.Body)
	}
	var v map[string]any
	dec := json.NewDecoder(bytes.NewReader(a.Body))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		b.t.Fatalf("GET %s: %v", path, err)
	}
	return v
}

// at is the JSON text at pointer in the body at path, and whether it is there.
func (b *bmc) at(path, pointer string) (string, bool) {
	b.t.Helper()
	var v any = b.read(path)
	for _, seg := range strings.Split(pointer, "/")[1:] {
		o, isObj := v.(map[string]any)
		if !isObj {
			return "", false
		}
		if v, isObj = o[seg]; !isObj {
			return "", false
		}
	}
	text, _ := json.Marshal(v)
	return string(text), true
}

// wantAt fails unless the body at path holds, at each pointer of the pairs, the value after it.
func (b *bmc) wantAt(what, path string, pairs ...string) {
	b.t.Helper()
	for i := 0; i+1 < len(pairs); i += 2 {
		if got, held := b.at(path, pairs[i]); !held || got != pairs[i+1] {
			b.t.Errorf("%s: %s#%s = %s (held %v), want %s", what, path, pairs[i], got, held, pairs[i+1])
		}
	}
}

// wantDone fails unless a is the family's answer to an applied write.
func (b *bmc) wantDone(what string, a controller.Answer) {
	b.t.Helper()
	if a.Status != b.errs.Done.V.Status {
		b.t.Errorf("%s = %d %q, want %d", what, a.Status, a.Body, b.errs.Done.V.Status)
	}
}

// wantRefused fails unless a is the family's refusal f, its message named in its body.
func (b *bmc) wantRefused(what string, a controller.Answer, f profile.Value[profile.Refusal]) {
	b.t.Helper()
	if a.Status != f.V.Status || f.V.Message != "" && !bytes.Contains(a.Body, []byte("."+f.V.Message+`"`)) {
		b.t.Errorf("%s = %d %q, want %d %s", what, a.Status, a.Body, f.V.Status, f.V.Message)
	}
}

// mailbox is what the machine holds at key, "" for nothing.
func (b *bmc) mailbox(key statekey.Key) string {
	v, _ := b.m.View().Value(key)
	return v.Text
}

func (b *bmc) power(op machine.PowerOp) {
	b.t.Helper()
	if r := b.m.Do(machine.Command{From: operator, Act: machine.Power{Computer: "host", Op: op}}); r.Outcome !=
		machine.Applied {
		b.t.Fatalf("power %s: %+v", op, r)
	}
}

// boot powers the host on, lets POST reach boot complete, and powers it off.
func (b *bmc) boot() {
	b.t.Helper()
	b.power(machine.On)
	b.clk.Advance(time.Hour)
	if got := b.mailbox(statekey.Region("host", statekey.BootProgress)); got != complete {
		b.t.Fatalf("boot progress %q an hour after power-on, want boot complete", got)
	}
	b.power(machine.Off)
}
