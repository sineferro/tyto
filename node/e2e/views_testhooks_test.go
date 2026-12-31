// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"math/big"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/encoding/jsondoc"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/start/quantity"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/node/nodetest"
)

// crossViewChanges give tyto's own roost what the case needs and its machines lack: each riser card's link width
// shown in a second place, a listed copy of a reading captured at another value than its sensor, and a report entry
// captured at another value than its quantity.
var crossViewChanges = []machines.Change{
	machines.Replace("machines/riser.yaml", "      PCIeDevices: {\"@odata.id\": /redfish/v1/Chassis/1/PCIeDevices}\n",
		"      PCIeDevices: {\"@odata.id\": /redfish/v1/Chassis/1/PCIeDevices}\n"+
			"      Oem: {Synthetic: {Lanes: {Card1: 16, Card2: 1}}}\n"),
	machines.Replace("platforms/riser/controllers/bmc/L1.yaml", "  - {at: \"/redfish/v1/Chassis/1/Thermal#/Temperatures/0/",
		"  - {at: \"/redfish/v1/Chassis/1#/Oem/Synthetic/Lanes/Card1\", source: card1.link-width}\n"+
			"  - {at: \"/redfish/v1/Chassis/1#/Oem/Synthetic/Lanes/Card2\", source: card2.link-width}\n"+
			"  - {at: \"/redfish/v1/Chassis/1/Thermal#/Temperatures/0/"),
	machines.Replace("machines/counted.yaml", "Sensors/CardTemp, Reading: 40.0}", "Sensors/CardTemp, Reading: 39.5}"),
	machines.Replace("machines/counted.yaml", `MetricValue: "92000"`, `MetricValue: "91990"`),
}

// The fault classes a cross-view walk puts a machine through.
const (
	atRest      = "rest"
	held        = "hold"
	offset      = "offset"
	frozen      = "freeze"
	conditioned = "condition"
	absent      = "absent"
	contained   = "containment"
	linkSet     = "link"
	misseated   = "misseat"
)

// crossView is a modelled node walked on its clock, one driver, and what the walk saw of it.
type crossView struct {
	t       *testing.T
	m       *machines.M
	r       *replay
	groups  map[quantity.Source][]quantity.Row // the places that show each quantity, the reports' entries aside
	entries []quantity.Row
	start   map[quantity.Source]string
	moved   map[quantity.Source]bool
	seen    map[int64]map[quantity.Source]string // each quantity as its places showed it first at each instant
	class   string                               // the class of the act last taken
	targets []string                             // the signals or parts the act last taken was on
	last    map[quantity.Source]string           // each quantity as the last look saw it
	before  map[quantity.Source]string           // each quantity just before the act last taken
	touched map[string]int                       // looks at a quantity two places show that its act moved, by class
	apart   int                                  // copies seen holding their captured text while the quantity stood
	early   int                                  // entries seen holding their captured value against their quantity's
}

func newCrossView(t *testing.T, m *machines.M) *crossView {
	t.Helper()
	r := firstModelled(t, m)
	cv := &crossView{t: t, m: m, r: r, groups: map[quantity.Source][]quantity.Row{}, moved: map[quantity.Source]bool{},
		seen: map[int64]map[quantity.Source]string{}, class: atRest, touched: map[string]int{}}
	for _, row := range r.n.Rows() {
		if row.Surface == profile.Report && row.At != "" {
			cv.entries = append(cv.entries, row)
			continue
		}
		cv.groups[row.Source] = append(cv.groups[row.Source], row)
	}
	cv.start = cv.look("at the start")
	return cv
}

// presence says whether the places of src show a part's presence: a member listed while it is present.
func presence(rows []quantity.Row) bool {
	return slices.ContainsFunc(rows, func(r quantity.Row) bool {
		_, part := r.Source.Part()
		return part || r.Rule == quantity.MemberRule
	})
}

