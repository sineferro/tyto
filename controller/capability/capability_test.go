// SPDX-License-Identifier: BSD-3-Clause

package capability_test

import (
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/wire"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/capability"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/machinetest"
)

// The neutral capture's paths: a system with two boot options, its BIOS and settings object, a resource mirroring
// its boot order, a manager with a post code and a settings resource of its own, a media slot, and two parts holding
// a policy, one as a boolean and one as text.
const (
	sysAt     = "/redfish/v1/Systems/S"
	mgrAt     = "/redfish/v1/Managers/M"
	biosAt    = sysAt + "/Bios"
	pendingAt = biosAt + "/Pending"
	orderAt   = sysAt + "/Oem/Example/Order"
	postAt    = mgrAt + "/Oem/Example/Post"
	logAt     = mgrAt + "/Oem/Example/Log"
	mediaAt   = mgrAt + "/Media"
	slotAt    = mediaAt + "/Slot1"
	insertAt  = slotAt + "/Actions/VirtualMedia.InsertMedia"
	ejectAt   = slotAt + "/Actions/VirtualMedia.EjectMedia"
	portsAt   = sysAt + "/EthernetInterfaces"
	portAt    = portsAt + "/Eth0"
	bareAt    = portsAt + "/Eth1"
	nullAt    = portsAt + "/Eth2"
	partAt    = "/redfish/v1/Chassis/P1"
	textAt    = "/redfish/v1/Chassis/P2"
	policyAt  = "/Oem/Example/Policy"
	resetAt   = sysAt + "/Actions/ComputerSystem.Reset"
	accountAt = "/redfish/v1/AccountService/Accounts/1"
	selAt     = sysAt + "/LogServices/SEL"
	entriesAt = selAt + "/Entries"
	rootAt    = "/redfish/v1"
	eventsAt  = rootAt + "/EventService"
)

// neutral is a capture of the paths above, each answered 200 with its body.
type neutral map[string]string

func capture() neutral {
	return neutral{
		sysAt: `{"Boot":{"BootSourceOverrideEnabled":"Disabled","BootSourceOverrideTarget":"Pxe",` +
			`"BootSourceOverrideMode":"UEFI","BootOptions":{"@odata.id":"` + sysAt + `/BootOptions"},"BootOrder":["B1","B2"]},` +
			`"Bios":{"@odata.id":"` + biosAt + `"},"VirtualMedia":{"@odata.id":"` + mediaAt + `"},` +
			`"EthernetInterfaces":{"@odata.id":"` + portsAt + `"},` +
			`"Links":{"ManagedBy":[{"@odata.id":"` + mgrAt + `"}]},"Actions":{"#ComputerSystem.Reset":{"target":"` + resetAt +
			`","ResetType@Redfish.AllowableValues":["On","GracefulRestart"]}}}`,
		sysAt + "/BootOptions": `{"Members":[{"@odata.id":"` + sysAt + `/BootOptions/1"},` +
			`{"@odata.id":"` + sysAt + `/BootOptions/2"}]}`,
		sysAt + "/BootOptions/1": `{"Id":"1","BootOptionReference":"B1","DisplayName":"Net Card One"}`,
		sysAt + "/BootOptions/2": `{"Id":"2","BootOptionReference":"B2","DisplayName":"Disk Two"}`,
		biosAt: `{"@Redfish.Settings":{"SettingsObject":{"@odata.id":"` + pendingAt + `"}},` +
			`"Attributes":{"Mode":"Fast","Count":3,"Ratio":1.5,"Flag":true,"Label":"x","Opt":null}}`,
		pendingAt: `{"Attributes":{}}`,
		orderAt:   `{"Order":["Net:Card","Disk:Two","Shell"],"Mode":"UEFI"}`,
		postAt:    `{"Code":"B0"}`,
		logAt: `{"@odata.type":"#Log.v1_0_0.Log","Id":"Log","Name":"Log","Description":"d","Enabled":false,` +
			`"Server":"","Main~Host/Name":"","Password":null}`,
		mediaAt: `{"Members":[{"@odata.id":"` + slotAt + `"}]}`,
		slotAt: `{"Id":"Slot1","Actions":{"#VirtualMedia.InsertMedia":{"target":"` + insertAt + `"},` +
			`"#VirtualMedia.EjectMedia":{"target":"` + ejectAt + `"}}}`,
		portsAt:   `{"Members":[{"@odata.id":"` + portAt + `"},{"@odata.id":"` + bareAt + `"},{"@odata.id":"` + nullAt + `"}]}`,
		portAt:    `{"Id":"Eth0","LinkStatus":"LinkUp"}`,
		bareAt:    `{"Id":"Eth1"}`,
		nullAt:    `{"Id":"Eth2","LinkStatus":null}`,
		partAt:    `{"Oem":{"Example":{"Policy":false}}}`,
		textAt:    `{"Oem":{"Example":{"Policy":"false"}}}`,
		accountAt: `{"Id":"1","Oem":{"Example":{"Policy":true}}}`,
		selAt:     `{"Entries":{"@odata.id":"` + entriesAt + `"}}`,
		entriesAt: `{"Members":[]}`,
		rootAt:    `{"EventService":{"@odata.id":"` + eventsAt + `"}}`,
		eventsAt: `{"Subscriptions":{"@odata.id":"` + eventsAt + `/Subscriptions"},"ServerSentEventUri":"` + eventsAt +
			`/SSE","DeliveryRetryAttempts":3,"DeliveryRetryIntervalSeconds":60}`,
	}
}

func (n neutral) Captured(p string) (controller.Resource, bool) {
	b, ok := n[p]
	return controller.Resource{Status: 200, Header: []wire.Header{{Name: "Allow", Value: "GET, PATCH"}}, Body: []byte(b)}, ok
}

func (neutral) Query(string, string) (controller.Resource, bool) { return controller.Resource{}, false }
func (neutral) Example(profile.Form) (controller.Resource, bool) { return controller.Resource{}, false }
func (neutral) Head() []wire.Header                              { return nil }

// failing is a neutral capture that holds a failure at one path.
type failing struct {
	neutral
	at string
}

func (f failing) Captured(p string) (controller.Resource, bool) {
	res, ok := f.neutral.Captured(p)
	if p == f.at {
		res.Status = 404
	}
	return res, ok
}

// over is the neutral capture's context: the system, its computer, a POST of three states and the paths it holds.
func over(src neutral) capability.Context {
	return capability.Context{ID: "ctl", Source: src, Paths: slices.Sorted(maps.Keys(src)), System: sysAt,
		Computer: "host", Post: []string{"Init", "Memory", "Booted"}, Complete: "Booted",
		Enumerations: map[string][]string{"Mode": {"Fast", "Slow"}}, Systems: map[string]string{sysAt: "host"}}
}

