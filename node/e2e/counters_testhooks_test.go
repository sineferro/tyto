// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"encoding/json"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/encoding/jsondoc"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/signal"
)

// countedMachine is the test roost's machine whose platform states a counter table.
const countedMachine = "counted"

// spot is one place a value is served at.
type spot struct{ path, pointer string }

// tally is a served node of a machine with counters, and where each counter is served: its places, and its entry of a
// periodic report.
type tally struct {
	r       *replay
	m       *machines.M
	hw      *platform.Hardware
	places  map[string][]spot // by counter
	entries map[string]string // each counter's report entry, its MetricValue's pointer
	report  string
	every   time.Duration
}

func tallyOf(t *testing.T, m *machines.M) *tally {
	t.Helper()
	pl := m.PlatformAt(t, m.Bundles(t)[0])
	defs := map[string]string{}
	for id, s := range pl.Hardware.Signals {
		defs[id] = s.From
	}
	g, err := signal.Compile(defs)
	testkit.Must(t, err)
	tl := &tally{r: firstModelled(t, m), m: m, hw: &pl.Hardware, places: map[string][]spot{}, entries: map[string]string{}}
	def := m.Path("MetricReportDefinition", 0)
	if def != "" {
		testkit.Must(t, json.Unmarshal([]byte(m.Declared(t, def, "/MetricReport/@odata.id")), &tl.report))
	}
	for _, set := range pl.Sets {
		for _, row := range set.Stated {
			id, ok := strings.CutPrefix(row.Source, "q:")
			if _, counter := g.Zero(id); ok && counter {
				p, pointer, _ := strings.Cut(row.At, "#")
				tl.places[id] = append(tl.places[id], spot{p, pointer})
			}
		}
	}
	if len(tl.places) < 2 || tl.report == "" {
		t.Fatalf("machine %s shows %d counters and report %q, want counters and a report of them", m.Name, len(tl.places),
			tl.report)
	}
	for i := range declaredLen(t, m, tl.report, "/MetricValues") {
		entry := "/MetricValues/" + strconv.Itoa(i)
		var prop string
		testkit.Must(t, json.Unmarshal([]byte(m.Declared(t, tl.report, entry+"/MetricProperty")), &prop))
		for id, ps := range tl.places {
			if slices.Contains(ps, spotAt(prop)) {
				tl.entries[id] = entry
			}
		}
	}
	tl.every = intervalOf(t, m.Declared(t, def, "/Schedule/RecurrenceInterval"))
	return tl
}

// declaredLen is the length of the array the machine file gives at pointer in the resource at path.
func declaredLen(t *testing.T, m *machines.M, path, pointer string) int {
	t.Helper()
	var list []json.RawMessage
	testkit.Must(t, json.Unmarshal([]byte(m.Declared(t, path, pointer)), &list))
	return len(list)
}

func spotAt(place string) spot {
	p, pointer, _ := strings.Cut(place, "#")
	return spot{p, pointer}
}

// number is a served literal read as a count: a JSON number, or a string of one.
func number(t *testing.T, lit, where string) int64 {
	t.Helper()
	var text string
	if json.Unmarshal([]byte(lit), &text) != nil {
		text = lit
	}
	n, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		t.Fatalf("%s serves %s, want a count", where, lit)
	}
	return n
}

// counts is every counter as served now, each read at all of its places but the report, which must agree.
func (tl *tally) counts(t *testing.T, when string) map[string]int64 {
	t.Helper()
	out := map[string]int64{}
	for _, id := range slices.Sorted(maps.Keys(tl.places)) {
		for i, p := range tl.places[id] {
			n := number(t, servedLiteral(t, tl.r, p.path, p.pointer), p.path+"#"+p.pointer)
			if i > 0 && n != out[id] {
				t.Errorf("%s: %s serves %s as %d, its other places %d; want every surface to agree", when, p.path+"#"+p.pointer,
					id, n, out[id])
			}
			out[id] = n
		}
	}
	return out
}