// shownAt is what a body shows at a pointer, read alike whatever its form: "present" or "absent" for a part's
// presence, "invalid" for a reading that cannot be taken (no resource, no member, null, or the report's invalid
// word), a number exactly, and other text as served.
func shownAt(got *wire.Response, pointer string, presence bool, member, invalid string) string {
	if got.Status != 200 {
		return "invalid"
	}
	if member != "" {
		var list struct {
			Members []struct {
				ID string `json:"@odata.id"`
			}
		}
		if json.Unmarshal(got.Body, &list) == nil && slices.ContainsFunc(list.Members, func(m struct {
			ID string `json:"@odata.id"`
		}) bool {
			return m.ID == member
		}) {
			return "present"
		}
		return "absent"
	}
	at, err := jsondoc.Locate(got.Body, pointer)
	if err != nil {
		return "invalid"
	}
	return canonical(string(got.Body[at.Start:at.End]), presence, invalid)
}

func canonical(lit string, presence bool, invalid string) string {
	var text string
	quoted := json.Unmarshal([]byte(lit), &text) == nil
	switch {
	case lit == "null" || invalid != "" && quoted && text == invalid:
		return "invalid"
	case presence:
		return map[bool]string{true: "absent", false: "present"}[quoted && text == "Absent"]
	}
	if n, ok := new(big.Rat).SetString(strings.Trim(lit, `"`)); ok {
		return n.RatString()
	}
	return lit
}

