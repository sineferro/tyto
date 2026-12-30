// SPDX-License-Identifier: BSD-3-Clause

package capability_test

import (
	"errors"
	"maps"
	"reflect"
	"slices"
	"testing"

	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/capability"
	"github.com/sineferro/tyto/machine"
)

// The places of the choices: a resource that a PATCH writes, the action that writes the mode, and one that shows what waits.
const (
	cardAt  = sysAt + "/Oem/Example/Card"
	setAt   = cardAt + "/Actions/Card.Set"
	laterAt = cardAt + "/Later"
)

// carded is the neutral capture with the card's resources, and its context over hardware whose card has a mode, a link
// that is true or false, and a boot of its own.
func carded() (neutral, capability.Context) {
	src := capture()
	src[cardAt] = `{"Mode":"Smart","Link":false,"LinkText":"false","Unset":null,"Count":1,"Object":{},"Boot":null}`
	src[laterAt] = `{"Mode":"Smart","Link":null}`
	ctx := over(src)
	ctx.Hardware = &platform.Hardware{Components: map[string]platform.Component{"card": {Choices: map[string]platform.Choice{
		"mode": {Values: []string{"Smart", "Plain"}}, "link": {Values: []string{"false", "true"}},
		"boot": {Values: []string{"true", "Never"}}}}}}
	return src, ctx
}

func placed(places ...platform.ChoicePlace) platform.Capabilities {
	return platform.Capabilities{Choices: &platform.Choices{Places: places}}
}