// full names every capability, each with parameters over the neutral capture.
func full() platform.Capabilities {
	acts := map[string]platform.ResetAct{"GracefulRestart": platform.ActDCCycle}
	return platform.Capabilities{Reset: &platform.Reset{Acts: acts},
		BootOverride: &platform.BootOverride{}, BootOrder: &platform.BootOrder{},
		MirroredBootOrder: &platform.MirroredBootOrder{Resource: "{system}/Oem/Example/Order", Pointer: "/Order",
			ModePointer: "/Mode", Modes: []string{"UEFI", "Both"}, DeviceAfter: ":"},
		StagedSettings: &platform.StagedSettings{Object: "{system}/Bios/Pending"},
		StoredSettings: &platform.StoredSettings{Resources: []string{"{manager}/Oem/Example/Log"},
			Pointers: []platform.StoredPointer{{Pointer: policyAt, Kind: "boolean"}}},
		PostCode: &platform.PostCode{Resource: "{manager}/Oem/Example/Post", Pointer: "/Code", Off: "00",
			Init: []string{"I1", "I2"}},
		VirtualMedia: &platform.VirtualMedia{Protocols: []string{"HTTP", "CIFS"}},
		EventLog: &platform.EventLog{Logs: map[string]platform.LogModel{"sel": {Service: "{system}/LogServices/SEL",
			Capacity: 2, Full: "wrap", Entries: map[string]platform.LogEntry{"on": {On: []platform.LogTrigger{
				{Key: "host.power", To: "on"}}, EntryType: "Event", Severity: "OK", Message: "m"}}}}},
		EventService: &platform.EventService{Subscriptions: 1, Streams: 1, Timeout: time.Second}}
}

func built(t *testing.T, ctx capability.Context, caps platform.Capabilities) *capability.Set {
	t.Helper()
	s, err := capability.New(ctx, caps)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// snapOf is a machine snapshot holding values, each valid.
func snapOf(values map[statekey.Key]string) machine.Instant {
	state := map[statekey.Key]machine.Value{}
	for k, v := range values {
		state[k] = machine.Value{Text: v, Validity: machine.Valid}
	}
	return machinetest.New(clock.NewDriven(time.Unix(0, 0)), state).View()
}

func prop(pointer, value string) controller.Property {
	return controller.Property{Pointer: pointer, Value: json.RawMessage(value)}
}

// shownAt is what s shows at path from snap, each value by its pointer.
func shownAt(s *capability.Set, path string, snap machine.Instant) map[string]string {
	out := map[string]string{}
	for _, p := range s.Shown(path, nil, snap) {
		out[p.Pointer] = string(p.Value)
	}
	return out
}

// Every capability builds over a capture that holds what it needs; one that lacks it, or parameters it cannot run,
// is refused in the package's one error.
func TestNew(t *testing.T) {
	built(t, over(capture()), full())
	without := func(paths ...string) neutral {
		src := capture()
		for _, p := range paths {
			delete(src, p)
		}
		return src
	}
	edited := func(path, body string) neutral {
		src := capture()
		src[path] = body
		return src
	}
	for _, c := range []struct {
		name string
		src  neutral
		caps func(*platform.Capabilities)
		ctx  func(*capability.Context)
	}{
		{"a system not captured", without(sysAt), nil, nil},
		{"no computer", nil, nil, func(c *capability.Context) { c.Computer = "" }},
		{"an enablement the machine has no word for", nil, func(c *platform.Capabilities) {
			c.BootOverride = &platform.BootOverride{Enablements: []string{"Once", "Sometimes"}}
		}, nil},
		{"an enablement in the machine's own word", nil, func(c *platform.Capabilities) {
			c.BootOverride = &platform.BootOverride{Enablements: []string{"once"}}
		}, nil},
		{"boot options not captured", without(sysAt + "/BootOptions"), nil, nil},
		{"a boot option of no reference or id", edited(sysAt+"/BootOptions/2", `{"DisplayName":"x"}`), nil, nil},
		{"a settings object other than the one the BIOS links", nil, func(c *platform.Capabilities) {
			c.StagedSettings = &platform.StagedSettings{Object: "{system}/Bios/Other"}
		}, nil},
		{"a BIOS that links no settings object", edited(biosAt, `{"Attributes":{"Mode":"Fast"}}`), nil, nil},
		{"a BIOS attribute named with a slash", edited(biosAt, `{"@Redfish.Settings":{"SettingsObject":{"@odata.id":"`+
			pendingAt+`"}},"Attributes":{"a/b":1}}`), nil, nil},
		{"a stored resource not captured", without(logAt), nil, nil},
		{"a manager not linked", edited(sysAt, `{"Boot":{},"Bios":{"@odata.id":"`+biosAt+`"},"VirtualMedia":{"@odata.id":"`+
			mediaAt+`"}}`), nil, nil},
		{"a post code resource not captured", without(postAt), nil, nil},
		{"no booted post code", edited(postAt, `{"Code":""}`), nil, nil},
		{"no boot complete to follow", nil, nil, func(c *capability.Context) { c.Complete = "" }},
		{"media slots not captured", without(mediaAt), nil, nil},
		{"a slot of no id", edited(slotAt, `{"Actions":{}}`), nil, nil},
		{"a log service not captured", without(selAt), nil, nil},
		{"a log service that links no entries", edited(selAt, `{"Name":"SEL"}`), nil, nil},
		{"a log entry on no key", nil, func(c *platform.Capabilities) {
			c.EventLog.Logs["sel"].Entries["on"].On[0].Key = "power"
		}, nil},
		{"two logs at one service, one named through the system", nil, func(c *platform.Capabilities) {
			c.EventLog.Logs["other"] = platform.LogModel{Service: selAt, Capacity: 2, Full: "wrap",
				Entries: c.EventLog.Logs["sel"].Entries}
		}, nil},
		{"an event service and no log", nil, func(c *platform.Capabilities) { c.EventLog = nil }, nil},
		{"an event service the root does not link", edited(rootAt, `{}`), nil, nil},
		{"an event service that links no subscriptions", edited(eventsAt, `{"DeliveryRetryAttempts":3,`+
			`"DeliveryRetryIntervalSeconds":60}`), nil, nil},
		{"an event service that states no retries", edited(eventsAt, `{"Subscriptions":{"@odata.id":"/s"},`+
			`"DeliveryRetryIntervalSeconds":60}`), nil, nil},
		{"an event service that tries again past the bound", edited(eventsAt, `{"Subscriptions":{"@odata.id":"/s"},`+
			`"DeliveryRetryAttempts":11,"DeliveryRetryIntervalSeconds":60}`), nil, nil},
		{"an event service that waits past an hour between tries", edited(eventsAt, `{"Subscriptions":{"@odata.id":`+
			`"/s"},"DeliveryRetryAttempts":0,"DeliveryRetryIntervalSeconds":3601}`), nil, nil},
		{"an event service that waits no time between tries", edited(eventsAt, `{"Subscriptions":{"@odata.id":"/s"},`+
			`"DeliveryRetryAttempts":0,"DeliveryRetryIntervalSeconds":0}`), nil, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			src := c.src
			if src == nil {
				src = capture()
			}
			caps, ctx := full(), over(src)
			if c.caps != nil {
				c.caps(&caps)
			}
			if c.ctx != nil {
				c.ctx(&ctx)
			}
			if s, err := capability.New(ctx, caps); !errors.Is(err, capability.ErrConfig) || s != nil {
				t.Errorf("New = %v, %v; want refused", s, err)
			}
		})
	}
	t.Run("a log that the capture cannot grow is refused by its name and what is missing", func(t *testing.T) {
		const at = "/capabilities/event-log/logs/sel/service: "
		const gone = "the capture does not hold the Entries of the log service"
		for _, c := range []struct {
			name, want string
			src        controller.Recorded
		}{
			{"no log service", "the capture does not hold the log service", without(selAt)},
			{"no link", "the captured log service links no Entries", edited(selAt, `{"Name":"SEL"}`)},
			{"no Entries", gone, without(entriesAt)},
			{"Entries that are no object", gone, edited(entriesAt, `[]`)},
			{"Entries captured as a failure", gone, failing{capture(), entriesAt}},
		} {
			ctx := over(capture())
			ctx.Source = c.src
			_, err := capability.New(ctx, full())
			if l, ok := errors.AsType[*capability.LogError](err); !ok || l.Error() != at+c.want ||
				!errors.Is(err, capability.ErrConfig) {
				t.Errorf("%s: New = %v, want %q", c.name, err, at+c.want)
			}
		}
	})
	t.Run("a mirrored order the capture does not hold mirrors nothing", func(t *testing.T) {
		s := built(t, over(without(orderAt)), full())
		if _, bound := s.Properties()[controller.Place{Path: orderAt, Pointer: "/Order"}]; bound {
			t.Error("a mirrored order not captured is bound")
		}
	})
}