// look reads every place at the clock's now, the clock still, and holds the walk to the case: the places of one
// quantity show one value, a copy captured apart showing its captured text until its quantity first moves, and each
// report entry shows its quantity as the places showed it at the entry's Timestamp, or as captured until it first
// refreshes. It gives each quantity as its places show it.
func (cv *crossView) look(when string) map[quantity.Source]string {
	t := cv.t
	t.Helper()
	now := cv.now().UnixNano()
	bodies := map[string]*wire.Response{}
	body := func(path string) *wire.Response {
		if bodies[path] == nil {
			bodies[path] = cv.r.Fetch(t, "GET", path)
		}
		return bodies[path]
	}
	shown := map[quantity.Source]string{}
	for _, src := range slices.Sorted(maps.Keys(cv.groups)) {
		rows := cv.groups[src]
		pres := presence(rows)
		readable, out := true, ""
		snap := cv.r.n.Machine().View()
		if k, ok := src.Key(); ok && !pres {
			v, held := snap.Value(k)
			readable = held && v.Validity == machine.Valid
		} else if part, ok := src.Part(); ok {
			_, gone := snap.Value(statekey.Faulted(part, statekey.FaultAbsent))
			_, dark := snap.Value(statekey.Faulted(part, statekey.FaultDark))
			gone = gone || dark
			out = map[bool]string{true: "absent", false: "present"}[gone]
		}
		values := map[string][]string{}
		literal := func(row quantity.Row) string {
			if got := body(row.Path); got.Status == 200 {
				if at, err := jsondoc.Locate(got.Body, row.Pointer); err == nil {
					return string(got.Body[at.Start:at.End])
				}
			}
			return ""
		}
		// asCaptured holds a place that writes no invalid form of its own to its captured text.
		asCaptured := func(row quantity.Row, why string) {
			if lit, want := literal(row), cv.captured(row.Path, row.Pointer); lit != want {
				t.Errorf("%s (%s): %s shows %s %s, want %s as captured", when, cv.class, row.Place(), lit, why, want)
			}
		}
		var copies []quantity.Row
		for _, row := range rows {
			switch {
			case row.Apart:
				copies = append(copies, row)
			case !readable && !cv.writesInvalid(row):
				asCaptured(row, "unread, its surface writing no invalid form")
			default:
				member := ""
				if row.Rule == quantity.MemberRule {
					testkit.Must(t, json.Unmarshal([]byte(cv.captured(row.Path, row.Pointer+"/@odata.id")), &member))
				}
				v := shownAt(body(row.Path), row.Pointer, pres, member, "")
				values[v] = append(values[v], row.Place())
			}
		}
		if _, ok := values["invalid"]; len(values) > 1 || readable == ok && len(values) > 0 {
			t.Errorf("%s (%s): %s, readable %t, shows %v, want one value, invalid where it cannot be read", when, cv.class,
				src, readable, values)
		}
		for v := range values {
			shown[src] = v
		}
		if !readable {
			shown[src] = "invalid"
		}
		if out != "" && shown[src] != out {
			t.Errorf("%s (%s): %s shows %s, want %s as the machine holds the part", when, cv.class, src, shown[src], out)
		}
		if cv.start != nil && shown[src] != cv.start[src] {
			cv.moved[src] = true
		}
		for _, row := range copies {
			switch {
			case !cv.moved[src]:
				asCaptured(row, "before its quantity moved")
				if canonical(cv.captured(row.Path, row.Pointer), pres, "") != shown[src] {
					cv.apart++
				}
			case !readable && !cv.writesInvalid(row):
				asCaptured(row, "unread, its surface writing no invalid form")
			default:
				if v := canonical(literal(row), pres, ""); v != shown[src] {
					t.Errorf("%s (%s): the copy at %s shows %s once its quantity moved, want %s as its other places show",
						when, cv.class, row.Place(), v, shown[src])
				}
			}
		}
		// A freeze moves nothing: it holds what would have moved.
		if len(rows) > 1 && cv.targeted(src) && (cv.class == frozen || shown[src] != cv.before[src]) {
			cv.touched[cv.class]++
		}
	}
	if _, ok := cv.seen[now]; !ok {
		cv.seen[now] = shown
	}
	for _, row := range cv.entries {
		got := body(row.Path)
		invalid := generate.Bodies(family(t, cv.m), row.Controller).Report.V.Invalid
		value, stamp := shownAt(got, row.Pointer, false, "", invalid), ""
		if at, err := jsondoc.Locate(got.Body, row.Pointer[:strings.LastIndexByte(row.Pointer, '/')]+"/Timestamp"); err == nil {
			testkit.Must(t, json.Unmarshal(got.Body[at.Start:at.End], &stamp))
		}
		if stamp == row.At {
			if want := canonical(row.Held, false, ""); value != want {
				t.Errorf("%s (%s): the entry at %s, unrefreshed, shows %s, want %s as captured", when, cv.class, row.Place(),
					value, want)
			} else if want != cv.seen[now][row.Source] {
				cv.early++
			}
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, stamp)
		testkit.Must(t, err)
		was, ok := cv.seen[at.UnixNano()][row.Source]
		if !ok {
			t.Errorf("%s (%s): the entry at %s is stamped %s, an instant the walk never saw", when, cv.class, row.Place(),
				stamp)
		} else if want := was; want == "invalid" && invalid == "" {
			// A family that gives no invalid value leaves an unread entry's value as captured.
			if value != canonical(row.Held, false, "") {
				t.Errorf("%s (%s): the entry at %s stamped %s shows %s, unread, want %s as captured", when, cv.class,
					row.Place(), stamp, value, row.Held)
			}
		} else if value != want {
			t.Errorf("%s (%s): the entry at %s stamped %s shows %s, want %s as its quantity's places showed then", when,
				cv.class, row.Place(), stamp, value, want)
		}
	}
	cv.last = shown
	return shown
}

// writesInvalid says whether row's surface writes a reading that cannot be read in a form of its own.
func (cv *crossView) writesInvalid(row quantity.Row) bool {
	bodies := generate.Bodies(family(cv.t, cv.m), row.Controller)
	_, stated := bodies.Invalid[row.Surface]
	return stated || bodies.UnreadNull.V
}

// captured is the literal the capture holds at pointer in the resource at path.
func (cv *crossView) captured(path, pointer string) string {
	cv.t.Helper()
	body := nodetest.ResourceAt(cv.t, cv.r.store, path).Body
	at, err := jsondoc.Locate(body, pointer)
	if err != nil {
		cv.t.Fatalf("the capture holds nothing at %s#%s", path, pointer)
	}
	return string(body[at.Start:at.End])
}

