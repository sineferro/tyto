// SPDX-License-Identifier: BSD-3-Clause

package capability_test

import (
	"errors"
	"maps"
	"reflect"
	"strings"
	"testing"

	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/capability"
	"github.com/sineferro/tyto/machine"
)

// headed is a capture whose every answer has an Allow.
type headed struct {
	controller.Recorded
	allow string
}

func (h headed) Captured(p string) (controller.Resource, bool) {
	res, ok := h.Recorded.Captured(p)
	res.Header = []wire.Header{{Name: "Allow", Value: h.allow}}
	return res, ok
}

// A settings resource that the capture shows to take no order or no override is refused, not served as one that does.
func TestBootSettings(t *testing.T) {
	const at = sysAt + "/Settings"
	with := func(edit func(neutral)) controller.Recorded {
		src := capture()
		src[at] = `{"Name":"Pending"}`
		edit(src)
		return src
	}
	asIs := func(neutral) {}
	for name, c := range map[string]struct {
		src      controller.Recorded
		settings string
		ok       bool
	}{
		"taken where the capture gives no Allow":      {with(asIs), "{system}/Settings", true},
		"taken where the Allow has PATCH":             {headed{with(asIs), "GET, PATCH"}, at, true},
		"refused where the Allow lacks PATCH":         {headed{with(asIs), "GET"}, at, false},
		"refused at a resource the capture lacks":     {with(func(n neutral) { delete(n, at) }), at, false},
		"refused at one the capture does not parse":   {with(func(n neutral) { n[at] = `{` }), at, false},
		"refused at the system by its path":           {with(asIs), sysAt, false},
		"refused where the order it shows is no list": {with(func(n neutral) { n[at] = `{"Boot":{"BootOrder":7}}` }), at, false},
		"refused where the system shows no Boot": {with(func(n neutral) {
			n[sysAt] = `{"Boot":{}}`
		}), at, false},
	} {
		for of, caps := range map[string]platform.Capabilities{
			"the order":    {BootOrder: &platform.BootOrder{Settings: c.settings}},
			"the override": {BootOverride: &platform.BootOverride{Settings: c.settings}}} {
			t.Run(name+", "+of, func(t *testing.T) {
				ctx := over(capture())
				ctx.Source = c.src
				if _, err := capability.New(ctx, caps); c.ok && err != nil || !c.ok && !errors.Is(err, capability.ErrConfig) {
					t.Errorf("built with %v, want it taken: %v", err, c.ok)
				}
			})
		}
	}
	unordered := with(func(n neutral) { n[sysAt] = strings.Replace(n[sysAt], `,"BootOrder":["B1","B2"]`, "", 1) }).(neutral)
	refused(t, "an order where the system shows none", unordered,
		platform.Capabilities{BootOrder: &platform.BootOrder{Settings: at}})
	built(t, over(unordered), platform.Capabilities{BootOverride: &platform.BootOverride{Settings: at}})
}

const (
	settingsAt = sysAt + "/Settings"
	enabledAt  = "/Boot/BootSourceOverrideEnabled"
	targetAt   = "/Boot/BootSourceOverrideTarget"
	modeAt     = "/Boot/BootSourceOverrideMode"
	nextAt     = "/Boot/BootNext"
	bootAt     = "/Boot/BootOrder"
)

// settled is a set of both boot capabilities at a settings resource of the body given.
func settled(t *testing.T, body string) *capability.Set {
	t.Helper()
	src := capture()
	src[sysAt] = strings.Replace(src[sysAt], `"Boot":{`,
		`"Boot":{"BootSourceOverrideTarget@Redfish.AllowableValues":["None","Pxe","UefiHttp"],`, 1)
	src[settingsAt] = body
	return built(t, over(src), platform.Capabilities{BootOverride: &platform.BootOverride{Settings: settingsAt},
		BootOrder: &platform.BootOrder{Settings: settingsAt}})
}