// refreshed advances the clock to the report's next refresh and requires each counter's entry, at its Timestamp, to
// read as the counter's places do at that instant.
func (tl *tally) refreshed(t *testing.T, when string) {
	t.Helper()
	tm := &telemetry{r: tl.r, report: tl.report, every: tl.every}
	due := tm.due(t)
	tm.advance(t, due.Sub(tm.now(t)))
	now := tl.counts(t, when)
	body := tm.body(t)
	for id, entry := range tl.entries {
		at, err := jsondoc.Locate(body, entry+"/Timestamp")
		testkit.Must(t, err)
		var stamp time.Time
		testkit.Must(t, json.Unmarshal(body[at.Start:at.End], &stamp))
		v, err := jsondoc.Locate(body, entry+"/MetricValue")
		testkit.Must(t, err)
		if n := number(t, string(body[v.Start:v.End]), tl.report+"#"+entry); !stamp.Equal(due) || n != now[id] {
			t.Errorf("%s: the report's entry of %s reads %d at %v, want %d at %v", when, id, n, stamp, now[id], due)
		}
	}
}

// row is the counter table's row that holds id, and whether one does.
func (tl *tally) row(id string) (platform.CounterRow, bool) {
	for _, r := range tl.hw.Counters {
		if slices.ContainsFunc(r.Signals, func(p string) bool { ok, _ := path.Match(p, id); return ok }) {
			return r, true
		}
	}
	return platform.CounterRow{}, false
}

// reaches is the event ev a computer sends its parts as part's chart takes it, through the charts above it, and whether
// the part takes it: a part ignores an event its chart does not list, and so does every part below it.
func (tl *tally) reaches(part, ev string) (string, bool) {
	chart, ok := tl.hw.Statechart[part]
	if !ok {
		return "", false
	}
	if _, computer := tl.hw.Computers[part]; computer {
		return ev, true
	}
	if _, computer := tl.hw.Computers[chart.Parent]; !computer {
		if ev, ok = tl.reaches(chart.Parent, ev); !ok {
			return "", false
		}
	}
	act, ok := chart.ParentEvents[ev]
	if !ok {
		return "", false
	}
	if act != "propagate" {
		ev = act
	}
	return ev, true
}

// resets says whether the table resets id when the events evs reach the computers, each part taking them as its chart
// does, every part sees each of reached, and the controllers rebooted boot.
func (tl *tally) resets(id string, evs, reached, rebooted []string) bool {
	r, ok := tl.row(id)
	if !ok {
		return false
	}
	part, _, _ := strings.Cut(id, ".")
	for _, ev := range evs {
		if got, ok := tl.reaches(part, ev); ok && slices.Contains(r.ResetOn, got) {
			return true
		}
	}
	return slices.ContainsFunc(reached, func(ev string) bool { return slices.Contains(r.ResetOn, ev) }) ||
		slices.Contains(rebooted, r.Lives)
}

// acCycled is what every part goes through when AC is lost and comes back: its power, and with it a PERST.
var acCycled = []string{"ac-loss", "power-off", "perst", "ac-restore", "ac-cycle"}