// The event log takes each log at the entries its captured service links, and the event service the retries and the
// stream its captured service states; an event service at its bounds is taken.
func TestEventsBuilt(t *testing.T) {
	w := built(t, over(capture()), full()).Writes(controller.Writes{})
	if len(w.Logs) != 1 || w.Logs[0].Name != "sel" || w.Logs[0].Service != selAt || w.Logs[0].Entries != entriesAt ||
		w.Logs[0].Model.Capacity != 2 {
		t.Errorf("logs %+v, want the SEL at its entries", w.Logs)
	}
	want := controller.Events{Subscriptions: eventsAt + "/Subscriptions", Stream: eventsAt + "/SSE",
		Retries: 3, Interval: time.Minute, EventService: platform.EventService{Subscriptions: 1, Streams: 1,
			Timeout: time.Second}}
	if w.Events == nil || *w.Events != want {
		t.Errorf("events %+v, want %+v", w.Events, want)
	}
	src := capture()
	src[eventsAt] = `{"Subscriptions":{"@odata.id":"/s"},"DeliveryRetryAttempts":10,"DeliveryRetryIntervalSeconds":3600}`
	if w := built(t, over(src), full()).Writes(controller.Writes{}); w.Events == nil || w.Events.Retries != 10 ||
		w.Events.Interval != time.Hour || w.Events.Stream != "" {
		t.Errorf("events %+v, want 10 retries an hour apart and no stream", w.Events)
	}
	caps := full()
	src = capture()
	src[mgrAt+"/Events"] = `{"Subscriptions":{"@odata.id":"/own"},"DeliveryRetryAttempts":1,` +
		`"DeliveryRetryIntervalSeconds":1}`
	caps.EventService.Service = "{manager}/Events"
	if w := built(t, over(src), caps).Writes(controller.Writes{}); w.Events == nil || w.Events.Subscriptions != "/own" {
		t.Errorf("events %+v, want the subscriptions of the service it names", w.Events)
	}
	caps.EventService = nil
	if w := built(t, over(capture()), caps).Writes(controller.Writes{}); w.Events != nil || len(w.Logs) != 1 {
		t.Errorf("a log alone gives events %+v and logs %+v, want the log and no service", w.Events, w.Logs)
	}
}

// A capability not named does not run: with the boot override alone, only the system's override is bound, there is no
// settings object, nothing is stored, no post code is shown and an eject is left unjudged.
func TestNotNamed(t *testing.T) {
	s := built(t, over(capture()), platform.Capabilities{BootOverride: &platform.BootOverride{}})
	for pl, rule := range s.Properties() {
		if pl.Path != sysAt || pl.Pointer == "/Boot/BootOrder" || rule.Class != controller.WriteBound {
			t.Errorf("%+v classed %+v with the boot override alone", pl, rule)
		}
	}
	if len(s.Properties()) != 4 || s.Settings() != nil || len(s.Sourced()) != 0 {
		t.Errorf("properties %v, settings %v, rows %v; want the override's four alone", s.Properties(),
			s.Settings(), s.Sourced())
	}
	if got := s.Action(ejectAt, nil, nil); got.Verdict != controller.Unjudged {
		t.Errorf("an eject with no virtual media = %+v", got)
	}
	if got := shownAt(s, postAt, snapOf(nil)); len(got) != 0 {
		t.Errorf("a post code shown with none named: %v", got)
	}
	none := built(t, over(capture()), platform.Capabilities{})
	if len(none.Properties()) != 0 || none.Act(sysAt, []controller.Property{prop("/Boot/BootOrder", `["B2","B1"]`)},
		snapOf(nil)) != nil {
		t.Error("a set naming nothing classes or acts")
	}
}

// Every capability the platform names has a builder, and a name with none is refused.
func TestBuilders(t *testing.T) {
	want := slices.Sorted(slices.Values(platform.CapabilityNames()))
	if got := capability.BuilderNames(); !slices.Equal(got, want) {
		t.Errorf("builders for %v, want one for each capability the platform names, %v", got, want)
	}
	defer capability.DropBuilder("virtual-media")()
	if s, err := capability.New(over(capture()), full()); !errors.Is(err, capability.ErrConfig) || s != nil {
		t.Errorf("New with a capability that has no builder = %v, %v; want it refused", s, err)
	}
	if _, err := capability.New(over(capture()), platform.Capabilities{BootOrder: &platform.BootOrder{}}); err != nil {
		t.Errorf("New with the capabilities that have builders = %v", err)
	}
}

// A system's reset and a slot's insert are each the action of the capability that owns it, with both on.
func TestActionDispatch(t *testing.T) {
	s := built(t, over(capture()), full())
	got := s.Action(resetAt, []controller.Property{prop("/ResetType", `"On"`)}, nil)
	if got.Verdict != controller.Passed || got.Act == nil {
		t.Errorf("a reset = %+v; want the reset capability's act", got)
	}
	image := []controller.Property{prop("/Image", `"http://h/i.iso"`), prop("/TransferProtocolType", `"HTTP"`)}
	got = s.Action(insertAt, image, nil)
	if _, media := got.Act.(machine.Media); got.Verdict != controller.Passed || !media {
		t.Errorf("an insert = %+v; want the media capability's act", got)
	}
	if got := s.Action(sysAt+"/Actions/Other.Do", nil, nil); got.Verdict != controller.Unjudged {
		t.Errorf("an action no capability owns = %+v", got)
	}
}