// The settings resource shows what its capture shows of Boot as it stands, whatever waits, and the rest of it only while an
// override is armed or an order waits. An empty order shown is that of none waiting.
func TestBootSettingsShown(t *testing.T) {
	key := func(item string) statekey.Key { return statekey.Region("host", item) }
	type values = map[statekey.Key]string
	armed := values{key(statekey.BootEnabled): "once", key(statekey.BootTarget): "UefiHttp", key(statekey.BootMode): "UEFI"}
	taken := values{key(statekey.BootConsumed): "UefiHttp", key(statekey.BootMode): "UEFI"}
	ordered := values{key(statekey.BootEntries): `["B2","B1"]`}
	waits := values{key(statekey.BootEntries): `["B1","B2"]`, statekey.Staged("host", statekey.BootEntries): `["B2","B1"]`}
	const whole = `{"Boot":{"BootSourceOverrideEnabled":"Disabled","BootSourceOverrideTarget":"None",` +
		`"BootSourceOverrideMode":"UEFI","BootNext":"B1","BootOrder":["B1","B2"]}}`
	for name, c := range map[string]struct {
		body  string
		holds values
		want  map[string]string
	}{
		"no Boot, nothing written": {`{}`, nil, nil},
		"no Boot, armed": {`{}`, armed, map[string]string{"/Boot": `{"BootSourceOverrideEnabled":"Once",` +
			`"BootSourceOverrideTarget":"UefiHttp","BootSourceOverrideMode":"UEFI"}`}},
		"no Boot, taken":    {`{}`, taken, nil},
		"no Boot, disabled": {`{}`, values{key(statekey.BootEnabled): "disabled", key(statekey.BootTarget): "Pxe"}, nil},
		"no Boot, a continuous": {`{"Boot":null}`, values{key(statekey.BootEnabled): "continuous",
			key(statekey.BootTarget): "Pxe"},
			map[string]string{"/Boot": `{"BootSourceOverrideEnabled":"Continuous","BootSourceOverrideTarget":"Pxe"}`}},
		"no Boot, an order waits":    {`{}`, waits, map[string]string{"/Boot": `{"BootOrder":["B2","B1"]}`}},
		"no Boot, an order in force": {`{}`, ordered, nil},
		"an empty Boot, armed": {`{"Boot":{}}`, armed, map[string]string{enabledAt: `"Once"`, targetAt: `"UefiHttp"`,
			modeAt: `"UEFI"`}},
		"an empty order, an order waits":    {`{"Boot":{"BootOrder":[]}}`, waits, map[string]string{bootAt: `["B2","B1"]`}},
		"an empty order, an order in force": {`{"Boot":{"BootOrder":[]}}`, ordered, nil},
		"one property, taken": {`{"Boot":{"BootSourceOverrideEnabled":"Disabled"}}`, taken,
			map[string]string{enabledAt: `"Disabled"`}},
		"all of it, armed": {whole, armed, map[string]string{enabledAt: `"Once"`, targetAt: `"UefiHttp"`, modeAt: `"UEFI"`,
			nextAt: "null"}},
		"all of it, taken": {whole, taken, map[string]string{enabledAt: `"Disabled"`, targetAt: `"None"`, modeAt: `"UEFI"`,
			nextAt: "null"}},
		"all of it, an order in force": {whole, ordered, map[string]string{enabledAt: `"Disabled"`, bootAt: `["B2","B1"]`}},
		"all of it, an order waits":    {whole, waits, map[string]string{enabledAt: `"Disabled"`, bootAt: `["B2","B1"]`}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := shownAt(settled(t, c.body), settingsAt, snapOf(c.holds)); !maps.Equal(got, c.want) {
				t.Errorf("shows %v, want %v", got, c.want)
			}
		})
	}
}

// A settings resource judges each property of the override as the system does, but for a target where it lists its own.
func TestBootSettingsJudged(t *testing.T) {
	s := settled(t, `{"Boot":{}}`)
	for _, c := range []struct {
		pointer, value string
		want           controller.Verdict
	}{
		{enabledAt, `"Once"`, controller.Passed}, {enabledAt, `"Twice"`, controller.NotInList},
		{enabledAt, `true`, controller.TypeError}, {modeAt, `"UEFI"`, controller.Passed},
		{modeAt, `"Other"`, controller.NotInList},
		{targetAt, `"UefiHttp"`, controller.Passed}, {targetAt, `"Hdd"`, controller.NotInList},
		{targetAt, `7`, controller.TypeError},
		{nextAt, `"B2"`, controller.Passed}, {nextAt, `null`, controller.Passed}, {nextAt, `"B9"`, controller.NotInList},
		{bootAt, `["B2","B1"]`, controller.Passed}, {bootAt, `["B2"]`, controller.NotInList},
	} {
		if got := s.Check(settingsAt, prop(c.pointer, c.value), nil); got != c.want {
			t.Errorf("%s = %s: %v, want %v", c.pointer, c.value, got, c.want)
		}
	}
	own := settled(t, `{"Boot":{"BootSourceOverrideTarget@Redfish.AllowableValues":["Hdd"]}}`)
	if got := own.Check(settingsAt, prop(targetAt, `"Hdd"`), nil); got != controller.Unjudged {
		t.Errorf("a target where the resource lists its own: %v, want it left to what it lists", got)
	}
	src := capture()
	src[settingsAt] = `{}`
	unlisted := built(t, over(src), platform.Capabilities{BootOverride: &platform.BootOverride{Settings: settingsAt}})
	for value, want := range map[string]controller.Verdict{`"Hdd"`: controller.Unjudged, `7`: controller.TypeError} {
		if got := unlisted.Check(settingsAt, prop(targetAt, value), nil); got != want {
			t.Errorf("a target of %s where nothing lists any: %v, want %v", value, got, want)
		}
	}
}

