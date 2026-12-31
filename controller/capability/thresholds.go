// SPDX-License-Identifier: BSD-3-Clause

package capability

import (
	"cmp"
	"encoding/json"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/sineferro/libhootl/encoding/jsondoc"
	"github.com/sineferro/roost/platform/signal"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
)

// ThresholdPlace is where a controller shows the number of a limit of a signal.
type ThresholdPlace struct {
	controller.Place
	Signal, Limit string
}

const resetThresholds = "/Actions/Sensor.ResetThresholdsToDefaults"

// thresholds takes the writes of the numbers of limits where the controller shows them, and of their hysteresis beside them. No
// set names it: a resource that takes no PATCH refuses these as it does any other.
type thresholds struct {
	places map[controller.Place]threshold
	arrays map[controller.Place]bool // those that hold a place, which a PATCH writes whole
	patch  map[string]bool           // the resources that take one
}

type threshold struct{ signal, word string }

// buildThresholds leaves out the places that another capability has.
func buildThresholds(s *Set, b *building) {
	t := &thresholds{places: map[controller.Place]threshold{}, arrays: map[controller.Place]bool{}, patch: map[string]bool{}}
	taken := func(at controller.Place) bool {
		return slices.ContainsFunc(s.parts, func(p part) bool {
			return slices.ContainsFunc(p.claims(), func(c controller.Place) bool {
				return c.Path == at.Path && (within(at.Pointer, c.Pointer) || within(c.Pointer, at.Pointer))
			})
		})
	}
	for _, p := range b.ctx.Thresholds {
		res, ok := b.ctx.Source.Captured(p.Path)
		if !ok || taken(p.Place) {
			continue
		}
		t.patch[p.Path] = controller.Allows(res.Header, http.MethodPatch)
		t.places[p.Place] = threshold{p.Signal, p.Limit}
		if array, _, is := inArray(p.Pointer); is {
			t.arrays[controller.Place{Path: p.Path, Pointer: array}] = true
			continue
		}
		above, is := strings.CutSuffix(p.Pointer, "/Reading")
		at := controller.Place{Path: p.Path, Pointer: above + "/HysteresisReading"}
		if v, err := jsondoc.Locate(res.Body, at.Pointer); is && err == nil && !taken(at) &&
			controller.JSONKind(res.Body[v.Start:v.End]) == '0' {
			t.places[at] = threshold{p.Signal, statekey.HysteresisOf(p.Limit)}
		}
	}
	if len(t.places) > 0 {
		s.parts = append(s.parts, t)
	}
}

// inArray is the array that holds the member at pointer in one of its elements, and what of it is below the array.
func inArray(pointer string) (array, below string, is bool) {
	parts := strings.Split(pointer, "/")
	if len(parts) != 4 {
		return "", "", false
	}
	_, err := strconv.Atoi(parts[2])
	return "/" + parts[1], "/" + parts[2] + "/" + parts[3], err == nil
}

func (t *thresholds) claims() []controller.Place {
	var out []controller.Place
	for at := range t.places {
		out = append(out, at)
	}
	return out
}

func (t *thresholds) properties(out map[controller.Place]controller.WriteRule) {
	for at := range t.places {
		if _, _, held := inArray(at.Pointer); t.patch[at.Path] && !held {
			out[at] = controller.WriteRule{Class: controller.WriteBound}
		}
	}
	for at := range t.arrays {
		if t.patch[at.Path] {
			out[at] = controller.WriteRule{Class: controller.WriteBound}
		}
	}
}

// shown is each hysteresis that is another than the capture's: below zero where a reading is back below its threshold. The
// binding shows the numbers.
func (t *thresholds) shown(path string, snap machine.Instant) []controller.Property {
	var out []controller.Property
	for at, p := range t.places {
		if at.Path != path || !p.hysteresis() {
			continue
		}
		if v, held := snap.Value(statekey.LimitHysteresis(p.signal, p.word)); held {
			text := v.Text
			if n, _, _ := signal.Number(text); p.word == statekey.UpperHysteresis && n != 0 {
				text = "-" + text
			}
			out = append(out, controller.Property{Pointer: at.Pointer, Value: json.RawMessage(text)})
		}
	}
	return out
}

func (p threshold) hysteresis() bool {
	return p.word == statekey.UpperHysteresis || p.word == statekey.LowerHysteresis
}