// A reset is the reset capability's action: its ResetType is judged against what the system advertises, and does
// the act the set gives it over the DMTF defaults.
func TestReset(t *testing.T) {
	reset := func(s *capability.Set, rt string) controller.ActionOutcome {
		return s.Action(resetAt, []controller.Property{prop("/ResetType", `"`+rt+`"`)}, nil)
	}
	t.Run("a named act is done in place of the default, and the others keep theirs", func(t *testing.T) {
		s := built(t, over(capture()), full())
		if got := reset(s, "GracefulRestart"); got.Verdict != controller.Passed ||
			got.Act != (machine.Reset{Target: "host", Class: machine.DCCycle}) {
			t.Errorf("GracefulRestart = %+v; want the act the set names", got)
		}
		if got := reset(s, "On"); got.Verdict != controller.Passed ||
			got.Act != (machine.Power{Computer: "host", Op: machine.On}) {
			t.Errorf("On = %+v; want the default", got)
		}
	})
	t.Run("every act the platform lists is a machine act", func(t *testing.T) {
		for _, act := range platform.ResetActs {
			caps := full()
			caps.Reset = &platform.Reset{Acts: map[string]platform.ResetAct{"On": act}}
			if got := reset(built(t, over(capture()), caps), "On"); got.Verdict != controller.Passed || got.Act == nil {
				t.Errorf("act %s = %+v", act, got)
			}
		}
	})
	t.Run("a forced DC cycle is a DC cycle that is forced", func(t *testing.T) {
		caps := full()
		caps.Reset = &platform.Reset{Acts: map[string]platform.ResetAct{"On": platform.ActDCCycleForced}}
		want := machine.Reset{Target: "host", Class: machine.DCCycle, Forced: true}
		if got := reset(built(t, over(capture()), caps), "On"); got.Act != want {
			t.Errorf("dc-cycle-forced = %+v, want %+v", got.Act, want)
		}
	})
	t.Run("a type the system does not advertise, one not a string, or a body not one type is refused", func(t *testing.T) {
		s := built(t, over(capture()), full())
		for _, c := range []struct {
			name  string
			props []controller.Property
			want  controller.Verdict
		}{
			{"a type not advertised", []controller.Property{prop("/ResetType", `"Bogus"`)}, controller.NotInList},
			{"a type not a string", []controller.Property{prop("/ResetType", `7`)}, controller.TypeError},
			{"no type", nil, controller.Malformed},
			{"another property", []controller.Property{prop("/Other", `"On"`)}, controller.Malformed},
			{"two properties", []controller.Property{prop("/ResetType", `"On"`), prop("/Other", `1`)}, controller.Malformed},
		} {
			if got := s.Action(resetAt, c.props, nil); got.Verdict != c.want || got.Act != nil {
				t.Errorf("%s = %+v; want %v and no act", c.name, got, c.want)
			}
		}
	})
	t.Run("a set without the capability leaves a reset to the controller's unsupported answer", func(t *testing.T) {
		caps := full()
		caps.Reset = nil
		got := built(t, over(capture()), caps).Action(resetAt, []controller.Property{prop("/ResetType", `"On"`)}, nil)
		if got.Verdict != controller.Unjudged {
			t.Errorf("a reset with the capability off = %+v", got)
		}
	})
	t.Run("an action that is no system's reset is not the capability's", func(t *testing.T) {
		got := built(t, over(capture()), full()).Action(sysAt+"/Actions/Other.Reset", []controller.Property{
			prop("/ResetType", `"On"`)}, nil)
		if got.Verdict != controller.Unjudged {
			t.Errorf("another action = %+v", got)
		}
	})
}

// A password change keeps the account's sessions only where the set names the capability for it.
func TestPasswordKeepsSessions(t *testing.T) {
	caps := full()
	caps.PasswordKeepsSessions = &platform.PasswordKeepsSessions{}
	if w := built(t, over(capture()), caps).Writes(controller.Writes{}); !w.KeepSessions {
		t.Error("a set naming password-keeps-sessions writes without it")
	}
	if w := built(t, over(capture()), full()).Writes(controller.Writes{}); w.KeepSessions {
		t.Error("a set not naming password-keeps-sessions keeps the sessions")
	}
}

// A clean reset keeps the sessions only where the set names the capability for it.
func TestResetKeepsSessions(t *testing.T) {
	caps := full()
	caps.ResetKeepsSessions = &platform.ResetKeepsSessions{}
	if w := built(t, over(capture()), caps).Writes(controller.Writes{}); !w.ResetKeepsSessions || w.KeepSessions {
		t.Errorf("a set naming reset-keeps-sessions writes %v for a reset and %v for a password, want it alone",
			w.ResetKeepsSessions, w.KeepSessions)
	}
	if w := built(t, over(capture()), full()).Writes(controller.Writes{}); w.ResetKeepsSessions {
		t.Error("a set not naming reset-keeps-sessions keeps the sessions across a reset")
	}
}

// The boot override takes the enablements and modes its parameters list, or the defaults; a next boot one of the boot
// options or null; and the boot order a permutation of them. An order written alone is the order's act; with the
// override it travels in the override's act.
func TestOverrideAndOrder(t *testing.T) {
	s := built(t, over(capture()), full())
	limited := full()
	limited.BootOverride = &platform.BootOverride{Modes: []string{"Legacy"}, Enablements: []string{"Once"}}
	l := built(t, over(capture()), limited)
	for _, c := range []struct {
		set     *capability.Set
		pointer string
		value   string
		want    controller.Verdict
	}{
		{s, "/Boot/BootSourceOverrideEnabled", `"Continuous"`, controller.Passed},
		{l, "/Boot/BootSourceOverrideEnabled", `"Continuous"`, controller.NotInList},
		{l, "/Boot/BootSourceOverrideEnabled", `"Once"`, controller.Passed},
		{s, "/Boot/BootSourceOverrideMode", `"Legacy"`, controller.Passed},
		{s, "/Boot/BootSourceOverrideMode", `1`, controller.TypeError},
		{l, "/Boot/BootSourceOverrideMode", `"UEFI"`, controller.NotInList},
		{s, "/Boot/BootNext", `"B2"`, controller.Passed},
		{s, "/Boot/BootNext", `null`, controller.Passed},
		{s, "/Boot/BootNext", `"B9"`, controller.NotInList},
		{s, "/Boot/BootOrder", `["B2","B1"]`, controller.Passed},
		{s, "/Boot/BootOrder", `["B2","B2"]`, controller.NotInList},
		{s, "/Boot/BootOrder", `["B2"]`, controller.NotInList},
		{s, "/Boot/BootOrder", `"B2"`, controller.TypeError},
		{s, "/Boot/BootSourceOverrideTarget", `"Cd"`, controller.Unjudged},
	} {
		if got := c.set.Check(sysAt, prop(c.pointer, c.value), nil); got != c.want {
			t.Errorf("%s = %s: %v, want %v", c.pointer, c.value, got, c.want)
		}
	}
	snap := snapOf(nil)
	order := []controller.Property{prop("/Boot/BootOrder", `["B2","B1"]`)}
	if got := s.Act(sysAt, order, snap); !slices.Equal(got.(machine.BootOrder).Entries, []string{"B2", "B1"}) {
		t.Errorf("an order alone acts %+v", got)
	}
	got, ok := s.Act(sysAt, append(order, prop("/Boot/BootSourceOverrideEnabled", `"Once"`)), snap).(machine.Boot)
	if !ok || got.Target != "Pxe" || got.Mode != "UEFI" || got.Disabled || !slices.Equal(got.Order, []string{"B2", "B1"}) {
		t.Errorf("an order with an override acts %+v, want the captured target and mode with the order", got)
	}
	if shown := shownAt(s, sysAt, snapOf(map[statekey.Key]string{statekey.Region("host", statekey.BootEntries): `["B2","B1"]`,
		statekey.Region("host", statekey.BootTarget): "Cd"})); shown["/Boot/BootOrder"] != `["B2","B1"]` ||
		shown["/Boot/BootSourceOverrideTarget"] != `"Cd"` || shown["/Boot/BootSourceOverrideEnabled"] != `"Disabled"` {
		t.Errorf("shown %v, want the machine's order and target, the override disabled", shown)
	}
	ordered := built(t, over(capture()), platform.Capabilities{BootOrder: &platform.BootOrder{}})
	if props := ordered.Properties(); len(props) != 1 || props[controller.Place{Path: sysAt, Pointer: "/Boot/BootOrder"}].Class !=
		controller.WriteBound {
		t.Errorf("the boot order alone classes %v, want the order alone", props)
	}
}