// What the settings resource alone takes the system refuses as not writable, and shows as before.
func TestBootSettingsAlone(t *testing.T) {
	src := capture()
	src[settingsAt] = `{}`
	places := map[string][]string{"override": {enabledAt, targetAt, modeAt, nextAt}, "order": {bootAt}}
	for alone, other := range map[string]string{"override": "order", "order": "override"} {
		caps := platform.Capabilities{BootOverride: &platform.BootOverride{Settings: settingsAt},
			BootOrder: &platform.BootOrder{Settings: settingsAt}}
		if alone == "override" {
			caps.BootOverride.LivePatch = "refuse"
		} else {
			caps.BootOrder.LivePatch = "refuse"
		}
		s := built(t, over(src), caps)
		got := s.Properties()
		for of, pointers := range map[string][]string{alone: places[alone], other: places[other]} {
			for _, p := range pointers {
				if r := got[controller.Place{Path: sysAt, Pointer: p}]; r != (controller.WriteRule{Class: controller.WriteBound,
					ReadOnly: of == alone}) {
					t.Errorf("the %s alone at its settings: the system's %s is classed %+v", alone, p, r)
				}
				r := got[controller.Place{Path: settingsAt, Pointer: p}]
				if r != (controller.WriteRule{Class: controller.WriteBound}) {
					t.Errorf("the %s alone at its settings: their %s is classed %+v", alone, p, r)
				}
			}
		}
	}
	caps := platform.Capabilities{BootOverride: &platform.BootOverride{Settings: settingsAt, LivePatch: "refuse"},
		BootOrder: &platform.BootOrder{Settings: settingsAt, LivePatch: "refuse"}}
	if got := remarksOn(t, src, mixed{src, settingsAt}, caps); len(got) != 0 {
		t.Errorf("Remarks = %q of a system that takes neither, want none", got)
	}
}

// One write of a settings resource is one act of the machine, whichever capabilities its properties are of.
func TestBootSettingsActed(t *testing.T) {
	src, ctx := carded()
	src[sysAt], src[settingsAt] = capture()[sysAt], `{"Mode":"Smart"}`
	src[sysAt+"/BootOptions"], src[sysAt+"/BootOptions/1"] = capture()[sysAt+"/BootOptions"], capture()[sysAt+"/BootOptions/1"]
	src[sysAt+"/BootOptions/2"] = capture()[sysAt+"/BootOptions/2"]
	ctx.Source, ctx.System, ctx.Computer = src, sysAt, "host"
	caps := placed(platform.ChoicePlace{Choice: "card.mode", At: settingsAt + "#/Mode"})
	caps.BootOverride, caps.BootOrder = &platform.BootOverride{Settings: settingsAt}, &platform.BootOrder{Settings: settingsAt}
	s := built(t, ctx, caps)
	enabled, target := prop(enabledAt, `"Once"`), prop(targetAt, `"UefiHttp"`)
	order, mode := prop(bootAt, `["B2","B1"]`), prop("/Mode", `"Plain"`)
	boots := machine.Boot{Computer: "host", Target: "UefiHttp", Mode: "UEFI"}
	waits := machine.Stage{Computer: "host", Settings: map[string]string{statekey.BootEntries: `["B2","B1"]`}}
	type props = []controller.Property
	both := func(acts ...machine.Act) machine.Act { return machine.Together{Acts: acts} }
	for name, c := range map[string]struct {
		props props
		want  machine.Act
	}{
		"the override":                     {props{enabled, target}, boots},
		"the order":                        {props{order}, waits},
		"both":                             {props{target, order, enabled}, both(boots, waits)},
		"a choice beside the override":     {props{mode, target, enabled}, both(chooses("mode", "Plain"), boots)},
		"all three":                        {props{target, mode, enabled, order}, both(boots, waits, chooses("mode", "Plain"))},
		"one that nothing takes beside it": {props{target, prop("/Other", "1")}, nil},
	} {
		if got := s.Act(settingsAt, c.props, snapOf(nil)); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: acts %+v, want %+v", name, got, c.want)
		}
	}
}

