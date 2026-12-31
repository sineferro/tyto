// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"cmp"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/machinetest"
)

// flaw is one thing wrong with a command, or with the machine as it takes it, and how the command is then answered.
type flaw struct {
	name string
	want machine.Result
	act  func(machine.Act) machine.Act // what is wrong with the act
	from machine.Source                // or who gives it
	prep func(*testing.T, *orderRig)   // or what the machine went through before
}

// orderRow is an act that is answered with want, and the flaws it may have, the one that decides its answer first.
type orderRow struct {
	name  string
	from  machine.Source
	act   machine.Act
	want  machine.Outcome // Applied where none is given
	prep  func(*testing.T, *orderRig)
	flaws []flaw
}

type orderRig struct {
	*machine.Core
	clk *clock.Driven
}

var (
	isInvalid     = machine.Result{Outcome: machine.Invalid}
	isUnreachable = machine.Result{Outcome: machine.Unreachable}
	isApplied     = machine.Result{Outcome: machine.Applied}
	byACOff       = by("ac-off")

	ghost = machine.Source{Kind: machine.Controller, ID: "ghost"}
	long  = strings.Repeat("x", 1<<20)
)

func by(constraint string) machine.Result {
	return machine.Result{Outcome: machine.Refused, Constraint: constraint}
}

// bent is a flaw of the act itself.
func bent[A machine.Act](name string, want machine.Result, bend func(*A)) flaw {
	return flaw{name: name, want: want, act: func(act machine.Act) machine.Act {
		a := act.(A)
		bend(&a)
		return a
	}}
}

func malformed[A machine.Act](name string, bend func(*A)) flaw { return bent(name, isInvalid, bend) }

func said(name string, from machine.Source, want machine.Result) flaw {
	return flaw{name: name, want: want, from: from}
}

// after is a flaw that commands given before, whatever they are answered, leave the machine with.
func after(name string, want machine.Result, cs ...machine.Command) flaw {
	return flaw{name: name, want: want, prep: does(cs...)}
}

func does(cs ...machine.Command) func(*testing.T, *orderRig) {
	return func(_ *testing.T, r *orderRig) {
		for _, c := range cs {
			r.Do(c)
		}
	}
}