// What a one-time override's target shows once a boot took it: none by default, the target the boot took where the
// capability keeps it or the capture lists no none, and a write of Once alone then arms that target.
func TestTargetAfterOnce(t *testing.T) {
	boot := func(listed string) neutral {
		src := capture()
		src[sysAt] = strings.Replace(src[sysAt], `"Boot":{`, `"Boot":{"BootNext":"B1",`+listed, 1)
		return src
	}
	const target = "/Boot/BootSourceOverrideTarget"
	spent := snapOf(map[statekey.Key]string{statekey.Region("host", statekey.BootConsumed): "Cd"})
	once := []controller.Property{prop("/Boot/BootSourceOverrideEnabled", `"Once"`)}
	for _, c := range []struct {
		name   string
		src    neutral
		after  string
		target string
	}{
		{"by default", boot(""), "", `"None"`},
		{"none, with none listed", boot(`"BootSourceOverrideTarget@Redfish.AllowableValues":["None","Cd"],`), "none", `"None"`},
		{"none, with no list", boot(""), "none", `"None"`},
		{"keep", boot(""), "keep", `"Cd"`},
		{"keep, with none listed", boot(`"BootSourceOverrideTarget@Redfish.AllowableValues":["None","Cd"],`), "keep", `"Cd"`},
		{"the default, with a list that lacks none", boot(`"BootSourceOverrideTarget@Redfish.AllowableValues":["Pxe","Cd"],`),
			"", `"Cd"`},
		{"none, with a list that lacks none", boot(`"BootSourceOverrideTarget@Redfish.AllowableValues":["Pxe","Cd"],`),
			"none", `"Cd"`},
		{"none, with a null list", boot(`"BootSourceOverrideTarget@Redfish.AllowableValues":null,`), "none", `"None"`},
		{"none, with a malformed list", boot(`"BootSourceOverrideTarget@Redfish.AllowableValues":["Pxe",1],`), "none", `"None"`},
		{"none, with a string for a list", boot(`"BootSourceOverrideTarget@Redfish.AllowableValues":"Pxe",`), "none", `"None"`},
		{"none, with an empty list", boot(`"BootSourceOverrideTarget@Redfish.AllowableValues":[],`), "none", `"Cd"`},
		{"the default, with an empty list", boot(`"BootSourceOverrideTarget@Redfish.AllowableValues":[],`), "", `"Cd"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := built(t, over(c.src), platform.Capabilities{BootOverride: &platform.BootOverride{TargetAfterOnce: c.after}})
			shown := shownAt(s, sysAt, spent)
			if shown[target] != c.target || shown["/Boot/BootSourceOverrideEnabled"] != `"Disabled"` ||
				shown["/Boot/BootNext"] != "null" {
				t.Errorf("shown %v, want target %s, Disabled and a null next boot", shown, c.target)
			}
			arms, ok := s.Act(sysAt, once, spent).(machine.Boot)
			if !ok || arms.Target != strings.Trim(c.target, `"`) || arms.Disabled || arms.Continuous {
				t.Errorf("a write of Once alone acts %+v, want it to arm the target shown", arms)
			}

		})
	}
}

// A set that states none for the target after a one-time boot on a capture that lists no none states what never
// happens, and the set remarks on it; stating it where it holds, or leaving it out, is no remark.
func TestTargetAfterOnceRemark(t *testing.T) {
	const allowed = `"BootSourceOverrideTarget@Redfish.AllowableValues":`
	for _, c := range []struct {
		name, list, after string
		remarks           int
	}{
		{"none, with a list that lacks none", `["Pxe","Cd"]`, "none", 1},
		{"none, with an empty list", `[]`, "none", 1},
		{"none, with none listed", `["None","Cd"]`, "none", 0},
		{"none, with no list", ``, "none", 0},
		{"none, with a null list", `null`, "none", 0},
		{"the default, with a list that lacks none", `["Pxe","Cd"]`, "", 0},
		{"keep, with a list that lacks none", `["Pxe","Cd"]`, "keep", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			src := capture()
			if c.list != "" {
				src[sysAt] = strings.Replace(src[sysAt], `"Boot":{`, `"Boot":{`+allowed+c.list+`,`, 1)
			}
			s := built(t, over(src), platform.Capabilities{BootOverride: &platform.BootOverride{TargetAfterOnce: c.after}})
			if got := s.Remarks(); len(got) != c.remarks {
				t.Errorf("Remarks = %q, want %d", got, c.remarks)
			}
		})
	}
}

// remarksOn are the remarks of the set that caps names over n as src has it.
func remarksOn(t *testing.T, n neutral, src controller.Recorded, caps platform.Capabilities) []string {
	t.Helper()
	ctx := over(n)
	ctx.Source = src
	return built(t, ctx, caps).Remarks()
}