// An act that a machine act's own value names is done by itself: beside any other property of the machine's the two conflict.
func TestSole(t *testing.T) {
	s := built(t, over(capture()), platform.Capabilities{BootOverride: &platform.BootOverride{},
		MachineActs: &platform.MachineActs{Acts: []platform.MachineAct{{Path: sysAt, Pointer: "/Force", Value: "b",
			Act: platform.ActDCCycle}}}})
	force, target := prop("/Force", `"b"`), prop(targetAt, `"Pxe"`)
	for name, c := range map[string]struct {
		props       []controller.Property
		sole, other string
	}{
		"by itself":         {[]controller.Property{force}, "", ""},
		"before another":    {[]controller.Property{force, target}, "/Force", targetAt},
		"after another":     {[]controller.Property{target, force}, "/Force", targetAt},
		"others without it": {[]controller.Property{target, prop(enabledAt, `"Once"`)}, "", ""},
	} {
		if sole, other := s.Sole(sysAt, c.props); sole != c.sole || other != c.other {
			t.Errorf("%s: %q and %q conflict, want %q and %q", name, sole, other, c.sole, c.other)
		}
	}
}

// A write of the override at a settings resource goes through what every write there does, and takes the settings that wait
// beside it: all of it or none.
func TestBootSettingsWritten(t *testing.T) {
	const at, quiet = "/redfish/v1/Systems/1/Bios/Settings", "/Attributes/Quiet"
	const body = `{"Boot":{"BootSourceOverrideEnabled":"Once","BootSourceOverrideTarget":"Pxe"},"Attributes":{"Quiet":`
	b := bmcOf(t, machines.Named(t, "relay"), func(c *platform.Capabilities) {
		c.BootOverride.Settings = "{system}/Bios/Settings"
	})
	before := string(b.send("GET", at, "", admin).Body)
	b.wantRefused("a PATCH with a setting of another kind", b.write("PATCH", at, body+`"No"}}`), b.errs.TypeError)
	if a := b.send("PATCH", at, body+`false}}`, reader); a.Status != b.forbidden {
		t.Errorf("a reader's PATCH = %d, want %d", a.Status, b.forbidden)
	}
	b.sim.Lockdown(true)
	b.wantRefused("a PATCH in lockdown", b.write("PATCH", at, body+`false}}`), b.errs.Lockdown)
	b.sim.Lockdown(false)
	matched := func(tag string) controller.Answer {
		return b.sim.Do(t.Context(), &controller.Request{Method: "PATCH", Path: at, Body: []byte(body + `false}}`),
			Header: []wire.Header{basic(admin), {Name: "If-Match", Value: tag}}, Write: &controller.Write{
				Props: []controller.Property{prop(enabledAt, `"Once"`), prop(targetAt, `"Pxe"`), prop(quiet, "false")}}})
	}
	b.wantRefused("a PATCH of a tag that is not the resource's", matched(`"0"`), b.errs.Precondition)
	if got := string(b.send("GET", at, "", admin).Body); got != before || b.mailbox(boxTarget) != "" {
		t.Fatalf("refused, the settings are %s and the boot asked for %q", got, b.mailbox(boxTarget))
	}
	tag, _ := wire.Get(b.send("GET", at, "", admin).Header, "ETag")
	b.wantDone("a PATCH of its tag", matched(tag))
	b.wantAt("written", at, targetAt, `"Pxe"`, quiet, "false")
	b.wantAt("written", b.system, targetAt, `"Pxe"`)
	b.wantAt("written", b.system+"/Bios", quiet, "true")
	b.boot()
	b.wantAt("after the boot", b.system+"/Bios", quiet, "false")
	if got := b.mailbox(boxConsumed); got != "Pxe" {
		t.Errorf("the boot took %q, want Pxe", got)
	}
}
