// SPDX-License-Identifier: BSD-3-Clause

package generate_test

import (
	"errors"
	"maps"
	"strings"
	"testing"

	"github.com/sineferro/roost/characterize/quantity"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/capability"
	"github.com/sineferro/tyto/ingest/generate"
)

const cardAt, cardSettings = "/redfish/v1/Systems/1", "/redfish/v1/Systems/1/Settings"

// card is a platform whose card has a mode that waits for a reset and a link that does not, with the rows of its set.
func card(rows ...platform.StatedRow) *platform.Platform {
	pl := hosted(nil, 0)
	pl.Hardware.Components = map[string]platform.Component{"card": {Kind: "card", Choices: map[string]platform.Choice{
		"mode": {Values: []string{"Smart", "Plain"}, RealisedBy: platform.ResetSteps{"host-reset", "dc-cycle"}},
		"link": {Values: []string{"false", "true"}, RealisedBy: platform.ResetSteps{"none"}}}}}
	pl.Sets = map[string]*platform.Set{"bmc": {ID: "bmc/L1", ControllerSet: platform.ControllerSet{Stated: rows}}}
	return pl
}

// chosen are the choices of the card that a node starts with, by the last two names of their keys, of a capture whose system
// and settings show live and staged at their Mode, each a JSON literal, "" for no Mode.
func chosen(t *testing.T, pl *platform.Platform, live, staged string, places ...capability.ChoicePlace) (map[string]string,
	generate.Derived, error) {
	t.Helper()
	bodies := map[string]string{cardAt: `{"Link":true}`, cardSettings: `{}`}
	if live != "" {
		bodies[cardAt] = `{"Link":true,"Mode":` + live + `}`
	}
	if staged != "" {
		bodies[cardSettings] = `{"Mode":` + staged + `}`
	}
	rs := resources(bodies, nil)
	d, err := generate.Derive(generate.Inputs{Resources: rs, Platform: pl})
	if err == nil {
		d, err = d.Choosing(rs, places)
	}
	if err != nil {
		return nil, d, err
	}
	return choicesOf(d), d, nil
}

func choicesOf(d generate.Derived) map[string]string {
	out := map[string]string{}
	for k, v := range d.Values {
		if name, ok := strings.CutPrefix(k.String(), "card."); ok {
			out[name] = v.Text
		}
	}
	return out
}