// targeted says whether src is a quantity of the act last taken: the signal it names, or the presence or a quantity
// of a part it names.
func (cv *crossView) targeted(src quantity.Source) bool {
	name := strings.TrimPrefix(strings.TrimPrefix(string(src), "c:"), statekey.Quantity("").String())
	return slices.ContainsFunc(cv.targets, func(on string) bool { return name == on || strings.HasPrefix(name, on+".") })
}

// act takes an operator act of class on targets and looks at the instant it lands, then over two ticks.
func (cv *crossView) act(class string, targets []string, path, body string) {
	t := cv.t
	t.Helper()
	cv.before = cv.last
	adminWant(t, cv.r.n, 204, "POST", "/admin/v1/machine/"+path, body)
	cv.class, cv.targets = class, targets
	since := cv.now()
	cv.look(path + " " + body)
	cv.ticks(2, path+" "+body)
	// The entries of the quantities acted on refresh under the act, which a report's interval may hold off.
	for range 120 {
		if !slices.ContainsFunc(cv.entries, func(row quantity.Row) bool {
			return cv.targeted(row.Source) && cv.stampOf(row).Before(since)
		}) {
			cv.class, cv.targets = atRest, nil
			return
		}
		cv.ticks(1, path+" "+body)
	}
	t.Errorf("two minutes past %s %s an entry of a quantity it acted on has not refreshed", path, body)
}

// now is the node clock's now, as the operator reads it.
func (cv *crossView) now() time.Time {
	cv.t.Helper()
	var clk struct{ Now time.Time }
	testkit.Must(cv.t, json.Unmarshal([]byte(adminWant(cv.t, cv.r.n, 200, "GET", "/admin/v1/clock", "")), &clk))
	return clk.Now
}

// stampOf is the Timestamp the entry at row's place is served with.
func (cv *crossView) stampOf(row quantity.Row) time.Time {
	cv.t.Helper()
	var text string
	lit := servedLiteral(cv.t, cv.r, row.Path, row.Pointer[:strings.LastIndexByte(row.Pointer, '/')]+"/Timestamp")
	testkit.Must(cv.t, json.Unmarshal([]byte(lit), &text))
	at, err := time.Parse(time.RFC3339Nano, text)
	testkit.Must(cv.t, err)
	return at
}

// ticks moves the clock a second at a time, n times, looking at each.
func (cv *crossView) ticks(n int, after string) {
	cv.t.Helper()
	for i := range n {
		advancedBy(cv.t, cv.r.n, "1s")
		cv.look(fmt.Sprintf("tick %d after %s", i+1, after))
	}
}

