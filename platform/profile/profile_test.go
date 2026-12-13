// SPDX-License-Identifier: BSD-3-Clause

package profile_test

import (
	"testing"
	"time"

	"github.com/sineferro/tyto/platform/profile"
)

// levelFam is a family of two image lines in two channels. Its defaults give every query, write and body rule a
// value from a source other than a capture; its levels give captured ones, and differ where their captures do: the first of each
// line reads no query, the later ones read them all, and the third of ALPHA states the number forms its bodies show.
const levelFam = head + rolesAndKey + `fingerprint:
  controllers:
    bmc: {etag: 24, charset: false, pragma: true}
    rly: {etag: 10, charset: true, pragma: false, nameContains: SAT_}
  generated: {pathContains: /SAT_}
seeds: [/redfish/v1/Registries/Attributes]
key:
  image:
    role: fw
    pointer: /V
    pattern: '^IMG-(?P<line>[A-Z]+)-(?P<channel>[A-Z]{3})-(?P<version>L[0-9]+)\.bin$'
  model: {role: sys, pointer: /M}
  board: {role: ch, pointer: /M}
defaults:
  errors:
    notFound: {value: page, from: provisional}
    members: {ManagerCollection: {value: page, from: provisional}}
    code: {value: Base.1.1., from: provisional}
  queries:
    expand: {"": {value: {levels: 1, refusal: {status: 400, form: redfish, messageId: QueryNotSupportedOnResource}},
      from: manual}}
    select: {value: {support: served}, from: capture}
    topSkip: {value: {support: refused, refusal: {status: 400, form: redfish, messageId: QueryNotSupportedOnResource}},
      from: provisional}
    only: {value: {support: ignored, refusal: {status: 400, form: redfish, messageId: QueryNotSupportedOnResource}},
      from: emulated}
    unknown: {value: {status: 400, form: redfish, messageId: QueryParameterValueFormatError}, from: provisional}
    malformed: {value: {status: 400, form: redfish, messageId: QueryParameterValueFormatError}, from: manual}
  relays:
    rly:
      skew: {value: 7s, from: provisional}
      queries:
        expand:
          "": {value: {levels: 2, refusal: {status: 400, form: redfish, messageId: QueryNotSupportedOnResource}}, from: manual}
          Volume: {value: {levels: 2, refusal: {status: 400, form: redfish, messageId: QueryNotSupportedOnResource}},
            from: provisional}
          VolumeCollection:
            value: {levels: 2, refusal: {status: 400, form: redfish, messageId: QueryNotSupportedOnResource}, checked: true}
            from: emulated
        perPage: {CertificateCollection: {value: 250, from: manual}}
        select: {value: {support: served, paths: true}, from: provisional}
      bodies:
        numbers: {sensor-reading: {value: shortest, from: capture}}
        etag: {value: {digits: 10}, from: capture}
  writes:
    done: {value: {status: 204, form: empty}, from: manual}
    notReady: {value: {status: 503, form: redfish, messageId: ServiceTemporarilyUnavailable}, from: emulated}
    lockdown: {value: {status: 403, form: redfish, messageId: OperationNotAllowed}, from: manual}
    notWritable: {value: {status: 400, form: redfish, messageId: PropertyNotWritable}, from: provisional}
    notInList: {value: {status: 400, form: redfish, messageId: PropertyValueNotInList}, from: manual}
    typeError: {value: {status: 400, form: redfish, messageId: PropertyValueTypeError}, from: provisional}
    format: {value: {status: 400, form: redfish, messageId: PropertyValueFormatError}, from: manual}
    malformed: {value: {status: 400, form: redfish, messageId: MalformedJSON}, from: provisional}
    unsupported: {value: {status: 400, form: redfish, messageId: ActionNotSupported}, from: manual}
    machine: {value: {status: 500, form: redfish, messageId: GeneralError}, from: emulated}
    exists: {value: {status: 400, form: redfish, messageId: ResourceAlreadyExists}, from: manual}
    missing: {value: {status: 400, form: redfish, messageId: PropertyMissing}, from: emulated}
    limit: {value: {status: 400, form: redfish, messageId: CreateLimitReachedForResource}, from: manual}
    precondition: {value: {status: 412, form: redfish, messageId: PreconditionFailed}, from: provisional}
    annotated: {value: true, from: manual}
  bodies:
    etag: {value: {digits: 24}, from: emulated}
images:
  - line: ALPHA
    channel: STD
    version: L1
    profile:
      errors: {members: {ManagerCollection: {value: page, from: capture}}, code: {value: Base.1.3., from: capture}}
      queries:
        all: {value: {status: 400, form: redfish, messageId: QueryNotSupportedOnResource}, from: capture}
        expand: null
        select: null
        topSkip: null
        only: null
        unknown: null
        malformed: null
      bodies: {etag: {value: {digits: 24}, from: capture}}
  - line: BETA
    channel: STD
    version: L1
    profile:
      errors: {members: {ManagerCollection: {value: page, from: capture}}, code: {value: Base.1.2., from: capture}}
      bodies: {etag: {value: {digits: 24}, from: capture}}
  - line: ALPHA
    channel: STD
    version: L2
    profile:
      errors: {members: {ManagerCollection: {value: empty, from: capture}}, code: {value: Base.1.2., from: capture}}
      relays:
        rly:
          bodies:
            numbers: {listed: {value: as-captured, from: capture}, report: {value: as-captured, from: capture}}
      bodies:
        numbers:
          sensor-reading: {value: as-captured, from: capture}
          legacy: {value: as-captured, from: capture}
          listed: {value: as-captured, from: capture}
          report: {value: as-captured, from: capture}
        etag: {value: {digits: 24, withoutDateTime: true}, from: capture}
  - line: ALPHA
    channel: STD
    version: L3
    profile:
      errors: {members: {ManagerCollection: {value: empty, from: capture}}, code: {value: Base.1.2., from: capture}}
      bodies: {etag: {value: {digits: 24, withoutDateTime: true}, from: capture}}
  - line: ALPHA
    channel: OEM
    version: L1
    profile:
      errors: {members: {ManagerCollection: {value: page, from: capture}}, code: {value: Base.1.3., from: capture}}
      bodies: {etag: {value: {digits: 24}, from: capture}}
`