func TestChoicesBuilt(t *testing.T) {
	at := func(choice, at, pending string) platform.ChoicePlace {
		return platform.ChoicePlace{Choice: choice, At: at, Pending: pending}
	}
	type places = []platform.ChoicePlace
	const mode, link, card, later = "card.mode", "card.link", "{system}/Oem/Example/Card#", "{system}/Oem/Example/Card/Later#"
	for name, c := range map[string]struct {
		places places
		ok     bool
	}{
		"a resource":                            {places{at(mode, cardAt+"#/Mode", "")}, true},
		"one place for both":                    {places{at(mode, card+"/Mode", card+"/Mode")}, true},
		"an action, and a place of what waits":  {places{at(mode, setAt+"#/Mode", later+"/Mode")}, true},
		"a choice at two places":                {places{at(mode, card+"/Mode", ""), at(mode, setAt+"#/Mode", "")}, true},
		"null":                                  {places{at(mode, card+"/Unset", "")}, true},
		"true or false as text":                 {places{at(link, card+"/LinkText", "")}, true},
		"no such choice":                        {places{at("card.other", card+"/Mode", "")}, false},
		"no such part":                          {places{at("other.mode", card+"/Mode", "")}, false},
		"a resource not captured":               {places{at(mode, cardAt+"/None#/Mode", "")}, false},
		"a property not captured":               {places{at(mode, card+"/Other", "")}, false},
		"a number":                              {places{at(mode, card+"/Count", "")}, false},
		"an object":                             {places{at(mode, card+"/Object", "")}, false},
		"true or false of a choice of others":   {places{at("card.boot", card+"/Link", "")}, false},
		"what waits at a property not captured": {places{at(mode, card+"/Mode", later+"/Other")}, false},
		"what waits at a number":                {places{at(mode, setAt+"#/Mode", card+"/Count")}, false},
		"two choices at one place":              {places{at(mode, card+"/Unset", ""), at(link, card+"/Unset", "")}, false},
		"one choice where another shows what waits": {places{at(mode, card+"/Mode", card+"/Unset"),
			at(link, card+"/Unset", "")}, false},
		"two choices at one parameter": {places{at(mode, setAt+"#/Mode", ""), at(link, setAt+"#/Mode", "")}, false},
	} {
		_, ctx := carded()
		s, err := capability.New(ctx, placed(c.places...))
		if ok := err == nil && s != nil; ok != c.ok || err != nil && !errors.Is(err, capability.ErrConfig) {
			t.Errorf("%s: New = %v, want taken %v", name, err, c.ok)
		}
	}
	one := placed(at(mode, card+"/Mode", ""))
	_, ctx := carded()
	ctx.Source = answers{ctx.Source, 200, []wire.Header{{Name: "Allow", Value: "GET"}}}
	if _, err := capability.New(ctx, one); !errors.Is(err, capability.ErrConfig) {
		t.Errorf("New with a resource whose Allow has no PATCH = %v, want it refused", err)
	}
	built(t, ctx, placed(at(mode, setAt+"#/Mode", later+"/Mode"))) // what waits is not written there
	_, ctx = carded()
	ctx.Hardware = nil
	if _, err := capability.New(ctx, one); !errors.Is(err, capability.ErrConfig) {
		t.Errorf("New over no hardware = %v, want it refused", err)
	}
	_, ctx = carded()
	ctx.System = ""
	unowned := placed(at(mode, "{system}/Actions/Card.Set#/Mode", ""))
	if _, err := capability.New(ctx, unowned); !errors.Is(err, capability.ErrConfig) {
		t.Errorf("New with an action of a system that is none = %v, want it refused", err)
	}
	_, ctx = carded()
	ctx.Source = answers{ctx.Source, 200, nil}
	built(t, ctx, one) // a resource that says nothing of what it takes
	ctx.Source = answers{ctx.Source, 404, nil}
	if _, err := capability.New(ctx, placed(at(mode, cardAt+"#/Mode", ""))); !errors.Is(err, capability.ErrConfig) {
		t.Errorf("New with a resource captured as not found = %v, want it refused", err)
	}
	acts := func(path, pointer string) *platform.MachineActs {
		return &platform.MachineActs{Acts: []platform.MachineAct{
			{Path: path, Pointer: pointer, Value: "x", Act: platform.ActOff}}}
	}
	for name, c := range map[string]struct {
		place platform.ChoicePlace
		acts  *platform.MachineActs
		ok    bool
	}{
		"an action that does a machine act too": {at(mode, setAt+"#/Mode", ""),
			acts("{system}/Oem/Example/Card/Actions/Card.Set", "/Type"), false},
		"an action beside another":               {at(mode, setAt+"#/Mode", ""), acts(resetAt, "/ResetType"), true},
		"a property that does a machine act":     {at(mode, card+"/Mode", ""), acts(cardAt, "/Mode"), false},
		"what waits where a machine act is":      {at(mode, setAt+"#/Mode", card+"/Mode"), acts(cardAt, "/Mode"), false},
		"a property beside one that does an act": {at(mode, card+"/Mode", ""), acts(cardAt, "/Boot"), true},
	} {
		_, ctx := carded()
		caps := placed(c.place)
		caps.MachineActs = c.acts
		if _, err := capability.New(ctx, caps); (err == nil) != c.ok || err != nil && !errors.Is(err, capability.ErrConfig) {
			t.Errorf("%s: New = %v, want taken %v", name, err, c.ok)
		}
	}
	const service, simple, push = "/redfish/v1/UpdateService", "/Actions/UpdateService.SimpleUpdate", "/Actions/Oem/Example.Push"
	const form = "/Actions/Oem/Example.Form"
	for name, c := range map[string]struct {
		at string
		ok bool
	}{
		"the system's reset":                  {"{system}/Actions/ComputerSystem.Reset", false},
		"the manager's reset":                 {"/redfish/v1/Managers/1/Actions/Manager.Reset", false},
		"the update service's":                {service + simple, false},
		"one that takes an image":             {service + push, false},
		"one that takes a form with an image": {service + form, false},
		"the clearing of a log it grows":      {selAt + "/Actions/LogService.ClearLog", false},
		"the clearing of another log":         {selAt + "2/Actions/LogService.ClearLog", true},
		"another of the update service's":     {service + "/Actions/Oem/Example.Set", true},
		"a reset of what is no system's":      {cardAt + "/Actions/Card.Reset", true},
	} {
		src, ctx := carded()
		src[service] = `{"HttpPushUri":"` + service + push + `","MultipartHttpPushUri":"` + service + form + `",` +
			`"Actions":{"#UpdateService.SimpleUpdate":{"target":"` + service +
			simple + `"}}}`
		ctx.Source = src
		caps := placed(at(mode, c.at+"#/Mode", ""))
		caps.EventLog = &platform.EventLog{Logs: map[string]platform.LogModel{"sel": {Service: selAt}}}
		if _, err := capability.New(ctx, caps); (err == nil) != c.ok || err != nil && !errors.Is(err, capability.ErrConfig) {
			t.Errorf("an action that is %s: New = %v, want taken %v", name, err, c.ok)
		}
	}
	src, ctx := carded()
	src[cardAt] = `{"Oem":{"Example":{"Policy":false}}}`
	ctx.Source, ctx.Paths = src, slices.Sorted(maps.Keys(src))
	twice := placed(at(link, cardAt+"#"+policyAt, ""))
	twice.StoredSettings = &platform.StoredSettings{Pointers: []platform.StoredPointer{{Pointer: policyAt, Kind: "boolean"}}}
	if _, err := capability.New(ctx, twice); !errors.Is(err, capability.ErrConfig) {
		t.Errorf("New with a choice at a place that is stored too = %v, want it refused", err)
	}
}