func join[T any](parts ...[]T) (out []T) {
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

var (
	unscheduled = said("from the scheduler", sched, isInvalid)
	unguested   = said("from a computer", guest, isUnreachable)
	unwired     = said("from a controller with no wiring", ghost, isUnreachable)
	unpowered   = after("without AC", byACOff, cutAC())
	elsewhere   = said("from the controller of another computer", armBMC, isUnreachable)
)

// byController is a row of an act its controller gives: what is wrong with its shape, what keeps it from its target, and what
// the machine has against it.
func byController(name string, act machine.Act, prep func(*testing.T, *orderRig), shape []flaw, late ...flaw) orderRow {
	reach := []flaw{unscheduled, unguested, unwired, unpowered, elsewhere}
	return orderRow{name: name, from: bmc, act: act, prep: prep, flaws: join(shape, reach, late)}
}

// byOperator is the two rows of an act that only the operator gives: as the operator gives it, and as a controller does,
// which reaches nothing whatever else is wrong with it.
func byOperator(name string, act machine.Act, prep func(*testing.T, *orderRig), shape []flaw, late ...flaw) []orderRow {
	away := []flaw{unwired, unpowered}
	for _, f := range late {
		f.want = isUnreachable
		away = append(away, f)
	}
	return []orderRow{
		{name: name + " by the operator", from: operator, act: act, prep: prep,
			flaws: join(shape, []flaw{unscheduled, unguested, unwired}, late)},
		{name: name + " by a controller", from: bmc, act: act, want: machine.Unreachable, prep: prep, flaws: join(shape, away)},
	}
}

// orderHardware is two computers, each with a controller. What the host's controller may flash is gpu1, on the host, with a link
// and a signal of its own. The host's power-on and resets are guarded by gpu1's image, and constrained by fan1.
func orderHardware() *platform.Hardware {
	const p = "propagate"
	guards, rules := map[string]string{}, map[string]platform.Constraint{}
	for _, ev := range []string{"power-on", "host-reset", "dc-cycle", "ac-cycle"} {
		guards[ev] = "mirror(gpu1.fw.active) == 1.0"
		rules["fans-"+ev] = platform.Constraint{Require: "count(fan, healthy) >= 1", For: ev}
	}
	return &platform.Hardware{
		SKU:       "rig",
		Computers: map[string]platform.Computer{"host": {}, "arm": {}},
		Components: map[string]platform.Component{"gpu1": {Kind: "gpu", Firmware: []string{"fw"}}, "fan1": {Kind: "fan"},
			"psu1": {Kind: "psu"}},
		Links: map[string]platform.Link{"gpu1": {Width: 16}},
		Power: platform.Power{Sources: map[string]platform.PowerSource{"feed-a": {External: true}}, Constraints: rules},
		Wiring: map[string]platform.Wiring{"bmc": {Power: "host", Flash: []string{"gpu1"}},
			"armbmc": {Power: "arm"}},
		FirmwareRules: map[string]platform.FirmwareRule{"gpu.fw": {RealisedBy: "ac-cycle", Interrupted: platform.Dark}},
		Signals:       map[string]platform.Signal{"gpu1.temp": {From: "40.0"}, "gpu1.load": {From: "10.0", Input: true}},
		Statechart: map[string]platform.Chart{
			"host": chart("", []string{statekey.PowerRegion, statekey.BootProgress}, map[string]string{"ac-loss": p}, guards),
			"arm":  chart("", []string{statekey.PowerRegion}, map[string]string{"ac-loss": p}, nil),
		},
	}
}

func newOrderRig(t *testing.T) *orderRig {
	t.Helper()
	m, clk := driven(t, rigOpts{hw: orderHardware(), delays: slow,
		hosts: map[string]machine.Host{"host": {Post: post, Complete: complete, NoBoot: noBoot, OS: machine.OSHonours,
			Failures: []string{"Failed.1"}}},
		state: map[statekey.Key]machine.Value{nodePower: valid(statekey.Standby), hostPower: valid(statekey.PowerOff),
			armPower: valid(statekey.PowerOff), hostBoot: valid(statekey.BootNone), gpuActive: valid("1.0"),
			gpuSerialKey: valid("S1"), "q:gpu1.temp": valid("40.0"), "q:gpu1.load": valid("10.0")}})
	return &orderRig{m, clk}
}

// running has the host powered on and its POST just begun.
func running(_ *testing.T, r *orderRig) {
	r.Do(hostOn)
	r.clk.Advance(slow["host"].On)
}

func goingOff(t *testing.T, r *orderRig) {
	running(t, r)
	r.Do(hostOff)
}

// powerDown has the host off, its power-off over, unless it is in a transition already, which it leaves it in.
func powerDown(_ *testing.T, r *orderRig) {
	if read(r.View(), hostPower)[hostPower] == valid(statekey.PowerOn) {
		r.Do(hostOff)
		r.clk.Advance(slow["host"].Off)
	}
}

func attached(t *testing.T, r *orderRig) { attachTo(t, r.Core, "host", machinetest.NewBackend()) }

func guestRuns(t *testing.T, r *orderRig) {
	attached(t, r)
	running(t, r)
}

func orderRows() []orderRow {
	op := func(a machine.Act) machine.Command { return cmd(operator, a) }
	badGuard := op(machine.WriteSlot{Component: "gpu1", Firmware: "fw", Slot: statekey.Active, Version: "2.0"})
	noFan := op(machine.Fault{Target: "fan1", Name: statekey.FaultAbsent})
	gpuOut := op(machine.Fault{Target: "gpu1", Name: statekey.FaultAbsent})
	fill := func(name string, c machine.Command) flaw { return after(name, isInvalid, c) }

	// What the machine has against a power-on or a reset, in its order.
	against := func(ev string, busy func(*testing.T, *orderRig)) []flaw {
		return []flaw{{name: "in a transition", want: by("transition"), prep: busy}, after("guarded", by("host."+ev), badGuard),
			after("constrained", by("fans-"+ev), noFan)}
	}
	moot := func(fs []flaw) []flaw { // a computer that is off has nothing to reset
		return join(fs[:1], []flaw{{name: "of a computer that is off", prep: powerDown,
			want: machine.Result{Outcome: machine.Applied, Constraint: statekey.PowerOff}}, fs[1], fs[2]})
	}
	physical := func(fs []flaw) []flaw {
		var out []flaw
		for _, f := range fs {
			f.want = isApplied
			out = append(out, f)
		}
		return out
	}
	people := []flaw{unscheduled, unguested, unwired}
	untaken := []flaw{unscheduled, said("from a computer", guest, isInvalid), said("from a controller", bmc, isInvalid)}
	// What only a controller may say is malformed from anyone else.
	itsOwn := []flaw{said("from the operator", operator, isInvalid), unscheduled, said("from a computer", guest, isInvalid),
		unwired, unpowered, elsewhere}

	powerShape := []flaw{malformed("of no computer", func(a *machine.Power) { a.Computer = "none" }),
		malformed("of no operation", func(a *machine.Power) { a.Op = "none" }),
		malformed("a shutdown of a computer with no host", func(a *machine.Power) { a.Computer, a.Op = "arm", machine.Shutdown })}
	resetShape := []flaw{malformed("of no computer", func(a *machine.Reset) { a.Target = "none" }),
		malformed("of no class", func(a *machine.Reset) { a.Class = "none" })}
	on := machine.Power{Computer: "host", Op: machine.On}
	cycle := func(c machine.ResetClass) machine.Reset { return machine.Reset{Target: "host", Class: c} }
	rows := []orderRow{
		{name: "nothing", from: operator, want: machine.Invalid, flaws: untaken},
		{name: "a cause of the machine's", from: operator, act: machine.Tick{}, want: machine.Invalid, flaws: untaken},
		{name: "a progress", from: guest, act: machine.Progress{Computer: "host", State: complete}, want: machine.Invalid,
			flaws: untaken},

		byController("a power-on", on, nil, powerShape, against("power-on", goingOff)...),
		{name: "a power-on by the operator", from: operator, act: on, flaws: join(powerShape, people[:2],
			against("power-on", goingOff)[1:2], []flaw{unpowered}, against("power-on", goingOff)[2:])},
		{name: "the button", from: operator, act: machine.Power{Computer: "host", Op: machine.Button},
			flaws: join(powerShape, people[:2], physical(append(against("power-on", goingOff), unpowered)))},
		byController("a host reset", cycle(machine.HostReset), running, resetShape,
			moot(against("host-reset", goingOff))...),
		byController("a DC cycle", cycle(machine.DCCycle), running, resetShape, moot(against("dc-cycle", goingOff))...),
		byController("an AC cycle", cycle(machine.ACCycle), running, resetShape, against("ac-cycle", goingOff)...),
		{name: "the reset button", from: operator, act: cycle(machine.HostReset), prep: running,
			flaws: join(resetShape, people[:2], physical(against("host-reset", goingOff)))},
		{name: "a DC cycle by the operator", from: operator, act: cycle(machine.DCCycle), prep: running,
			flaws: join(resetShape, people[:2], moot(against("dc-cycle", goingOff)))},
		{name: "an AC cycle by the operator", from: operator, act: cycle(machine.ACCycle), prep: running,
			flaws: join(resetShape, people[:2], physical(append(against("ac-cycle", goingOff), unpowered)))},
		byController("a controller's own reset", machine.Reset{Target: "bmc", Class: machine.ControllerReset}, nil, resetShape),
		{name: "a controller's reset by the operator", from: operator,
			act:   machine.Reset{Target: "bmc", Class: machine.ControllerReset},
			flaws: join(resetShape, people[:2], []flaw{unpowered})},
	}

	bootShape := []flaw{malformed("of no computer", func(a *machine.Boot) { a.Computer = "none" }),
		malformed("with a target too long", func(a *machine.Boot) { a.Target = long }),
		malformed("with a mode too long", func(a *machine.Boot) { a.Mode = long }),
		malformed("with a next too long", func(a *machine.Boot) { a.Next = long }),
		malformed("with an empty entry", func(a *machine.Boot) { a.Order = []string{""} }),
		malformed("with an order too long", func(a *machine.Boot) { a.Order = []string{long} })}
	boot := machine.Boot{Computer: "host", Target: "Pxe"}
	answer := boot
	answer.Ask = 5
	stageShape := []flaw{malformed("of no computer", func(a *machine.Stage) { a.Computer = "none" }),
		malformed("of nothing", func(a *machine.Stage) { a.Settings = nil }),
		malformed("of no name", func(a *machine.Stage) { a.Settings = map[string]string{"": "x"} }),
		malformed("too long", func(a *machine.Stage) { a.Settings = map[string]string{"B": long} }),
		malformed("of no boot mode", func(a *machine.Stage) { a.Settings = map[string]string{statekey.BootMode: ""} })}
	rows = append(rows,
		byController("a boot request", boot, nil, bootShape),
		orderRow{name: "an answer to no hold", from: bmc, act: answer, want: machine.Refused, flaws: join(bootShape, itsOwn)},
		orderRow{name: "a boot request by the operator", from: operator, act: boot,
			flaws: join(bootShape, people)},
		byController("a boot order", machine.BootOrder{Computer: "host", Entries: []string{"a"}}, nil, []flaw{
			malformed("of no computer", func(a *machine.BootOrder) { a.Computer = "none" }),
			malformed("with an empty entry", func(a *machine.BootOrder) { a.Entries = []string{""} }),
			malformed("too long", func(a *machine.BootOrder) { a.Entries = []string{long} })}),
		byController("a medium", machine.Media{Computer: "host", Slot: "cd", Image: "a.iso"}, nil, []flaw{
			malformed("of no computer", func(a *machine.Media) { a.Computer = "none" }),
			malformed("in no slot", func(a *machine.Media) { a.Slot = "" }),
			malformed("in a slot too long", func(a *machine.Media) { a.Slot = long }),
			malformed("too long", func(a *machine.Media) { a.Image = long })},
			fill("one too many", op(machine.Media{Computer: "host", Slot: "usb", Image: "b.iso"}))),
		byController("a setting", machine.Stage{Computer: "host", Settings: map[string]string{"A": "1"}}, nil, stageShape,
			fill("one too many", op(machine.Stage{Computer: "host", Settings: map[string]string{"Z": "1"}}))),
	)
	rows = append(rows, byOperator("a cable", machine.Cable{Computer: "host", Port: "p1", Out: true}, nil, []flaw{
		malformed("of no computer", func(a *machine.Cable) { a.Computer = "none" }),
		malformed("of no port", func(a *machine.Cable) { a.Port = "" }),
		malformed("of a port too long", func(a *machine.Cable) { a.Port = long })},
		fill("one too many", op(machine.Cable{Computer: "host", Port: "p2", Out: true})))...)
	rows = append(rows, byOperator("a port's link", machine.PortLink{Computer: "host", Port: "p1", Down: true}, nil, []flaw{
		malformed("of no computer", func(a *machine.PortLink) { a.Computer = "none" }),
		malformed("of no port", func(a *machine.PortLink) { a.Port = "" }),
		malformed("of a port too long", func(a *machine.PortLink) { a.Port = long })},
		fill("one too many", op(machine.PortLink{Computer: "host", Port: "p2", Down: true})))...)

	image := func(at func(*machine.FlashImage)) func(*machine.Flash) {
		return func(a *machine.Flash) {
			im := a.Images[0]
			at(&im)
			a.Images = []machine.FlashImage{im}
		}
	}
	toFlash := machine.Flash{Images: []machine.FlashImage{{Component: "gpu1", Firmware: "fw", Version: "2.0"}}}
	writing := cmd(bmc, machine.Flash{Images: []machine.FlashImage{{Component: "gpu1", Firmware: "fw", Version: "3.0",
		For: time.Hour}}})
	slotShape := []flaw{malformed("of no part", func(a *machine.WriteSlot) { a.Component = "none" }),
		malformed("of no firmware", func(a *machine.WriteSlot) { a.Firmware = "none" }),
		malformed("of no version", func(a *machine.WriteSlot) { a.Version = "" }),
		malformed("of a version too long", func(a *machine.WriteSlot) { a.Version = long }),
		malformed("of no slot", func(a *machine.WriteSlot) { a.Slot = "none" })}
	slot := machine.WriteSlot{Component: "gpu1", Firmware: "fw", Slot: statekey.Pending, Version: "2.0"}
	rows = append(rows,
		byController("a slot", slot, nil, slotShape,
			bent("the active one", by("active-slot"), func(a *machine.WriteSlot) { a.Slot = statekey.Active })),
		orderRow{name: "a slot by the operator", from: operator, act: slot, flaws: join(slotShape, people)},
		byController("a flash", toFlash, nil, []flaw{
			malformed("of nothing", func(a *machine.Flash) { a.Images = nil }),
			malformed("of no part", image(func(im *machine.FlashImage) { im.Component = "none" })),
			malformed("of no firmware", image(func(im *machine.FlashImage) { im.Firmware = "none" })),
			malformed("of no version", image(func(im *machine.FlashImage) { im.Version = "" })),
			malformed("of a version too long", image(func(im *machine.FlashImage) { im.Version = long })),
			malformed("of less than no time", image(func(im *machine.FlashImage) { im.For = -1 })),
			malformed("of too much time", image(func(im *machine.FlashImage) { im.For = platform.MaxApply + 1 })),
			malformed("of one firmware twice", func(a *machine.Flash) { a.Images = append(a.Images[:1:1], a.Images[0]) }),
			said("from the operator", operator, isInvalid)},
			flaw{name: "of a dark part", want: by(statekey.FaultDark), prep: func(_ *testing.T, r *orderRig) {
				cut := read(r.View(), nodePower)[nodePower] == valid(statekey.ACOff)
				r.Do(writing)
				r.Do(cutAC())
				r.Do(restoreAC())
				if cut {
					r.Do(cutAC())
				}
			}},
			after("of a part that is written", by(statekey.Applying), writing)),
		orderRow{name: "what a flash holds", from: bmc, act: machine.Found{Component: "gpu1", Firmware: "fw", Version: "2.0",
			Valid: true}, flaws: join([]flaw{
			malformed("of no part", func(a *machine.Found) { a.Component = "none" }),
			malformed("of no firmware", func(a *machine.Found) { a.Firmware = "none" }),
			malformed("valid with no version", func(a *machine.Found) { a.Version = "" }),
			malformed("of a version too long", func(a *machine.Found) { a.Version = long })}, itsOwn)},
	)

	target := malformed("of nothing there is", func(a *machine.Fault) { a.Target = "none" })
	arg := malformed("of an argument it does not take", func(a *machine.Fault) { a.Arg = "none" })
	faultShape := []flaw{target, arg, malformed("of no name", func(a *machine.Fault) { a.Name = "none" })}
	gone := func(name string) flaw { return after(name, by(statekey.FaultAbsent), gpuOut) }
	rows = append(rows, join(
		byOperator("a feed", machine.Feed{Feed: "feed-a", On: true}, nil,
			[]flaw{malformed("of no source", func(a *machine.Feed) { a.Feed = "none" })}),
		byOperator("a hung POST", machine.Fault{Target: "host", Name: statekey.FaultPostHang, Arg: cpuInit}, nil, faultShape),
		byOperator("a failed apply", machine.Fault{Target: "host", Name: statekey.FaultApplyFails, Arg: "Failed.1"}, nil,
			faultShape),
		byOperator("nothing to boot", machine.Fault{Target: "host", Name: statekey.FaultNoBoot}, nil, faultShape),
		byOperator("a part pulled", machine.Fault{Target: "gpu1", Name: statekey.FaultAbsent}, nil, faultShape),
		byOperator("a reseat", machine.Reseat{Component: "gpu1"}, nil,
			[]flaw{malformed("of no part", func(a *machine.Reseat) { a.Component = "none" })}),
		byOperator("a replacement", machine.Replace{Component: "gpu1", Serial: "S2"}, nil, []flaw{
			malformed("of no part", func(a *machine.Replace) { a.Component = "none" }),
			malformed("of a part with no serial", func(a *machine.Replace) { a.Component = "psu1" }),
			malformed("with no serial", func(a *machine.Replace) { a.Serial = "" }),
			malformed("with a serial too long", func(a *machine.Replace) { a.Serial = long })}),
		byOperator("other numbers", machine.Renumber{Numbers: map[statekey.Key]string{gpuSerial: "S2"}}, nil, []flaw{
			malformed("of none", func(a *machine.Renumber) { a.Numbers = nil }),
			malformed("too long", func(a *machine.Renumber) { a.Numbers = map[statekey.Key]string{gpuSerial: long} })}),
		byOperator("a held signal", machine.SetSignal{Quantity: "gpu1.temp", Text: "50"}, nil, []flaw{
			malformed("of no signal", func(a *machine.SetSignal) { a.Quantity = "none" }),
			malformed("at no number", func(a *machine.SetSignal) { a.Text = "none" })}),
		byOperator("a frozen signal", machine.Freeze{Quantity: "gpu1.temp"}, nil, []flaw{
			malformed("of no signal", func(a *machine.Freeze) { a.Quantity = "none" })}),
		byOperator("an offset", machine.Offset{Quantity: "gpu1.temp", By: "5"}, nil, []flaw{
			malformed("of no signal", func(a *machine.Offset) { a.Quantity = "none" }),
			malformed("by no number", func(a *machine.Offset) { a.By = "none" })}),
		byOperator("an input", machine.SetInput{Quantity: "gpu1.load", Text: "5"}, nil, []flaw{
			malformed("of no input", func(a *machine.SetInput) { a.Quantity = "gpu1.temp" }),
			malformed("at no number", func(a *machine.SetInput) { a.Text = "none" })}),
		byOperator("many inputs", machine.SetInputs{Inputs: []machine.SetInput{{Quantity: "gpu1.load", Text: "5"}}}, nil, []flaw{
			malformed("of none", func(a *machine.SetInputs) { a.Inputs = nil })}),
		byOperator("a link", machine.Link{Component: "gpu1", Width: 8}, nil, []flaw{
			malformed("of a part with none", func(a *machine.Link) { a.Component = "psu1" }),
			malformed("too wide", func(a *machine.Link) { a.Width = 17 })}, gone("of a part that is out")),
		byOperator("many links", machine.Links{Links: []machine.Link{{Component: "gpu1", Width: 8}}}, nil, []flaw{
			malformed("of none", func(a *machine.Links) { a.Links = nil }),
			malformed("one too wide", func(a *machine.Links) { a.Links = []machine.Link{{Component: "gpu1", Width: 17}} }),
			malformed("one twice", func(a *machine.Links) { a.Links = append(a.Links[:1:1], a.Links[0]) }),
			malformed("a port of no computer", func(a *machine.Links) {
				a.Ports = []machine.PortLink{{Computer: "none", Port: "p1"}}
			}),
			malformed("a port twice", func(a *machine.Links) {
				a.Ports = []machine.PortLink{{Computer: "host", Port: "p1"}, {Computer: "host", Port: "p1", Down: true}}
			})},
			gone("one of a part that is out")),
		byOperator("a misseat", machine.Misseat{Component: "gpu1"}, nil, []flaw{
			malformed("of a part with no link", func(a *machine.Misseat) { a.Component = "psu1" })},
			gone("of a part that is out")),
		byOperator("a condition", machine.Condition{Component: "gpu1", Health: statekey.HealthWarning}, nil, []flaw{
			malformed("of no part", func(a *machine.Condition) { a.Component = "none" }),
			malformed("of no health", func(a *machine.Condition) { a.Health = "none" })}),
		byOperator("an OS", machine.OS{Computer: "host", Response: machine.OSDelays, Delay: time.Second}, nil, []flaw{
			malformed("of a computer with no host", func(a *machine.OS) { a.Computer = "arm" }),
			malformed("of no response", func(a *machine.OS) { a.Response = "none" }),
			malformed("of a delay with no time", func(a *machine.OS) { a.Delay = 0 })}),
		byOperator("a console's text", machine.ConsoleWrite{Computer: "host", Text: "a"}, running, []flaw{
			malformed("of no computer", func(a *machine.ConsoleWrite) { a.Computer = "none" }),
			malformed("of nothing", func(a *machine.ConsoleWrite) { a.Text = "" }),
			malformed("too long", func(a *machine.ConsoleWrite) { a.Text = long })},
			flaw{name: "of a guest", want: by("guest-console"), prep: attached},
			flaw{name: "of a host that does not run", want: by("not-running"), prep: powerDown}),
	)...)
	return append(rows, guestRows()...)
}

// guestRows are the words of a computer's guest, which no AC is asked of: a guest without it runs no more.
func guestRows() []orderRow {
	unheard := []flaw{said("from the operator", operator, isUnreachable), said("from a controller", bmc, isUnreachable),
		said("from the scheduler", sched, isUnreachable), said("from another computer", armGuest, isUnreachable)}
	stale := by("stale-start")
	dead := after("of a guest without AC", stale, cutAC())
	busy := after("in a transition", by("transition"), hostOff)
	row := func(name string, act machine.Act, shape []flaw, late ...flaw) orderRow {
		return orderRow{name: name, from: guest, act: act, prep: guestRuns, flaws: join(shape, unheard, late)}
	}
	return []orderRow{
		row("a guest's off", machine.GuestOff{Computer: "host", Start: 1},
			[]flaw{malformed("of no computer", func(a *machine.GuestOff) { a.Computer = "none" }),
				bent("of a computer with no backend", isUnreachable, func(a *machine.GuestOff) { a.Computer = "arm" })},
			bent("of no start", stale, func(a *machine.GuestOff) { a.Start = 0 }),
			bent("of a start to come", stale, func(a *machine.GuestOff) { a.Start = 2 }),
			bent("of another reset", stale, func(a *machine.GuestOff) { a.Resets = 1 }), dead, busy),
		row("a guest's reset", machine.GuestReset{Computer: "host", Start: 1},
			[]flaw{malformed("of no computer", func(a *machine.GuestReset) { a.Computer = "none" }),
				bent("of a computer with no backend", isUnreachable, func(a *machine.GuestReset) { a.Computer = "arm" })},
			bent("of a start to come", stale, func(a *machine.GuestReset) { a.Start = 2 }),
			bent("of another reset", stale, func(a *machine.GuestReset) { a.Resets = 1 }), dead, busy),
		row("a reset from within", machine.ResetWithin{Computer: "host", Start: 1},
			[]flaw{malformed("of no computer", func(a *machine.ResetWithin) { a.Computer = "none" }),
				bent("of a computer with no backend", isUnreachable, func(a *machine.ResetWithin) { a.Computer = "arm" })},
			bent("of a start to come", stale, func(a *machine.ResetWithin) { a.Start = 2 }), dead, busy),
		row("a guest's handover", machine.GuestBoot{Computer: "host", Start: 1, Found: true},
			[]flaw{malformed("of no computer", func(a *machine.GuestBoot) { a.Computer = "none" }),
				bent("of a computer with no backend", isUnreachable, func(a *machine.GuestBoot) { a.Computer = "arm" })},
			bent("of a start to come", stale, func(a *machine.GuestBoot) { a.Start = 2 }),
			bent("of another reset", stale, func(a *machine.GuestBoot) { a.Resets = 1 }), dead,
			after("of a boot that is over", by("boot-settled"), handed(1))),
		row("a guest's order", machine.GuestOrder{Computer: "host", Start: 1, Entries: `["a"]`},
			[]flaw{malformed("of no computer", func(a *machine.GuestOrder) { a.Computer = "none" }),
				malformed("of no list", func(a *machine.GuestOrder) { a.Entries = "none" }),
				malformed("of an empty entry", func(a *machine.GuestOrder) { a.Entries = `[""]` }),
				bent("of a computer with no backend", isUnreachable, func(a *machine.GuestOrder) { a.Computer = "arm" })},
			bent("of no start", stale, func(a *machine.GuestOrder) { a.Start = 0 }),
			bent("of a start to come", stale, func(a *machine.GuestOrder) { a.Start = 2 }),
			after("older than the machine's", by("order-written"), cmd(bmc, machine.BootOrder{Computer: "host",
				Entries: []string{"b"}})),
			after("of a guest without AC", isApplied, cutAC())),
		row("a guest's text", machine.GuestWrote{Computer: "host", Start: 1, Text: "a"},
			[]flaw{malformed("of no computer", func(a *machine.GuestWrote) { a.Computer = "none" }),
				malformed("of nothing", func(a *machine.GuestWrote) { a.Text = "" }),
				bent("of a computer with no backend", isUnreachable, func(a *machine.GuestWrote) { a.Computer = "arm" })},
			bent("of no start", stale, func(a *machine.GuestWrote) { a.Start = 0 }),
			bent("of a start to come", stale, func(a *machine.GuestWrote) { a.Start = 2 }),
			after("of a guest without AC", isApplied, cutAC())),
		row("a guest's clock", machine.GuestClock{Computer: "host", Start: 1, Offset: time.Hour},
			[]flaw{malformed("of no computer", func(a *machine.GuestClock) { a.Computer = "none" }),
				bent("of a computer with no backend", isUnreachable, func(a *machine.GuestClock) { a.Computer = "arm" })},
			bent("of a start to come", stale, func(a *machine.GuestClock) { a.Start = 2 }), dead,
			bent("of no whole seconds", isInvalid, func(a *machine.GuestClock) { a.Offset++ }),
			bent("of a year too late", isInvalid, func(a *machine.GuestClock) { a.Offset += machine.MaxClockOffset }),
			flaw{name: "of a guest that was reset", want: isApplied, prep: func(_ *testing.T, r *orderRig) {
				r.Do(hostCycle(bmc, machine.HostReset))
				r.clk.Advance(slow["host"].Resets[machine.HostReset])
			}}),
	}
}

// Where two things are wrong with a command, or it comes at a machine that has two things against it, the one that is
// listed first answers it: what is malformed before what is out of reach, and that before what the machine refuses.
func TestOrderOfRefusal(t *testing.T) {
	defer machine.SetMedia(1)()
	defer machine.SetCables(1)()
	defer machine.SetLinksDown(1)()
	defer machine.SetSettings(1)()
	try := func(t *testing.T, row orderRow, flaws ...flaw) machine.Result {
		r := newOrderRig(t)
		if row.prep != nil {
			row.prep(t, r)
		}
		c := cmd(row.from, row.act)
		for _, f := range flaws {
			if f.prep != nil {
				f.prep(t, r)
			}
		}
		// The first flaw is made last, so that no other takes its place.
		for i := len(flaws) - 1; i >= 0; i-- {
			if f := flaws[i]; f.act != nil {
				c.Act = f.act(c.Act)
			} else if f.prep == nil {
				c.From = f.from
			}
		}
		return r.Do(c)
	}
	for _, row := range orderRows() {
		t.Run(row.name, func(t *testing.T) {
			if got := try(t, row); got.Outcome != cmp.Or(row.want, machine.Applied) {
				t.Fatalf("with nothing wrong it is %+v, want %s", got, cmp.Or(row.want, machine.Applied))
			}
			for i, f := range row.flaws {
				if got := try(t, row, f); got != f.want {
					t.Errorf("%s it is %+v, want %+v", f.name, got, f.want)
				}
				for _, g := range row.flaws[i+1:] {
					if got := try(t, row, f, g); got != f.want {
						t.Errorf("%s and %s it is %+v, want %+v", f.name, g.name, got, f.want)
					}
				}
			}
		})
	}
}