// A resource that a capability has a client PATCH, and whose capture does not allow it, is remarked on once however many of its
// properties are written: the controller answers every such PATCH as a method not allowed.
func TestPatchNotAllowedRemark(t *testing.T) {
	const pending = sysAt + "/Settings"
	src := capture()
	src[pending] = `{"Name":"Pending"}`
	caps := platform.Capabilities{BootOverride: &platform.BootOverride{}, BootOrder: &platform.BootOrder{Settings: pending},
		MachineActs: &platform.MachineActs{Acts: []platform.MachineAct{
			{Path: sysAt + "/Actions/Oem/Force", Pointer: "/A", Value: "b", Act: platform.ActACCycle, Method: "POST"},
			{Path: sysAt + "/NotCaptured", Pointer: "/A", Value: "b", Act: platform.ActACCycle}}}}
	lacks := func(why string) []string {
		var out []string
		for _, path := range []string{sysAt, pending} {
			out = append(out, "has a client PATCH "+path+", whose capture gives "+why+
				", so that every PATCH of it is answered 405: add PATCH to the Allow of the resource in the capture")
		}
		return out
	}
	for name, c := range map[string]struct {
		src  controller.Recorded
		want []string
	}{
		"an Allow with PATCH": {headed{src, "GET, PATCH"}, nil},
		"no Allow":            {allowless{src}, lacks("no Allow")},
	} {
		if got := remarksOn(t, src, c.src, caps); !slices.Equal(got, c.want) {
			t.Errorf("%s: Remarks = %q, want %q", name, got, c.want)
		}
	}
	caps.BootOrder = nil
	if got := remarksOn(t, src, headed{src, "GET"}, caps); !slices.Equal(got, lacks("an Allow without it")[:1]) {
		t.Errorf("an Allow without PATCH: Remarks = %q, want one of the system", got)
	}
}

// mixed is a capture whose resources hold no Allow, but one that has a client PATCH it.
type mixed struct {
	neutral
	patched string
}

func (m mixed) Captured(p string) (controller.Resource, bool) {
	if p == m.patched {
		return m.neutral.Captured(p)
	}
	return allowless{m.neutral}.Captured(p)
}

// Settings stored by pointer name no resource: that some which hold the pointer are read only is as it should be, and only a
// pointer that no client can write at all is remarked on, once.
func TestStoredPointerRemark(t *testing.T) {
	const a, b = "/redfish/v1/Kept/A", "/redfish/v1/Kept/B"
	src := capture()
	src[a], src[b] = `{"Depth":1}`, `{"Depth":2}`
	caps := platform.Capabilities{StoredSettings: &platform.StoredSettings{
		Pointers: []platform.StoredPointer{{Pointer: "/Depth", Kind: "number"}}}}
	for _, patched := range []string{a, b} {
		if got := remarksOn(t, src, mixed{src, patched}, caps); len(got) != 0 {
			t.Errorf("a pointer that %s alone takes: Remarks = %q, want none", patched, got)
		}
	}
	if got := remarksOn(t, capture(), allowless{capture()}, caps); len(got) != 0 {
		t.Errorf("a pointer that nothing holds: Remarks = %q, want none", got)
	}
	want := []string{"keeps /Depth, and the capture gives no resource that holds it an Allow with PATCH, so that every PATCH " +
		"of it is answered 405: add PATCH to the Allow of each resource that takes one in the capture"}
	if got := remarksOn(t, src, allowless{src}, caps); !slices.Equal(got, want) {
		t.Errorf("a pointer that none takes: Remarks = %q, want %q", got, want)
	}
	caps.StoredSettings.Resources = []string{a}
	if got := remarksOn(t, src, mixed{src, b}, caps); len(got) != 1 || !strings.Contains(got[0], a+", ") {
		t.Errorf("a resource named beside the pointer: Remarks = %q, want one of it", got)
	}
}

// What a set refuses to a client in any case, and what only an action writes, is no PATCH that its capture ought to allow.
func TestPatchRefusedIsNoRemark(t *testing.T) {
	media := platform.Capabilities{VirtualMedia: &platform.VirtualMedia{}}
	if got := remarksOn(t, capture(), allowless{capture()}, media); len(got) != 0 {
		t.Errorf("virtual media: Remarks = %q, want none", got)
	}
	refusing := platform.Capabilities{StagedSettings: &platform.StagedSettings{LivePatch: "refuse"}}
	got := remarksOn(t, capture(), allowless{capture()}, refusing)
	if len(got) != 1 || !strings.Contains(got[0], "/Bios/Pending, ") {
		t.Errorf("staged settings whose live ones are refused: Remarks = %q, want one of their settings object", got)
	}
}

// A mirrored boot order takes its modes and entries it holds, each once; it stages the entries asked for first and
// the system's order with the options they name first, the device after the rule's separator found in an option's
// display name; it shows the machine's mode and order.
func TestMirroredBootOrder(t *testing.T) {
	s := built(t, over(capture()), full())
	for _, c := range []struct {
		pointer, value string
		want           controller.Verdict
	}{
		{"/Mode", `"Both"`, controller.Passed}, {"/Mode", `["UEFI"]`, controller.Passed},
		{"/Mode", `"Legacy"`, controller.NotInList}, {"/Mode", `["UEFI","Both"]`, controller.TypeError},
		{"/Order", `["Shell","Net:Card"]`, controller.Passed}, {"/Order", `["Nowhere"]`, controller.NotInList},
		{"/Order", `["Shell","Shell"]`, controller.NotInList}, {"/Order", `[]`, controller.NotInList},
		{"/Order", `"Shell"`, controller.TypeError},
	} {
		if got := s.Check(orderAt, prop(c.pointer, c.value), nil); got != c.want {
			t.Errorf("%s = %s: %v, want %v", c.pointer, c.value, got, c.want)
		}
	}
	act := s.Act(orderAt, []controller.Property{prop("/Mode", `["Both"]`), prop("/Order", `["Disk:Two"]`)}, snapOf(nil))
	want := machine.Stage{Computer: "host", Settings: map[string]string{statekey.BootMode: "Both",
		"Order/Order": `["Disk:Two","Net:Card","Shell"]`, statekey.BootEntries: `["B2","B1"]`}}
	if got, ok := act.(machine.Stage); !ok || !maps.Equal(got.Settings, want.Settings) || got.Now {
		t.Errorf("acts %+v, want %+v", act, want)
	}
	if got := shownAt(s, orderAt, snapOf(nil)); len(got) != 0 {
		t.Errorf("shown %v before the machine holds anything, want the capture", got)
	}
	got := shownAt(s, orderAt, snapOf(map[statekey.Key]string{statekey.Region("host", statekey.BootEntries): `["B2","B1"]`,
		statekey.Region("host", statekey.BootMode): "Both"}))
	if got["/Order"] != `["Disk:Two","Net:Card","Shell"]` || got["/Mode"] != `"Both"` {
		t.Errorf("shown %v, want the entries in the machine's order, the mode", got)
	}
}