func key(line, channel, level string) profile.Key {
	return profile.Key{Family: "fam", Line: line, Channel: channel, Version: level}
}

func TestSelect(t *testing.T) {
	table := loads(t, levelFam)
	ref := key("ALPHA", "STD", "L2")
	t.Run("a key is matched part for part, as text", func(t *testing.T) {
		p, ok := table.Select(ref)
		if m := p.Errors.Members["ManagerCollection"]; !ok || m.V != profile.Empty || m.From != profile.Capture {
			t.Errorf("the reference key selects %+v (%v), want its captured empty Manager member form", p.Errors, ok)
		}
		for _, k := range []profile.Key{
			key("ALPHA", "STD", "2"), key("ALPHA", "STD", "L2 "), key("ALPHA", "STD", "L4"), key("ALPHA", "OEM", "L2"),
			key("alpha", "STD", "L2"), key("ALPHA", "std", "L2"),
			{Family: "other", Line: "ALPHA", Channel: "STD", Version: "L2"}, {},
		} {
			if p, ok := table.Select(k); ok || p.Errors.Members["ManagerCollection"].From == profile.Capture {
				t.Errorf("%+v selects a level's profile, want none", k)
			}
		}
	})
	t.Run("a key with no profile gets its family's defaults, all provisional", func(t *testing.T) {
		p, ok := table.Select(key("ALPHA", "STD", "L9"))
		if ok || p.Errors.NotFound.V != profile.Page || p.Errors.NotFound.From != profile.Provisional ||
			p.Relays["rly"].Skew.V <= 0 {
			t.Errorf("an unknown level selects %+v (%v), want the family's defaults", p, ok)
		}
		if p, _ := table.Select(profile.Key{Family: "other"}); p.Errors.NotFound.V != 0 {
			t.Errorf("an unknown family selects %+v, want nothing", p)
		}
	})
	t.Run("the levels differ where their captures do", func(t *testing.T) {
		for k, want := range map[profile.Key]struct {
			member profile.Form
			code   string
		}{
			ref:                       {profile.Empty, "Base.1.2."},
			key("ALPHA", "STD", "L1"): {profile.Page, "Base.1.3."},
			key("ALPHA", "OEM", "L1"): {profile.Page, "Base.1.3."},
			key("ALPHA", "STD", "L3"): {profile.Empty, "Base.1.2."},
			key("BETA", "STD", "L1"):  {profile.Page, "Base.1.2."},
		} {
			p, ok := table.Select(k)
			member := p.Errors.Members["ManagerCollection"].V
			if !ok || member != want.member || p.Errors.Code.V != want.code {
				t.Errorf("%+v: member form %v, code %q (%v); want %v and %q", k, member, p.Errors.Code.V, ok,
					want.member, want.code)
			}
		}
	})
	t.Run("has names only the families the table holds", func(t *testing.T) {
		if !table.Has("fam") || table.Has("") || table.Has("Fam") {
			t.Error("Has is wrong about the loaded families")
		}
	})
}