// walk puts the machine through each fault class its platform offers, each undone where it can be.
func (cv *crossView) walk(hw platform.Hardware) {
	cv.ticks(3, "the start")
	for _, s := range slices.Sorted(maps.Keys(hw.Signals)) {
		on, sig := []string{s}, `{"signal":"`+s+`"}`
		cv.act(held, on, "hold", `{"signal":"`+s+`","value":"3000"}`)
		cv.act(held, on, "release", sig)
		// What goes on from what it last read takes no offset.
		if from := hw.Signals[s].From; !strings.HasPrefix(from, "counter(") && !strings.HasPrefix(from, "hysteresis(") {
			cv.act(offset, on, "offset", `{"signal":"`+s+`","by":"-7"}`)
			cv.act(offset, on, "release", sig)
		}
		cv.act(frozen, on, "freeze", sig)
		cv.act(frozen, on, "release", sig)
	}
	parts := slices.Sorted(maps.Keys(hw.Components))
	carried := func(board string) []string {
		return slices.DeleteFunc(slices.Clone(parts), func(c string) bool { return hw.Components[c].Board != board })
	}
	for _, p := range slices.Sorted(maps.Keys(hw.Links)) {
		if w := hw.Links[p].Width; w > 1 {
			cv.act(linkSet, []string{p}, "link", fmt.Sprintf(`{"component":%q,"width":%d}`, p, w/2))
			cv.act(linkSet, []string{p}, "link", fmt.Sprintf(`{"component":%q,"width":%d}`, p, w))
		}
	}
	// A reseat with the host on may leave a part sitting badly again, so the parts are pulled only after.
	for _, p := range parts {
		if _, linked := hw.Links[p]; linked {
			cv.act(misseated, []string{p}, "misseat", `{"component":"`+p+`"}`)
			cv.act(misseated, []string{p}, "reseat", `{"component":"`+p+`"}`)
		} else if c := carried(p); slices.ContainsFunc(c, func(c string) bool { _, l := hw.Links[c]; return l }) {
			cv.act(misseated, c, "misseat", `{"component":"`+p+`"}`)
			cv.act(misseated, c, "reseat", `{"component":"`+p+`"}`)
		}
	}
	for _, p := range parts {
		on, part := []string{p}, `{"component":"`+p+`"}`
		cv.act(conditioned, on, "condition", `{"component":"`+p+`","health":"`+statekey.HealthCritical+`"}`)
		cv.act(conditioned, on, "condition", `{"component":"`+p+`","health":"`+statekey.HealthOK+`"}`)
		if len(cv.r.n.Machine().Controllers(p)) > 0 {
			continue // with it out, a controller shows nothing
		}
		cv.act(absent, on, "remove", part)
		if _, linked := hw.Links[p]; linked { // a part that is out has no link to set and no seat to sit badly in
			adminWant(cv.t, cv.r.n, 409, "POST", "/admin/v1/machine/misseat", part, "absent")
			adminWant(cv.t, cv.r.n, 409, "POST", "/admin/v1/machine/link", `{"component":"`+p+`","width":1}`, "absent")
		}
		cv.act(absent, on, "reseat", part)
		if c := carried(p); len(c) > 0 {
			cv.act(contained, c, "remove", part)
			cv.act(contained, c, "reseat", part)
		}
	}
	// Every entry refreshes at least once, so none stands on its captured value alone.
	for range 120 {
		if !slices.ContainsFunc(cv.entries, func(row quantity.Row) bool {
			return cv.stampOf(row).Format(time.RFC3339Nano) == row.At
		}) {
			return
		}
		cv.ticks(1, "the faults")
	}
	cv.t.Errorf("two minutes past the faults an entry still holds its captured stamp")
}

// Every place that shows a quantity shows it alike at each instant, at rest and under each fault class, and each
// report entry shows its quantity as the places showed it at the entry's Timestamp. The two exceptions the model
// states are asserted as such: a report entry shows its captured value until its first refresh, and a copy captured
// apart from its quantity shows its captured text until the quantity first moves.
func TestCrossView(t *testing.T) {
	t.Parallel()
	t.Run("T-TELEM-007", func(t *testing.T) {
		ms, err := machines.Of(machines.Crafted(t, crossViewChanges...))
		testkit.Must(t, err)
		touched, apart, early := map[string]int{}, 0, 0
		for _, m := range ms {
			if m.Machine.Platform == "" {
				continue
			}
			hw := m.PlatformAt(t, m.Bundles(t)[0]).Hardware
			if len(hw.Signals) == 0 {
				continue
			}
			t.Run("machine="+m.Name, func(t *testing.T) {
				cv := newCrossView(t, m)
				cv.walk(hw)
				for c, n := range cv.touched {
					touched[c] += n
				}
				apart, early = apart+cv.apart, early+cv.early
			})
		}
		for _, c := range []string{held, offset, frozen, conditioned, absent, contained, linkSet, misseated} {
			if touched[c] == 0 {
				t.Errorf("no %s moved a quantity two places show: the class is untested", c)
			}
		}
		if apart == 0 || early == 0 {
			t.Errorf("%d looks saw a copy held apart and %d an early entry against its quantity, want some of each",
				apart, early)
		}
	})
}