// A PATCH of some of the entries puts those first as asked and the rest after them as they were shown, whatever the
// captured boot order lacks; the staged system order names every option the entries do.
func TestMirroredBootOrderOfSomeEntries(t *testing.T) {
	for _, c := range []struct {
		name, captured, entries, held, asked string
		staged, system                       string
	}{
		{"no captured boot order", ``, `["Net:Card","Disk:Two","Shell"]`, ``, `["Disk:Two"]`,
			`["Disk:Two","Net:Card","Shell"]`, `["B2","B1"]`},
		{"one that lacks the other option", `,"BootOrder":["B2"]`, `["Net:Card","Disk:Two","Shell"]`, ``, `["Disk:Two"]`,
			`["Disk:Two","Net:Card","Shell"]`, `["B2","B1"]`},
		{"the rest as shown", `,"BootOrder":["B1","B2"]`, `["Net:Card","Shell","Disk:Two"]`, `["B2","B1"]`, `["Net:Card"]`,
			`["Net:Card","Disk:Two","Shell"]`, `["B1","B2"]`},
		{"one that holds an option twice", `,"BootOrder":["B1","B2","B2"]`, `["Disk:Two","Net:Card","Shell"]`, ``, `["Net:Card"]`,
			`["Net:Card","Disk:Two","Shell"]`, `["B1","B2"]`},
	} {
		t.Run(c.name, func(t *testing.T) {
			src := capture()
			src[sysAt] = strings.Replace(src[sysAt], `,"BootOrder":["B1","B2"]`, c.captured, 1)
			src[orderAt] = `{"Order":` + c.entries + `,"Mode":"UEFI"}`
			s := built(t, over(src), platform.Capabilities{MirroredBootOrder: full().MirroredBootOrder})
			state := map[statekey.Key]string{}
			if c.held != "" {
				state[statekey.Region("host", statekey.BootEntries)] = c.held
			}
			act := s.Act(orderAt, []controller.Property{prop("/Order", c.asked)}, snapOf(state)).(machine.Stage)
			if act.Settings["Order/Order"] != c.staged || act.Settings[statekey.BootEntries] != c.system {
				t.Fatalf("stages %v, want the entries %s and the options %s", act.Settings, c.staged, c.system)
			}
			got := shownAt(s, orderAt, snapOf(map[statekey.Key]string{
				statekey.Region("host", statekey.BootEntries): act.Settings[statekey.BootEntries],
				statekey.Setting("host", "Order/Order"):       act.Settings["Order/Order"]}))
			if c.staged != c.entries && got["/Order"] != c.staged {
				t.Errorf("then shows %s, want %s", got["/Order"], c.staged)
			}
		})
	}
}

// The staged settings' switches, each in both positions: a write of the current settings staged or refused; the
// settings object showing the changes alone or every attribute; and the changes applied at the next POST or at once.
func TestStagedSwitches(t *testing.T) {
	with := func(s platform.StagedSettings) *capability.Set {
		caps := full()
		caps.StagedSettings = &s
		return built(t, over(capture()), caps)
	}
	attr := controller.Place{Path: biosAt, Pointer: "/Attributes/Mode"}
	t.Run("livePatch", func(t *testing.T) {
		stage, refuse := with(platform.StagedSettings{LivePatch: "stage"}), with(platform.StagedSettings{LivePatch: "refuse"})
		if !maps.Equal(stage.Settings(), map[string]string{biosAt: pendingAt}) || stage.Properties()[attr].ReadOnly {
			t.Errorf("staged: settings %v, the current %+v; want writes staged", stage.Settings(), stage.Properties()[attr])
		}
		if refuse.Settings() != nil || !refuse.Properties()[attr].ReadOnly {
			t.Errorf("refused: settings %v, the current %+v; want it read-only", refuse.Settings(), refuse.Properties()[attr])
		}
	})
	t.Run("copy", func(t *testing.T) {
		snap := snapOf(map[statekey.Key]string{statekey.Staged("host", "Count"): "7", statekey.Setting("host", "Flag"): "false"})
		if got := shownAt(with(platform.StagedSettings{Copy: "delta"}), pendingAt, snap); got["/Attributes"] != `{"Count":7}` {
			t.Errorf("a delta shows %v, want the change alone", got)
		}
		want := `{"Mode":"Fast","Count":7,"Ratio":1.5,"Flag":false,"Label":"x","Opt":null}`
		if got := shownAt(with(platform.StagedSettings{Copy: "full"}), pendingAt, snap); got["/Attributes"] != want {
			t.Errorf("a full copy shows %v, want %s", got, want)
		}
	})
	t.Run("applyOn", func(t *testing.T) {
		write := []controller.Property{prop("/Attributes/Count", `"8"`)}
		for apply, now := range map[string]bool{"next-post": false, "immediate": true} {
			got, ok := with(platform.StagedSettings{ApplyOn: apply}).Act(pendingAt, write, nil).(machine.Stage)
			if !ok || got.Now != now || got.Settings["Count"] != "8" {
				t.Errorf("%s acts %+v, want the count staged, now %v", apply, got, now)
			}
		}
	})
}

// The staged settings judge each attribute by its enumeration, else its captured kind; they show the current
// settings at the live resource, and list the registry they stand in for and each free attribute.
func TestStagedSettings(t *testing.T) {
	s := built(t, over(capture()), full())
	for _, c := range []struct {
		pointer, value string
		want           controller.Verdict
	}{
		{"/Attributes/Mode", `"Slow"`, controller.Passed}, {"/Attributes/Mode", `"Off"`, controller.NotInList},
		{"/Attributes/Mode", `1`, controller.TypeError}, {"/Attributes/Count", `"-4"`, controller.Passed},
		{"/Attributes/Count", `1.5`, controller.TypeError}, {"/Attributes/Ratio", `"2.5"`, controller.Passed},
		{"/Attributes/Ratio", `"x"`, controller.TypeError}, {"/Attributes/Ratio", `" 2.5"`, controller.TypeError},
		{"/Attributes/Flag", `"false"`, controller.Passed},
		{"/Attributes/Flag", `"no"`, controller.TypeError}, {"/Attributes/Opt", `null`, controller.Passed},
		{"/Attributes/Opt", `"y"`, controller.Passed},
		{"/Attributes/Opt", `3`, controller.TypeError}, {"/Attributes", `{}`, controller.Unjudged},
	} {
		if got := s.Check(pendingAt, prop(c.pointer, c.value), nil); got != c.want {
			t.Errorf("%s = %s: %v, want %v", c.pointer, c.value, got, c.want)
		}
	}
	act, _ := s.Act(pendingAt, []controller.Property{prop("/Attributes/Count", `"-04"`), prop("/Attributes/Flag", `"true"`),
		prop("/Attributes/Opt", `"y"`)}, nil).(machine.Stage)
	if !maps.Equal(act.Settings, map[string]string{"Count": "-4", "Flag": "true", "Opt": `"y"`}) {
		t.Errorf("staged %v, want each value in its captured kind", act.Settings)
	}
	if got := shownAt(s, biosAt, snapOf(map[statekey.Key]string{statekey.Setting("host", "Count"): "9",
		statekey.Setting("host", "Label"): "{"})); !maps.Equal(got, map[string]string{"/Attributes/Count": "9"}) {
		t.Errorf("the current settings show %v, want the machine's JSON values alone", got)
	}
	var names []string
	for _, r := range s.Sourced() {
		names = append(names, r.Name)
	}
	if !slices.Contains(names, "BIOS attribute registry") || !slices.Contains(names, "BIOS enumeration of Label") ||
		!slices.Contains(names, "BIOS enumeration of Opt") || slices.Contains(names, "BIOS enumeration of Mode") {
		t.Errorf("rows %v, want the registry and each free attribute", names)
	}
}