// number is the number of a limit that v is, "" for a null, which takes the threshold out.
func (p threshold) number(v json.RawMessage) (string, controller.Verdict) {
	switch controller.JSONKind(v) {
	case 'n':
		if p.hysteresis() {
			return "", controller.TypeError
		}
		return "", controller.Passed
	case '0':
	default:
		return "", controller.TypeError
	}
	text := string(v)
	if f, err := strconv.ParseFloat(text, 64); err == nil && strings.ContainsAny(text, "eE") {
		text = strconv.FormatFloat(f, 'f', -1, 64)
	}
	if p.hysteresis() { // which way it goes is its limit's to say
		text = strings.TrimPrefix(text, "-")
	}
	if n, _, ok := signal.Number(text); !ok || n == math.MinInt64 {
		return "", controller.FormatError
	}
	return text, controller.Passed
}

// asked are the thresholds that a PATCH of the property p at path sets, each with its value.
func (t *thresholds) asked(path string, p controller.Property) (set map[threshold]json.RawMessage, ok bool) {
	at := controller.Place{Path: path, Pointer: p.Pointer}
	if one, is := t.places[at]; is {
		return map[threshold]json.RawMessage{one: p.Value}, true
	}
	var elements []map[string]json.RawMessage
	if !t.arrays[at] || json.Unmarshal(p.Value, &elements) != nil {
		return nil, false
	}
	set = map[threshold]json.RawMessage{}
	for i, members := range elements {
		for name, v := range members {
			one, is := t.places[controller.Place{Path: path, Pointer: p.Pointer + "/" + strconv.Itoa(i) + jsondoc.Pointer(name)}]
			switch {
			case is:
				set[one] = v
			case name != "MemberId" && name != "@odata.id": // which only say whose the element is
				return nil, false
			}
		}
	}
	return set, true
}

// thresholdsAt is the judge of the thresholds of one resource, which a write changes together.
type thresholdsAt struct {
	*thresholds
	path string
}

func (t thresholdsAt) check(p controller.Property) controller.Verdict {
	set, ok := t.asked(t.path, p)
	if !ok {
		return controller.TypeError
	}
	for one, v := range set {
		if _, bad := one.number(v); bad != controller.Passed {
			return bad
		}
	}
	return controller.Passed
}

// act is nil for a write that gives the limits of one side two hystereses, as they have one.
func (t thresholdsAt) act(props []controller.Property, _ machine.Instant) machine.Act {
	numbers := map[string]map[string]string{}
	for _, p := range props {
		set, _ := t.asked(t.path, p)
		for one, v := range set {
			text, _ := one.number(v)
			if numbers[one.signal] == nil {
				numbers[one.signal] = map[string]string{}
			}
			if was, given := numbers[one.signal][one.word]; given {
				if !sameNumber(was, text) {
					return nil
				}
				text = min(was, text) // whichever of them came first
			}
			numbers[one.signal][one.word] = text
		}
	}
	var acts []machine.Act
	for id, set := range numbers {
		acts = append(acts, machine.SetThresholds{Signal: id, Numbers: set})
	}
	slices.SortFunc(acts, func(a, b machine.Act) int {
		return cmp.Compare(a.(machine.SetThresholds).Signal, b.(machine.SetThresholds).Signal)
	})
	return machine.All(acts...)
}

// sameNumber says whether two numbers of thresholds, "" for none, are one, however they are written.
func sameNumber(a, b string) bool {
	x, _, isX := signal.Number(a)
	y, _, isY := signal.Number(b)
	return isX == isY && x == y
}

// action takes the action of a sensor that gives its thresholds back.
func (t *thresholds) action(path string, props []controller.Property) controller.ActionOutcome {
	sensor, is := strings.CutSuffix(path, resetThresholds)
	var signals []string
	for at, p := range t.places {
		if at.Path == sensor && !slices.Contains(signals, p.signal) {
			signals = append(signals, p.signal)
		}
	}
	switch {
	case !is || len(signals) == 0:
		return controller.ActionOutcome{}
	case len(props) > 0:
		return controller.ActionOutcome{Verdict: controller.Malformed}
	}
	slices.Sort(signals)
	acts := make([]machine.Act, len(signals))
	for i, id := range signals {
		acts[i] = machine.ClearThresholds{Signal: id}
	}
	return controller.ActionOutcome{Verdict: controller.Passed, Act: machine.All(acts...)}
}