// relayRows are the rows a profile that serves relay r gives.
func relayRows(r profile.Relay) []profile.Sourced {
	return profile.Profile{Relays: map[string]profile.Relay{"r": r}}.Sourced(profile.Scope{Relays: []string{"r"}})
}

func TestSourced(t *testing.T) {
	e := profile.Errors{
		NotFound: profile.Value[profile.Form]{V: profile.Page, From: profile.Capture},
		Members: map[string]profile.Value[profile.Form]{"PortCollection": {V: profile.Page, From: profile.Capture},
			"ChassisCollection": {V: profile.Empty, From: profile.Provisional}, "ZoneCollection": {From: profile.Manual}},
		Page:     profile.Value[string]{V: "<p>", From: profile.Provisional},
		Envelope: profile.Value[profile.Envelope]{V: profile.Direct, From: profile.Emulated},
		Code:     profile.Value[string]{V: "Base.1.", From: profile.Manual},
	}
	got := profile.Profile{Errors: e}.Sourced(profile.Scope{})
	want := []profile.Sourced{{Name: "chassis member not-found form", Value: "empty", From: profile.Provisional},
		{Name: "not-found page", Value: "3 bytes", From: profile.Provisional},
		{Name: "error envelope", Value: "direct", From: profile.Emulated},
		{Name: "error code", Value: "Base.1.", From: profile.Manual}}
	if len(got) != len(want) {
		t.Fatalf("Sourced = %+v, want %+v: every value no capture gave, and none unset", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("Sourced[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
	r := profile.Relay{Skew: profile.Value[time.Duration]{V: 7 * time.Second, From: profile.Provisional}}
	if got := relayRows(r); len(got) != 1 || got[0].Name != "relay date skew" || got[0].Value != "7s" {
		t.Errorf("relay Sourced = %+v, want the skew alone", got)
	}
	r.Skew.From = profile.Capture
	if got := relayRows(r); len(got) != 0 {
		t.Errorf("a captured skew is listed: %+v", got)
	}
}

func TestRelaySourcedBodiesAndNotReady(t *testing.T) {
	manual := profile.Manual
	r := profile.Relay{
		Skew:          profile.Value[time.Duration]{From: profile.Capture},
		NotReady:      profile.Value[string]{V: "{}", From: manual},
		NotReadyMatch: profile.Value[profile.Match]{V: profile.ByStatus, From: profile.Emulated},
		Bodies: profile.Bodies{
			Numbers: map[profile.Surface]profile.Value[profile.Number]{
				profile.Report:        {V: profile.Shortest, From: profile.Provisional},
				profile.SensorReading: {V: profile.IntString, From: profile.Capture}},
			ETag:       profile.Value[profile.ETag]{V: profile.ETag{Digits: 10}, From: manual},
			UnreadNull: profile.Value[bool]{V: true, From: profile.Emulated},
		},
	}
	got := map[string]profile.Sourced{}
	for _, s := range relayRows(r) {
		got[s.Name] = s
	}
	for name, from := range map[string]profile.From{"relay not-ready form": manual,
		"relay not-ready match":      profile.Emulated,
		"relayed report number form": profile.Provisional,
		"relayed etag form":          manual, "relayed null reading form": profile.Emulated} {
		if s, ok := got[name]; !ok || s.From != from || s.Value == "" {
			t.Errorf("relay Sourced lacks %q from %s: %+v", name, from, got)
		}
	}
	if s := got["relay not-ready match"]; s.Value != "status" {
		t.Errorf("the not-ready match is listed as %q, want status", s.Value)
	}
	if len(got) != 5 {
		t.Errorf("relay Sourced = %+v, want the five values no capture gave, and not the captured number form", got)
	}
	r.NotReadyMatch = profile.Value[profile.Match]{}
	for _, row := range relayRows(r) {
		if row.Name == "relay not-ready match" {
			t.Errorf("a family that names no match lists one: %+v", row)
		}
	}
	r.NotReady.From, r.NotReadyMatch.From, r.Bodies = profile.Capture, profile.Capture, profile.Bodies{}
	if rows := relayRows(r); len(rows) != 0 {
		t.Errorf("values a capture gave, or none, are listed: %+v", rows)
	}
}