// A counter counts on through every event but those its row names, where it resets; every surface shows one count.
func TestCounters(t *testing.T) {
	t.Parallel()
	t.Run("T-TELEM-005", func(t *testing.T) {
		m := machines.Named(t, countedMachine)
		tl := tallyOf(t, m)
		host := m.System()
		bmc := string(answerer.BMC)
		boot := bootOf(t, m, answerer.BMC)
		settle := 5 * time.Minute
		button := func(t *testing.T) {
			adminWant(t, tl.r.n, 204, "POST", "/admin/v1/machine/button", `{"computer":"host"}`)
			tl.advance(t, settle)
		}
		events := []struct {
			name              string
			evs, reached, ctl []string
			do                func(t *testing.T)
		}{
			{name: "a reseat of each part with counters", reached: []string{"reseat"}, do: func(t *testing.T) {
				for _, part := range tl.parts() {
					adminWant(t, tl.r.n, 204, "POST", "/admin/v1/machine/reseat", `{"component":"`+part+`"}`)
				}
				tl.advance(t, time.Second)
			}},
			{name: "the BMC's reboot", ctl: []string{bmc}, do: func(t *testing.T) {
				adminWant(t, tl.r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"`+bmc+`"}`)
				tl.advance(t, boot)
			}},
			{name: "a host power cycle", evs: []string{"power-off", "power-on"}, do: func(t *testing.T) {
				button(t)
				button(t)
			}},
			{name: "a host reset", evs: []string{"host-reset"}, do: func(t *testing.T) {
				got := tl.r.Fetch(t, "POST", host+"/Actions/ComputerSystem.Reset", `{"ResetType":"ForceRestart"}`)
				if got.Status/100 != 2 {
					t.Fatalf("the reset = %d %s", got.Status, got.Body)
				}
				tl.advance(t, settle)
			}},
			{name: "a hold of each counter at its count, then its release", do: func(t *testing.T) {
				now := tl.counts(t, "before the holds")
				for id := range tl.places {
					operated(t, tl.r.n, "hold", holding(id, strconv.FormatInt(now[id], 10)))
				}
				tl.advance(t, 3*time.Second)
				if held := tl.counts(t, "held"); !maps.Equal(held, now) {
					t.Errorf("held, the counts read %v, want %v", held, now)
				}
				for id := range tl.places {
					operated(t, tl.r.n, "release", `{"signal":"`+id+`"}`)
				}
				tl.advance(t, 3*time.Second)
			}},
			{name: "a loss of AC", reached: acCycled, ctl: []string{bmc}, do: func(t *testing.T) {
				adminWant(t, tl.r.n, 204, "POST", "/admin/v1/machine/ac-loss", `{"feed":"feed-a"}`)
				tl.advance(t, time.Minute)
				adminWant(t, tl.r.n, 204, "POST", "/admin/v1/machine/ac-restore", `{"feed":"feed-a"}`)
				tl.advance(t, boot)
				button(t)
			}},
			{name: "an AC cycle", reached: acCycled, ctl: []string{bmc}, do: func(t *testing.T) {
				adminWant(t, tl.r.n, 204, "POST", "/admin/v1/machine/ac-cycle", `{"computer":"host"}`)
				tl.advance(t, boot)
			}},
		}
		tl.advance(t, 3*time.Second)
		was := tl.counts(t, "served")
		tl.advance(t, 3*time.Second)
		now := tl.counts(t, "three ticks on")
		for id, n := range now {
			if n <= was[id] {
				t.Errorf("three ticks on %s counts %d from %d, want it to have counted on", id, n, was[id])
			}
		}
		tl.refreshed(t, "at a refresh")
		fell := map[string]bool{}
		for _, e := range events {
			before := tl.counts(t, "before "+e.name)
			e.do(t)
			after := tl.counts(t, "after "+e.name)
			for id := range tl.places {
				want := tl.resets(id, e.evs, e.reached, e.ctl)
				if got := after[id] < before[id]; got != want {
					t.Errorf("%s: %s counts %d from %d, want reset %v", e.name, id, after[id], before[id], want)
				}
				fell[id] = fell[id] || want
			}
			tl.refreshed(t, "a refresh after "+e.name)
		}
		for id := range tl.places {
			if _, ok := tl.row(id); !ok && fell[id] {
				t.Errorf("%s, which no row names, fell", id)
			}
			if r, ok := tl.row(id); ok && len(r.ResetOn) > 0 && !fell[id] {
				t.Errorf("no event reset %s; the case does not reach its row", id)
			}
		}
	})
}

// parts is every part whose counters the table holds.
func (tl *tally) parts() []string {
	seen := map[string]bool{}
	for id := range tl.places {
		if _, ok := tl.row(id); ok {
			part, _, _ := strings.Cut(id, ".")
			if _, component := tl.hw.Components[part]; component {
				seen[part] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(seen))
}

func (tl *tally) advance(t *testing.T, d time.Duration) {
	t.Helper()
	advancedBy(t, tl.r.n, d.String())
}

// Each surface writes a reading the machine cannot read in the form its family states for that surface, and in the
// generic default where it states none; a reading readable again is written as the machine reads it.
func TestInvalidSignals(t *testing.T) {
	t.Parallel()
	t.Run("T-TELEM-006", func(t *testing.T) {
		m := machines.Named(t, countedMachine)
		tl := tallyOf(t, m)
		fam, _ := m.Families(t).Select(profile.Key{Family: m.Machine.Family})
		places := readingPlaces(t, m)
		if len(fam.Bodies.Invalid) == 0 {
			t.Fatalf("the family of %s states no invalid form", m.Name)
		}
		seen := map[profile.Surface]bool{}
		check := func(t *testing.T, when string, last map[spot]string) {
			t.Helper()
			view := tl.r.n.Machine().View()
			for p, rp := range places {
				v, _ := view.Value(statekey.Quantity(rp.signal))
				form := fam.Bodies.Invalid[rp.surface].V
				body := tl.r.Fetch(t, "GET", p.path)
				// A sensor its form drops while its own reading cannot be read is not found.
				gone := v.Validity != machine.Valid && form.Resource == profile.Dropped && strings.Count(p.pointer, "/") == 1
				if gone {
					seen[rp.surface] = true
					if body.Status != 404 {
						t.Errorf("%s: GET %s = %d, want it not found", when, p.path, body.Status)
					}
					continue
				}
				if body.Status != 200 {
					t.Fatalf("%s: GET %s = %d", when, p.path, body.Status)
				}
				got, err := jsondoc.Locate(body.Body, p.pointer)
				lit := ""
				if err == nil {
					lit = string(body.Body[got.Start:got.End])
				}
				if v.Validity == machine.Valid {
					if err != nil || !numeric(lit) {
						t.Errorf("%s: %s#%s, readable, serves %q, want a reading", when, p.path, p.pointer, lit)
					}
					continue
				}
				seen[rp.surface] = true
				want, present := wantInvalid(t, m, fam, p, form, last[p])
				if present != (err == nil) || present && lit != want {
					t.Errorf("%s: %s#%s, unreadable (%s), serves %q (present %v), want %q (present %v)", when, p.path, p.pointer,
						v.Validity, lit, err == nil, want, present)
				}
				parent := p.pointer[:strings.LastIndexByte(p.pointer, '/')]
				for member, word := range map[string]string{"/Status/State": form.State, "/Status/Health": form.Health} {
					at, err := jsondoc.Locate(body.Body, parent+member)
					if err != nil {
						continue
					}
					served, captured := string(body.Body[at.Start:at.End]), m.Declared(t, p.path, parent+member)
					if word != "" && served != strconv.Quote(word) || word == "" && served != captured {
						t.Errorf("%s: %s#%s serves %s, want the form's %q or, where it gives none, %s", when, p.path,
							parent+member, served, word, captured)
					}
				}
			}
			listedIn(t, tl, when, places, fam)
		}
		tl.advance(t, 2*time.Second)
		check(t, "with the host on", nil)
		last := map[spot]string{}
		for p := range places {
			last[p] = servedLiteral(t, tl.r, p.path, p.pointer)
		}
		adminWant(t, tl.r.n, 204, "POST", "/admin/v1/machine/button", `{"computer":"host"}`)
		tl.advance(t, time.Minute)
		check(t, "with the host off", last)
		adminWant(t, tl.r.n, 204, "POST", "/admin/v1/machine/ac-loss", `{"feed":"feed-a"}`)
		adminWant(t, tl.r.n, 204, "POST", "/admin/v1/machine/ac-restore", `{"feed":"feed-a"}`)
		boot := bootOf(t, m, answerer.BMC) + 2*time.Second
		tl.advance(t, boot)
		check(t, "with AC back and the host still off", last)
		for _, part := range tl.parts() {
			adminWant(t, tl.r.n, 204, "POST", "/admin/v1/machine/reseat", `{"component":"`+part+`"}`)
		}
		tl.advance(t, 2*time.Second)
		check(t, "reseated with the host off", last)
		adminWant(t, tl.r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"`+string(answerer.BMC)+`"}`)
		tl.advance(t, boot)
		check(t, "after the BMC's reboot with the host off", last)
		adminWant(t, tl.r.n, 204, "POST", "/admin/v1/machine/button", `{"computer":"host"}`)
		tl.advance(t, time.Minute)
		check(t, "with the host on again", nil)
		host := m.System()
		got := tl.r.Fetch(t, "POST", host+"/Actions/ComputerSystem.Reset", `{"ResetType":"ForceRestart"}`)
		if got.Status/100 != 2 {
			t.Fatalf("the reset = %d %s", got.Status, got.Body)
		}
		tl.advance(t, time.Minute)
		check(t, "after a host reset", nil)
		var formed, plain int
		for _, s := range []profile.Surface{profile.SensorReading, profile.Legacy, profile.Listed} {
			if !seen[s] {
				t.Errorf("no unreadable reading on surface %d was checked", s)
			}
			if _, ok := fam.Bodies.Invalid[s]; ok {
				formed++
			} else {
				plain++
			}
		}
		if formed == 0 || plain == 0 {
			t.Errorf("the family states a form for %d surfaces and none for %d; want both a stated form and the default "+
				"checked", formed, plain)
		}
	})
}

// readingPlace is a place's surface and the signal it shows.
type readingPlace struct {
	surface profile.Surface
	signal  string
}

// listedIn requires each sensor to be listed in the collection that holds it unless its reading cannot be read and its
// surface's form drops it, and each collection's count to be its members'.
func listedIn(t *testing.T, tl *tally, when string, places map[spot]readingPlace, fam profile.Profile) {
	t.Helper()
	view := tl.r.n.Machine().View()
	want := map[string]map[string]bool{} // by collection, each sensor and whether it is listed
	for p, rp := range places {
		if rp.surface != profile.SensorReading {
			continue
		}
		v, _ := view.Value(statekey.Quantity(rp.signal))
		dropped := v.Validity != machine.Valid && fam.Bodies.Invalid[rp.surface].V.Resource == profile.Dropped
		if want[path.Dir(p.path)] == nil {
			want[path.Dir(p.path)] = map[string]bool{}
		}
		want[path.Dir(p.path)][p.path] = !dropped
	}
	for coll, sensors := range want {
		var c struct {
			Members []struct {
				ID string `json:"@odata.id"`
			}
			Count int `json:"Members@odata.count"`
		}
		got := tl.r.Fetch(t, "GET", coll)
		testkit.Must(t, json.Unmarshal(got.Body, &c))
		if c.Count != len(c.Members) {
			t.Errorf("%s: %s counts %d of its %d members", when, coll, c.Count, len(c.Members))
		}
		for sensor, listed := range sensors {
			if has := slices.ContainsFunc(c.Members, func(m struct {
				ID string `json:"@odata.id"`
			}) bool {
				return m.ID == sensor
			}); has != listed {
				t.Errorf("%s: %s lists %s %v, want %v", when, coll, sensor, has, listed)
			}
		}
	}
}

// readingPlaces is each reading of the machine's sensors, legacy thermal members and listed readings, its surface, and
// the signal it shows: a sensor's by the platform's stated row, a legacy member's by its sensor number, a listed
// reading's by the sensor it names.
func readingPlaces(t *testing.T, m *machines.M) map[spot]readingPlace {
	t.Helper()
	pl := m.PlatformAt(t, m.Bundles(t)[0])
	number := m.Families(t).Rules[m.Machine.Family].Aliases.SensorNumber
	out := map[spot]readingPlace{}
	byNumber, byPath := map[string]string{}, map[string]string{}
	for i := 0; m.Path("Sensor", i) != ""; i++ {
		p := m.Path("Sensor", i)
		sig := machines.SignalAt(t, pl, p+"#/Reading")
		out[spot{p, "/Reading"}] = readingPlace{profile.SensorReading, sig}
		byPath[p] = sig
		if n := m.Declared(t, p, number); number != "" && n != "" {
			byNumber[n] = sig
		}
	}
	for i := 0; m.Path("Thermal", i) != ""; i++ {
		p := m.Path("Thermal", i)
		for j := range declaredLen(t, m, p, "/Temperatures") {
			at := "/Temperatures/" + strconv.Itoa(j)
			if sig, ok := byNumber[m.Declared(t, p, at+"/SensorNumber")]; ok {
				out[spot{p, at + "/ReadingCelsius"}] = readingPlace{profile.Legacy, sig}
			}
		}
	}
	for i := 0; m.Path("ThermalMetrics", i) != ""; i++ {
		p := m.Path("ThermalMetrics", i)
		for j := range declaredLen(t, m, p, "/TemperatureReadingsCelsius") {
			at := "/TemperatureReadingsCelsius/" + strconv.Itoa(j)
			var src string
			testkit.Must(t, json.Unmarshal([]byte(m.Declared(t, p, at+"/DataSourceUri")), &src))
			if sig, ok := byPath[src]; ok {
				out[spot{p, at + "/Reading"}] = readingPlace{profile.Listed, sig}
			}
		}
	}
	return out
}

// wantInvalid is the literal a place serves for a reading the machine cannot read, in form, and whether it serves one:
// null, none, the last reading served, or with no form stated the default, null where the family writes one and as
// captured where it does not.
func wantInvalid(t *testing.T, m *machines.M, fam profile.Profile, p spot, form profile.Invalid, last string) (string, bool) {
	t.Helper()
	switch form.Reading {
	case profile.Null:
		return "null", true
	case profile.Omitted:
		return "", false
	case profile.Last:
		return last, true
	}
	if fam.Bodies.UnreadNull.V {
		return "null", true
	}
	return m.Declared(t, p.path, p.pointer), true
}

func numeric(lit string) bool {
	_, err := strconv.ParseFloat(strings.Trim(lit, `"`), 64)
	return err == nil
}

// A snapshot holds each count, a held one at the top of its range included, and a restore puts every surface back on
// it; released, a count at the top stays there.
func TestCountersRestored(t *testing.T) {
	t.Parallel()
	m := machines.Named(t, countedMachine)
	tl := tallyOf(t, m)
	const top = "9223372036854775807"
	tl.advance(t, 3*time.Second)
	for id := range tl.places {
		if strings.HasPrefix(id, "chassis.energy") {
			operated(t, tl.r.n, "hold", holding(id, top))
		}
	}
	tl.advance(t, time.Second)
	saved, snap := tl.counts(t, "saved"), snapshotOf(t, tl.r.n)
	tl.advance(t, time.Minute)
	if code, body := adminSend(t, tl.r.n, "POST", "/admin/v1/restore", snap); code != 204 {
		t.Fatalf("restore = %d %s", code, body)
	}
	if got := tl.counts(t, "restored"); !maps.Equal(got, saved) {
		t.Errorf("restored, the counts read %v, want %v", got, saved)
	}
	for id := range tl.places {
		operated(t, tl.r.n, "release", `{"signal":"`+id+`"}`)
	}
	tl.advance(t, 3*time.Second)
	for id, n := range tl.counts(t, "released") {
		if strings.HasPrefix(id, "chassis.energy") && strconv.FormatInt(n, 10) != top || n < saved[id] {
			t.Errorf("released, %s counts %d from %d; want it on from there, and a count at the top kept there", id, n,
				saved[id])
		}
	}
}