// answers is a capture whose resources are each answered with one status and head.
type answers struct {
	controller.Recorded
	status int
	head   []wire.Header
}

func (a answers) Captured(p string) (controller.Resource, bool) {
	res, ok := a.Recorded.Captured(p)
	res.Status, res.Header = a.status, a.head
	return res, ok
}

// cardSet writes the mode at a resource and at an action, the link at the resource as JSON has it, at the action too, and as
// text, and shows what waits of the mode and of the link at a resource of their own.
func cardSet(t testing.TB) *capability.Set {
	t.Helper()
	_, ctx := carded()
	s, err := capability.New(ctx, placed(
		platform.ChoicePlace{Choice: "card.mode", At: cardAt + "#/Mode", Pending: laterAt + "#/Mode"},
		platform.ChoicePlace{Choice: "card.link", At: cardAt + "#/Link", Pending: laterAt + "#/Link"},
		platform.ChoicePlace{Choice: "card.link", At: cardAt + "#/LinkText"},
		platform.ChoicePlace{Choice: "card.mode", At: setAt + "#/Mode"},
		platform.ChoicePlace{Choice: "card.link", At: setAt + "#/Link"}))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// chooses is a controller's act that stages value.
func chooses(choice, value string) machine.Choose {
	return machine.Choose{Component: "card", Choice: choice, Slot: statekey.Pending, Value: value}
}

func TestChoiceJudged(t *testing.T) {
	s := cardSet(t)
	for _, c := range []struct {
		pointer, value string
		want           controller.Verdict
		act            machine.Act
	}{
		{"/Mode", `"Plain"`, controller.Passed, chooses("mode", "Plain")},
		{"/Mode", `"Smart"`, controller.Passed, chooses("mode", "Smart")},
		{"/Mode", `"Other"`, controller.NotInList, nil},
		{"/Mode", `""`, controller.NotInList, nil},
		{"/Mode", `true`, controller.TypeError, nil},
		{"/Mode", `null`, controller.TypeError, nil},
		{"/Link", `true`, controller.Passed, chooses("link", "true")},
		{"/Link", `false`, controller.Passed, chooses("link", "false")},
		{"/Link", `"true"`, controller.TypeError, nil},
		{"/Link", `null`, controller.TypeError, nil},
		{"/Link", `1`, controller.TypeError, nil},
		{"/LinkText", `"true"`, controller.Passed, chooses("link", "true")},
		{"/LinkText", `true`, controller.TypeError, nil},
	} {
		p := prop(c.pointer, c.value)
		if got := s.Check(cardAt, p, nil); got != c.want {
			t.Errorf("a PATCH of %s to %s is judged %v, want %v", c.pointer, c.value, got, c.want)
		}
		if c.act != nil && s.Act(cardAt, []controller.Property{p}, nil) != c.act {
			t.Errorf("a PATCH of %s to %s does not %+v", c.pointer, c.value, c.act)
		}
		if c.pointer == "/LinkText" {
			continue
		}
		got := s.Action(setAt, []controller.Property{p}, nil)
		if got.Verdict != c.want || got.Act != c.act || got.Verdict != controller.Passed && got.Property != c.pointer[1:] {
			t.Errorf("a POST of %s as %s = %+v, want %v with %+v", c.pointer, c.value, got, c.want, c.act)
		}
	}
	two := []controller.Property{prop("/Mode", `"Plain"`), prop("/Link", `true`)}
	both := machine.ChooseAll{Choices: []machine.Choose{chooses("mode", "Plain"), chooses("link", "true")}}
	if act := s.Act(cardAt, two, nil); !reflect.DeepEqual(act, both) {
		t.Errorf("a PATCH of two choices does %+v, want %+v", act, both)
	}
	if got := s.Action(setAt, two, nil); got.Verdict != controller.Passed || !reflect.DeepEqual(got.Act, both) {
		t.Errorf("a POST of two choices = %+v, want %+v", got, both)
	}
	bad := []controller.Property{two[0], prop("/Link", `1`)}
	if got := s.Action(setAt, bad, nil); got.Verdict != controller.TypeError || got.Property != "Link" || got.Act != nil {
		t.Errorf("a POST of two choices, one no value of its own = %+v, want that one refused", got)
	}
	for _, props := range [][]controller.Property{{two[0], prop("/Other", `true`)}, {prop("/Other", `true`), two[0]}} {
		if act := s.Act(cardAt, props, nil); act != nil {
			t.Errorf("a PATCH of a choice beside what is none does %+v, want nothing", act)
		}
	}
	for name, props := range map[string][]controller.Property{"none": nil, "another": {prop("/Other", `"Plain"`)},
		"another beside a choice": {two[0], prop("/Other", `"Plain"`)}} {
		if got := s.Action(setAt, props, nil); got.Verdict != controller.Malformed || got.Act != nil {
			t.Errorf("a POST of %s = %+v, want it malformed", name, got)
		}
	}
	if got := s.Action(resetAt, two[:1], nil); got.Verdict != controller.Unjudged {
		t.Errorf("a POST of another action = %+v, want it left to others", got)
	}
	if got := s.Action(cardAt, two[:1], nil); got.Verdict != controller.Unjudged {
		t.Errorf("a POST to the resource that a PATCH writes = %+v, want it left to others", got)
	}
	if got := s.Properties(); len(got) != 3 || got[controller.Place{Path: cardAt, Pointer: "/LinkText"}].Class !=
		controller.WriteBound {
		t.Errorf("the choices class %v, want the three places of the resource alone", got)
	}
}

func TestChoiceShown(t *testing.T) {
	s := cardSet(t)
	type values = map[statekey.Key]string
	for name, c := range map[string]struct {
		holds       values
		card, later map[string]string
	}{
		"nothing held": {nil, map[string]string{}, map[string]string{}},
		"nothing staged": {values{"card.mode.active": "Plain", "card.link.active": "true"},
			map[string]string{"/Mode": `"Plain"`, "/Link": `true`, "/LinkText": `"true"`},
			map[string]string{"/Mode": `"Plain"`, "/Link": `true`}},
		"both staged": {values{"card.mode.active": "Plain", "card.mode.pending": "Smart", "card.link.active": "true",
			"card.link.pending": "false"}, map[string]string{"/Mode": `"Plain"`, "/Link": `true`, "/LinkText": `"true"`},
			map[string]string{"/Mode": `"Smart"`, "/Link": `false`}},
	} {
		for path, want := range map[string]map[string]string{cardAt: c.card, laterAt: c.later, setAt: {}} {
			if got := shownAt(s, path, snapOf(c.holds)); !maps.Equal(got, want) {
				t.Errorf("%s: %s shows %v, want %v", name, path, got, want)
			}
		}
	}
	_, ctx := carded()
	shared := built(t, ctx, placed(platform.ChoicePlace{Choice: "card.mode", At: cardAt + "#/Mode", Pending: cardAt + "#/Mode"}))
	got := shared.Shown(cardAt, nil, snapOf(values{"card.mode.active": "Smart", "card.mode.pending": "Plain"}))
	if len(got) != 1 || string(got[0].Value) != `"Plain"` {
		t.Errorf("one place for both shows %v, want what waits, once", got)
	}
	want := capability.ChoicePlace{Component: "card", Choice: "mode", Staged: controller.Place{Path: laterAt, Pointer: "/Mode"}}
	places, err := capability.ChoicePlaces(ctx, placed(platform.ChoicePlace{Choice: "card.mode", At: setAt + "#/Mode",
		Pending: laterAt + "#/Mode"}).Choices)
	if err != nil || !slices.Equal(places, []capability.ChoicePlace{want}) {
		t.Errorf("ChoicePlaces = %+v, %v; want no place that shows an action's parameter: %+v", places, err, want)
	}
}

// A write of a choice goes through what every write does: the account's role, the lockdown, If-Match and the family's forms,
// all of it or none, and leaves the machine as an operator's staging does.
func TestChoiceWritten(t *testing.T) {
	const at, staged = "/redfish/v1/Systems/1/Settings", statekey.Key("card.mode.pending")
	body := func(mode string) string { return `{"Oem":{"Synthetic":{"Mode":` + mode + `}}}` }
	b := bmcOf(t, machines.Named(t, "card"))
	tag := func() string {
		v, _ := wire.Get(b.send("GET", at, "", admin).Header, "ETag")
		return v
	}
	kept := func(what string) {
		t.Helper()
		if got := b.mailbox(staged); got != "" {
			t.Errorf("%s staged %q", what, got)
		}
	}
	b.wantRefused("a PATCH of no value of it", b.write("PATCH", at, body(`"Other"`)), b.errs.NotInList)
	b.wantRefused("a PATCH of true", b.write("PATCH", at, body(`true`)), b.errs.TypeError)
	b.wantRefused("a PATCH beside a property that takes none", b.write("PATCH", at,
		`{"Name":"x","Oem":{"Synthetic":{"Mode":"Plain"}}}`), b.errs.NotWritable)
	if a := b.send("PATCH", at, body(`"Plain"`), reader); a.Status != b.forbidden {
		t.Errorf("a reader's PATCH = %d, want %d", a.Status, b.forbidden)
	}
	b.sim.Lockdown(true)
	b.wantRefused("a PATCH in lockdown", b.write("PATCH", at, body(`"Plain"`)), b.errs.Lockdown)
	b.sim.Lockdown(false)
	kept("a PATCH refused")

	first := tag()
	matched := func(match string) controller.Answer {
		return b.sim.Do(t.Context(), &controller.Request{Method: "PATCH", Path: at, Body: []byte(body(`"Plain"`)),
			Header: []wire.Header{basic(admin), {Name: "If-Match", Value: match}}, Write: &controller.Write{
				Props: []controller.Property{prop("/Oem/Synthetic/Mode", `"Plain"`)}}})
	}
	b.wantRefused("a PATCH of a tag that is not the resource's", matched(`"0"`), b.errs.Precondition)
	kept("a PATCH of another tag")
	b.wantDone("a PATCH of its tag", matched(first))
	b.wantAt("once staged", at, "/Oem/Synthetic/Mode", `"Plain"`)

	held := func(b *bmc) map[statekey.Key]machine.Value {
		out := map[statekey.Key]machine.Value{}
		_, all := b.m.State()
		for _, c := range all {
			out[c.Key] = c.Value
		}
		return out
	}
	other := bmcOf(t, machines.Named(t, "card"))
	if r := other.m.Do(machine.Command{From: operator, Act: chooses("mode", "Plain")}); r.Outcome != machine.Applied {
		t.Fatalf("the operator's choice = %+v", r)
	}
	if got, want := held(b), held(other); got[staged].Text != "Plain" || !maps.Equal(got, want) {
		t.Errorf("a PATCH leaves the machine as %v, want as the operator's choice does, %v", got, want)
	}
}

// A PATCH of two choices of one resource stages both as one change of the machine, or neither.
func TestChoicesWritten(t *testing.T) {
	const at, set = "/redfish/v1/Systems/1/Settings", "platforms/card/controllers/bmc/L1.yaml"
	mode, port, again := statekey.Key("card.mode.pending"), statekey.Key("card.port.pending"), `, "Again": "off"`
	b := bmcOf(t, machines.CraftedNamed(t, "card",
		machines.Replace("platforms/card/hardware.yaml", "    choices:\n",
			"    choices:\n      port: {values: [\"off\", \"on\"], realisedBy: host-reset}\n"),
		machines.Replace("machines/card.yaml", "Card Settings, Oem: {Synthetic: {Mode: Smart",
			"Card Settings, Oem: {Synthetic: {Port: \"off\", Again: \"off\", Mode: Smart"),
		machines.Replace(set, "    places:\n", "    places:\n"+
			"      - {choice: card.port, at: \"{system}/Settings#/Oem/Synthetic/Port\"}\n"+
			"      - {choice: card.port, at: \"{system}/Settings#/Oem/Synthetic/Again\"}\n")))
	body := func(mode, port, more string) string {
		return `{"Oem":{"Synthetic":{"Mode":` + mode + `,"Port":` + port + more + `}}}`
	}
	seq := b.m.View().Seq()
	b.wantRefused("a PATCH of which the last is no value", b.write("PATCH", at, body(`"Plain"`, `"zq"`, "")), b.errs.NotInList)
	b.wantRefused("a PATCH of which the first is no value", b.write("PATCH", at, body(`true`, `"on"`, "")), b.errs.TypeError)
	b.wantRefused("a PATCH of two values for one choice", b.write("PATCH", at, body(`"Plain"`, `"on"`, again)),
		b.errs.Malformed)
	if got := b.m.View().Seq(); got != seq {
		t.Fatalf("PATCHes refused changed the machine: %d, want %d", got, seq)
	}
	b.wantDone("a PATCH of two choices", b.write("PATCH", at, body(`"Plain"`, `"on"`, "")))
	if m, l := b.mailbox(mode), b.mailbox(port); m != "Plain" || l != "on" {
		t.Errorf("a PATCH of two choices stages %q and %q, want both", m, l)
	}
	if got, _, _ := b.m.Events(seq); len(got) != 1 {
		t.Errorf("a PATCH of two choices is %d changes of the machine, want one", len(got))
	}
}

// A POST that holds nothing is taken with no body, with white space and with an empty object, and with annotations alone; one
// that cannot be read, or that names a property, does nothing.
func TestBarePost(t *testing.T) {
	const force = "/redfish/v1/Systems/1/Oem/Synthetic/Cycle"
	b := bmcOf(t, machines.Named(t, "card"))
	resets := func() string { return b.mailbox(statekey.Region("host", statekey.Resets)) }
	if r := b.m.Do(machine.Command{From: operator, Act: machine.Power{Computer: "host", Op: machine.On}}); r.Outcome !=
		machine.Applied {
		t.Fatalf("a power-on = %+v", r)
	}
	b.clk.Advance(powerOn)
	for body, taken := range map[string]bool{"": true, "  ": true, "{}": true, `{"@odata.id":"/x"}`: true, "{": false,
		"[]": false, `{"Force":true}`: false, `{"Force":{}}`: false} {
		was := resets()
		a := b.write("POST", force, body)
		b.clk.Advance(powerOn)
		if taken {
			b.wantDone("a POST of "+body, a)
		} else if a.Status/100 != 4 {
			t.Errorf("a POST of %s = %d, want it refused", body, a.Status)
		}
		if moved := resets() != was; moved != taken {
			t.Errorf("a POST of %q reset the computer: %v, want %v", body, moved, taken)
		}
	}
}