// A choice starts at what the capture shows of it, at the places that a controller takes it at as at those a stated row shows
// it at, and what is staged is staged; a text that is no value of the choice is refused, and an empty one says nothing.
func TestChoosing(t *testing.T) {
	live, settings := controller.Place{Path: cardAt, Pointer: "/Mode"}, controller.Place{Path: cardSettings, Pointer: "/Mode"}
	mode := func(active, staged controller.Place) capability.ChoicePlace {
		return capability.ChoicePlace{Component: "card", Choice: "mode", Active: active, Staged: staged}
	}
	none := controller.Place{}
	both, at, shared := mode(live, settings), mode(live, none), mode(settings, settings)
	link := capability.ChoicePlace{Component: "card", Choice: "link", Active: controller.Place{Path: cardAt, Pointer: "/Link"}}
	row, stagedRow := stated(cardAt+"#/Mode", "card.mode.active"), stated(cardSettings+"#/Mode", "card.mode.pending")
	worded := row
	worded.Words = map[string]string{"Smart": "Fancy"}
	type want = map[string]string
	for _, c := range []struct {
		name         string
		rows         []platform.StatedRow
		live, staged string
		places       []capability.ChoicePlace
		want         want
		err          error
	}{
		{"another than the first", nil, `"Plain"`, "", []capability.ChoicePlace{at}, want{"mode.active": "Plain"}, nil},
		{"one staged", nil, `"Smart"`, `"Plain"`, []capability.ChoicePlace{both},
			want{"mode.active": "Smart", "mode.pending": "Plain"}, nil},
		{"the active one where one is staged", nil, `"Plain"`, `"Plain"`, []capability.ChoicePlace{both},
			want{"mode.active": "Plain"}, nil},
		{"one staged beside no active one", nil, `""`, `"Plain"`, []capability.ChoicePlace{both},
			want{"mode.pending": "Plain"}, nil},
		{"the first staged beside no active one", nil, `null`, `"Smart"`, []capability.ChoicePlace{both}, want{}, nil},
		{"one place for both", nil, "", `"Plain"`, []capability.ChoicePlace{shared}, want{"mode.active": "Plain"}, nil},
		{"one place for both, beside a row", []platform.StatedRow{row}, `"Smart"`, `"Plain"`,
			[]capability.ChoicePlace{shared}, want{"mode.active": "Smart", "mode.pending": "Plain"}, nil},
		{"true, as JSON has it", nil, "", "", []capability.ChoicePlace{link}, want{"link.active": "true"}, nil},
		{"rows alone", []platform.StatedRow{row, stagedRow}, `"Plain"`, `"Smart"`, nil,
			want{"mode.active": "Plain", "mode.pending": "Smart"}, nil},
		{"an empty row", []platform.StatedRow{row}, `""`, "", nil, want{}, nil},
		{"an empty row of what is staged", []platform.StatedRow{stagedRow}, `"Plain"`, `""`, []capability.ChoicePlace{at},
			want{"mode.active": "Plain"}, nil},
		{"an empty place beside a row", []platform.StatedRow{row}, `"Plain"`, `""`,
			[]capability.ChoicePlace{mode(settings, none)}, want{"mode.active": "Plain"}, nil},
		{"a row's own words for it", []platform.StatedRow{worded}, `"Fancy"`, "", nil, want{"mode.active": "Smart"}, nil},
		{"a value that a row leaves as it is", []platform.StatedRow{worded}, `"Plain"`, "", nil,
			want{"mode.active": "Plain"}, nil},
		{"a value that a row has another word for", []platform.StatedRow{worded}, `"Smart"`, "", nil, nil, quantity.ErrWord},
		{"an empty row of words", []platform.StatedRow{worded}, `""`, "", nil, want{}, nil},
		{"no value of it beside a row's words", []platform.StatedRow{worded}, `"zq9"`, "", nil, nil, quantity.ErrWord},
		{"no place", nil, `"Plain"`, `"Plain"`, nil, want{}, nil},
		{"no value of it", nil, `"zq9"`, "", []capability.ChoicePlace{at}, nil, quantity.ErrWord},
		{"none staged that it has", nil, `"Smart"`, `"zq9"`, []capability.ChoicePlace{both}, nil, quantity.ErrWord},
		{"a row of no value of it", []platform.StatedRow{row}, `"zq9"`, "", nil, nil, quantity.ErrWord},
		{"two active ones", []platform.StatedRow{row}, `"Smart"`, `"Plain"`,
			[]capability.ChoicePlace{mode(settings, none)}, nil, quantity.ErrQuantity},
		{"two staged ones", []platform.StatedRow{stagedRow}, `"Smart"`, `"Plain"`,
			[]capability.ChoicePlace{mode(none, live)}, nil, quantity.ErrQuantity},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, _, err := chosen(t, card(c.rows...), c.live, c.staged, c.places...)
			if !errors.Is(err, c.err) || err != nil && strings.Contains(err.Error(), "zq9") {
				t.Fatalf("Choosing = %v, want %v, quoting nothing", err, c.err)
			}
			if at, ok := errors.AsType[*quantity.StatedError](err); c.err == quantity.ErrWord && ok != (c.rows != nil) ||
				ok && at.Set != "bmc/L1" {
				t.Errorf("Choosing = %v, want the row named where one is refused", err)
			}
			if !maps.Equal(got, c.want) {
				t.Errorf("the choices start as %v, want %v", got, c.want)
			}
		})
	}
	t.Run("one that the capture shows no value of is listed as provisional, and no other", func(t *testing.T) {
		_, d, _ := chosen(t, card(), `"Plain"`, "", at)
		want := profile.Sourced{Name: "start of card.link.active", Value: "false", From: profile.Provisional}
		if got := rowsOf(d); got[want.Name].Value != want.Value || got[want.Name].From != want.From ||
			got["start of card.mode.active"].Name != "" {
			t.Errorf("the start's rows are %v, want one of the link", got)
		}
	})
	t.Run("a row of what is staged of a choice shows the active value else, and no other row does", func(t *testing.T) {
		pl := card(row, stagedRow, stated(cardAt+"#/Nic", "card.nic.pending"))
		c := pl.Hardware.Components["card"]
		c.Firmware = []string{"nic"}
		pl.Hardware.Components["card"] = c
		pl.Hardware.Wiring["bmc"] = platform.Wiring{Power: "host", Flash: []string{"card"}}
		rs := resources(map[string]string{cardAt: `{"Mode":"Plain","Nic":"1.0"}`, cardSettings: `{"Mode":"Smart"}`}, nil)
		for i := range rs {
			rs[i].Controller = "bmc"
		}
		d, err := generate.Derive(generate.Inputs{Resources: rs, Platform: pl})
		if err != nil {
			t.Fatal(err)
		}
		if d, err = d.Choosing(rs, nil); err != nil {
			t.Fatal(err)
		}
		got := map[string]statekey.Key{}
		for _, bs := range d.Binding.Bounds(profile.Profile{}) {
			for _, x := range bs {
				got[x.Key.String()] = x.Unheld
			}
		}
		if want := (map[string]statekey.Key{"card.mode.active": "", "card.mode.pending": "card.mode.active",
			"card.nic.pending": ""}); !maps.Equal(got, want) {
			t.Errorf("the rows show %q where the machine holds none of theirs, want %q", got, want)
		}
	})
	t.Run("what it is asked of stays as it was", func(t *testing.T) {
		rs := resources(map[string]string{cardAt: `{"Mode":"Plain","Link":true}`}, nil)
		d, err := generate.Derive(generate.Inputs{Resources: rs, Platform: card()})
		if err != nil {
			t.Fatal(err)
		}
		was := maps.Clone(d.Binding.State)
		if _, err := d.Choosing(rs, []capability.ChoicePlace{at}); err != nil || !maps.Equal(d.Binding.State, was) {
			t.Errorf("Choosing = %v, and leaves the state %v, want %v", err, d.Binding.State, was)
		}
	})
	t.Run("a node of its own identity starts at what its own bodies show", func(t *testing.T) {
		_, d, _ := chosen(t, card(), `"Plain"`, "", at)
		own, err := d.With(resources(map[string]string{cardAt: `{"Mode":"Smart"}`}, nil))
		if got := choicesOf(own); err != nil || got["mode.active"] != "Smart" || choicesOf(d)["mode.active"] != "Plain" {
			t.Errorf("With = %v, %v; want its own mode, and the start's left", got, err)
		}
	})
}