// Stored settings keep each property of a resource named but its annotations and identity, and a pointer wherever a
// captured body holds a value of its kind there; a resource kept whole is listed by the controller's name.
func TestStoredSettings(t *testing.T) {
	stored := func(s *capability.Set) []string {
		var out []string
		for pl, r := range s.Properties() {
			if r.Class == controller.WriteStored {
				out = append(out, pl.Path+"#"+pl.Pointer)
			}
		}
		slices.Sort(out)
		return out
	}
	want := []string{partAt + "#" + policyAt, logAt + "#/Enabled", logAt + "#/Main~0Host~1Name", logAt + "#/Server"}
	ctx := over(capture())
	ctx.Paths = append(ctx.Paths, "/redfish/v1/Chassis/Missing")
	s := built(t, ctx, full())
	if got := stored(s); !slices.Equal(got, want) {
		t.Errorf("stored %q, want %q", got, want)
	}
	if rows := s.Sourced(); !slices.ContainsFunc(rows, func(r profile.Sourced) bool {
		return r.Name == "CTL settings stored" && r.Value == "Log: every property but annotations and identity, stored as written"
	}) {
		t.Errorf("rows %+v, want the log listed", rows)
	}
	caps := full()
	caps.StoredSettings = &platform.StoredSettings{Pointers: []platform.StoredPointer{{Pointer: policyAt, Kind: "string"}}}
	if got := stored(built(t, over(capture()), caps)); !slices.Equal(got, []string{textAt + "#" + policyAt}) {
		t.Errorf("stored as text %q, want the text policy alone", got)
	}
	src := capture()
	for at, held := range map[string]string{"none": `[]`, "texts": `["a","",null]`, "numbers": `["a",1]`, "objects": `[{}]`,
		"lists": `[["a"]]`, "text": `"a"`, "null": `null`, "object": `{"a":"b"}`} {
		src[mgrAt+"/"+at] = `{"NTP":{"Servers":` + held + `}}`
	}
	caps.StoredSettings = &platform.StoredSettings{Pointers: []platform.StoredPointer{{Pointer: "/NTP/Servers", Kind: "strings"}}}
	lists := built(t, over(src), caps)
	want = []string{mgrAt + "/none#/NTP/Servers", mgrAt + "/texts#/NTP/Servers"}
	if got := stored(lists); !slices.Equal(got, want) {
		t.Errorf("stored as lists of texts %q, want %q", got, want)
	}
	if at := (controller.Place{Path: mgrAt + "/none", Pointer: "/NTP/Servers"}); !lists.Properties()[at].Strings {
		t.Error("a list of texts takes elements of any type")
	}
	if at := (controller.Place{Path: partAt, Pointer: policyAt}); s.Properties()[at].Strings {
		t.Error("a boolean is taken as a list of texts")
	}
	caps.StoredSettings = nil
	if got := stored(built(t, over(capture()), caps)); len(got) != 0 {
		t.Errorf("stored %q with no stored settings named", got)
	}
}

// The post code is the off code until the host is on, an initialisation code at each POST state in turn, and the
// captured code from boot complete on; it shows at its pointer alone, and lists the codes it was given.
func TestPostCode(t *testing.T) {
	s := built(t, over(capture()), full())
	for _, c := range []struct{ power, progress, want string }{
		{statekey.PowerOff, "Booted", `"00"`}, {statekey.PoweringOn, "", `"00"`}, {statekey.PowerOn, "Init", `"I1"`},
		{statekey.PowerOn, "Memory", `"I2"`}, {statekey.PowerOn, "Unknown", `"I1"`}, {statekey.PowerOn, "Booted", `"B0"`},
	} {
		got := shownAt(s, postAt, snapOf(map[statekey.Key]string{"host.power": c.power, "host.boot-progress": c.progress}))
		if !maps.Equal(got, map[string]string{"/Code": c.want}) {
			t.Errorf("%s at %q shows %v, want %s", c.power, c.progress, got, c.want)
		}
	}
	if got := shownAt(s, mgrAt, snapOf(nil)); len(got) != 0 {
		t.Errorf("the manager shows %v, want nothing of the post code", got)
	}
	rows := s.Sourced()
	has := func(want profile.Sourced) bool {
		return slices.ContainsFunc(rows, func(r profile.Sourced) bool { return reflect.DeepEqual(r, want) })
	}
	if !has(profile.Sourced{Name: "post code while off", Value: "00", From: profile.Provisional}) ||
		!has(profile.Sourced{Name: "post codes through POST", Value: []string{"I1", "I2"}, From: profile.Provisional}) {
		t.Errorf("rows %+v, want the off and initialisation codes", rows)
	}
}

// Virtual media takes the protocols named, an image by its protocol's URL rule; an eject keeps the image shown, or
// forgets it, as the switch says.
func TestMediaActions(t *testing.T) {
	insert := func(image, protocol string) []controller.Property {
		return []controller.Property{prop("/Image", `"`+image+`"`), prop("/TransferProtocolType", `"`+protocol+`"`)}
	}
	s := built(t, over(capture()), full())
	httpOnly := full()
	httpOnly.VirtualMedia = &platform.VirtualMedia{Protocols: []string{"HTTP"}}
	h := built(t, over(capture()), httpOnly)
	for _, c := range []struct {
		set             *capability.Set
		image, protocol string
		want            controller.Verdict
	}{
		{s, "share.example/iso/x.iso", "CIFS", controller.Passed},
		{s, "x.iso", "CIFS", controller.FormatError},
		{h, "//share.example/iso/x.iso", "CIFS", controller.NotInList},
		{h, "http://images.example/x.iso", "HTTP", controller.Passed},
		{s, "http://images.example/x.iso", "CIFS", controller.FormatError},
	} {
		if got := c.set.Action(insertAt, insert(c.image, c.protocol), nil); got.Verdict != c.want {
			t.Errorf("insert %s over %s: %+v, want %v", c.image, c.protocol, got, c.want)
		}
	}
	forgets := s.Action(ejectAt, nil, nil)
	if forgets.Verdict != controller.Passed || forgets.Act != (machine.Media{Computer: "host", Slot: "Slot1"}) ||
		len(forgets.Keep) != 2 || string(forgets.Keep[0].Value) != "null" || string(forgets.Keep[1].Value) != "null" {
		t.Errorf("an eject that forgets = %+v, want the image and protocol cleared", forgets)
	}
	keeping := full()
	keeping.VirtualMedia = &platform.VirtualMedia{Protocols: []string{"HTTP"}, EjectKeepsImage: true}
	if kept := built(t, over(capture()), keeping).Action(ejectAt, nil, nil); kept.Verdict != controller.Passed ||
		len(kept.Keep) != 0 {
		t.Errorf("an eject that keeps the image = %+v, want nothing cleared", kept)
	}
}