// Any controller may show a choice, active or staged; none shows a count of its resets, or a staged value it never has.
func TestChoiceRows(t *testing.T) {
	for source, ok := range map[string]bool{"card.mode.active": true, "card.mode.pending": true, "card.link.active": true,
		"card.link.pending": false, "card.mode.passed": false, "card.other.active": false} {
		for _, controller := range []string{"bmc", "far", ""} {
			rs := []quantity.Resource{{Path: cardAt, Body: []byte(`{"Mode":""}`), Controller: controller}}
			_, err := generate.Derive(generate.Inputs{Resources: rs, Platform: card(stated(cardAt+"#/Mode", source))})
			if ok && err != nil || !ok && !errors.Is(err, quantity.ErrReported) {
				t.Errorf("a row of %s at a place of %q = %v, want taken %v", source, controller, err, ok)
			}
		}
	}
}

// What keeps a computer from running is the machine's to find, so no capture gives it; a setting of that name is read.
func TestHaltedRow(t *testing.T) {
	rs := resources(map[string]string{cardAt: `{"Mode":"Plain","Link":true}`}, nil)
	b, err := generate.Generate(rs, []platform.StatedRow{stated(cardAt+"#/Mode", "host.halted"),
		stated(cardAt+"#/Link", "host.setting.halted")}, nums)
	if want := (map[statekey.Key]string{"host.setting.halted": "true"}); err != nil || !maps.Equal(b.State, want) {
		t.Errorf("Generate = %v, %v; want %v", b.State, err, want)
	}
}
