// SPDX-License-Identifier: BSD-3-Clause

package belief

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"maps"
	"slices"
	"time"

	"github.com/sineferro/libhootl/encoding/jsonwalk"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

// The bounds on a saved state beside those on what a wrapper holds: entries a belief or an act's list holds, and bytes
// of one text and one number as written.
const (
	maxList   = 1 << 16
	maxText   = 8 << 10
	maxNumber = 32
)

// State is what a wrapper held, as a snapshot saved it, not yet checked against a wrapper's rules.
type State struct {
	now time.Time
	held
}

// A wrapper's state, as Save writes it, is one JSON object:
//
//	{"now": "<RFC 3339>", "attempts": {"<effect>": n}, "dropped": n, "overflow": n,
//	 "armed": [{"id", "effect", "count", "after", "for", "added", "applied"}],
//	 "deferred": [{"id", "effect", "until", "at", "act": {"<kind>": {...}}, "targets": ["<key>"]}],
//	 "overlay": [{"key", "text", "validity", "gone", "entry", "cause": {"id", "effect", "outcome", "by", "at"}}],
//	 "refused": [{"id", "effect", "outcome", "at"}]}
//
// after and for are nanoseconds. Each instant is of the node clock. A restore moves what is pending, an armed entry's
// added and a deferred effect's at, by as much as the clock has moved since the save, as the machine moves what it has
// scheduled; history, a cause's at and a refusal's at, keeps its instant.
type stateForm struct {
	Now      time.Time      `json:"now"`
	Attempts map[string]int `json:"attempts"`
	Dropped  int            `json:"dropped"`
	Overflow int            `json:"overflow"`
	Armed    []armedForm    `json:"armed"`
	Deferred []pendingForm  `json:"deferred"`
	Overlay  []rowForm      `json:"overlay"`
	Refused  []Refusal      `json:"refused"`
}

type armedForm struct {
	ID      int       `json:"id"`
	Effect  string    `json:"effect"`
	Count   int       `json:"count"`
	After   int64     `json:"after"`
	For     int64     `json:"for"`
	Added   time.Time `json:"added"`
	Applied int       `json:"applied"`
}

type pendingForm struct {
	ID      int                       `json:"id"`
	Effect  string                    `json:"effect"`
	Until   string                    `json:"until"`
	At      time.Time                 `json:"at"`
	Act     map[string]map[string]any `json:"act"`
	Targets []statekey.Key            `json:"targets"`
}

type rowForm struct {
	Key      statekey.Key     `json:"key"`
	Text     string           `json:"text"`
	Validity machine.Validity `json:"validity"`
	Gone     bool             `json:"gone"`
	Entry    int              `json:"entry"`
	Cause    causeForm        `json:"cause"`
}

type causeForm struct {
	ID      int       `json:"id"`
	Effect  string    `json:"effect"`
	Outcome string    `json:"outcome"`
	By      string    `json:"by"`
	At      time.Time `json:"at"`
}

// Save is what the wrapper holds, as a snapshot keeps it; none where it holds nothing, so that a snapshot of a node
// that never desynced is as one of a node that cannot.
func (b *Machine) Save() (jsontext.Value, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return (&State{now: b.clk.Now(), held: b.held}).Encode()
}

// Encode is s as Save writes it: none where s holds nothing.
func (s *State) Encode() (jsontext.Value, error) {
	h := &s.held
	if len(h.armed)+len(h.deferred)+len(h.overlay)+len(h.attempts)+h.dropped+h.overflow+len(h.refused) == 0 {
		return nil, nil
	}
	f := stateForm{Now: s.now.UTC(), Attempts: maps.Clone(h.attempts), Dropped: h.dropped, Overflow: h.overflow,
		Armed: []armedForm{}, Deferred: []pendingForm{}, Overlay: []rowForm{}, Refused: append([]Refusal{}, h.refused...)}
	for _, e := range h.armed {
		f.Armed = append(f.Armed, armedForm{e.id, e.effect, e.Count, int64(e.After), int64(e.For), e.Added, e.Applied})
	}
	for _, d := range h.deferred {
		f.Deferred = append(f.Deferred, pendingForm{d.id, d.effect, d.until, d.at, actForm(d.act), d.targets})
	}
	for _, k := range slices.Sorted(maps.Keys(h.overlay)) {
		r := h.overlay[k]
		f.Overlay = append(f.Overlay, rowForm{k, r.value.Text, r.value.Validity, r.gone, r.entry, causeForm(r.cause)})
	}
	return jsonv2.Marshal(f, jsonv2.Deterministic(true))
}

// actForm is an act a deferred effect holds, as its kind and its members.
func actForm(a machine.Act) map[string]map[string]any {
	switch a := a.(type) {
	case machine.Power:
		return map[string]map[string]any{"power": {"computer": a.Computer, "op": a.Op}}
	case machine.Reset:
		form := map[string]any{"target": a.Target, "class": a.Class}
		if a.Forced {
			form["forced"] = true
		}
		return map[string]map[string]any{"reset": form}
	case machine.Boot:
		var order any
		if a.Order != nil {
			order = a.Order
		}
		return map[string]map[string]any{"boot": {"computer": a.Computer, "target": a.Target, "mode": a.Mode,
			"next": a.Next, "continuous": a.Continuous, "disabled": a.Disabled, "order": order}}
	case machine.BootOrder:
		return map[string]map[string]any{"boot-order": {"computer": a.Computer, "entries": append([]string{}, a.Entries...)}}
	case machine.Stage:
		return map[string]map[string]any{"stage": {"computer": a.Computer, "settings": maps.Clone(a.Settings), "now": a.Now}}
	case machine.Media:
		return map[string]map[string]any{"media": {"computer": a.Computer, "slot": a.Slot, "image": a.Image}}
	case machine.WriteSlot:
		return map[string]map[string]any{"write-slot": {"component": a.Component, "firmware": a.Firmware, "slot": a.Slot,
			"version": a.Version}}
	case machine.Choose:
		return map[string]map[string]any{"choose": chooseForm(a)}
	case machine.ChooseAll:
		all := make([]map[string]any, len(a.Choices))
		for i, c := range a.Choices {
			all[i] = chooseForm(c)
		}
		return map[string]map[string]any{"choose-all": {"choices": all}}
	}
	return nil
}

func chooseForm(a machine.Choose) map[string]any {
	return map[string]any{"component": a.Component, "choice": a.Choice, "slot": a.Slot, "value": a.Value}
}

// Read reads a wrapper's state from w, each list within its bound, refusing what breaks one as soon as it is met.
func Read(w *jsonwalk.Walk) (*State, error) {
	s := &State{held: empty()}
	text := func(to *string) func() error { return func() (err error) { *to, err = w.Text(maxText); return err } }
	num := func(to *int) func() error { return func() (err error) { *to, err = w.Int(maxNumber); return err } }
	at := func(to *time.Time) func() error { return func() (err error) { *to, err = w.Instant(); return err } }
	err := w.Object(map[string]func() error{
		"now": at(&s.now),
		"attempts": func() error {
			return w.Members(maxText, func(effect string) error {
				n, err := w.Int(maxNumber)
				s.attempts[effect] = n
				return err
			})
		},
		"dropped":  num(&s.dropped),
		"overflow": num(&s.overflow),
		"armed": func() error {
			return w.Elements(maxArmed, func() error {
				e := &entry{}
				var after, span int
				s.armed = append(s.armed, e)
				err := w.Object(map[string]func() error{"id": num(&e.id), "effect": text(&e.effect), "count": num(&e.Count),
					"after": num(&after), "for": num(&span), "added": at(&e.Added), "applied": num(&e.Applied)})
				e.After, e.For = time.Duration(after), time.Duration(span)
				return err
			})
		},
		"deferred": func() error {
			return w.Elements(maxDeferred, func() error {
				d := &pending{}
				s.deferred = append(s.deferred, d)
				return w.Object(map[string]func() error{"id": num(&d.id), "effect": text(&d.effect), "until": text(&d.until),
					"at": at(&d.at), "act": func() (err error) { d.act, err = readAct(w); return err },
					"targets": func() error {
						return w.Elements(maxList, func() error {
							k, err := key(w)
							d.targets = append(d.targets, k)
							return err
						})
					}})
			})
		},
		"overlay": func() error {
			return w.Elements(maxList, func() error {
				r, k := &row{}, statekey.Key("")
				var validity string
				c := &r.cause
				err := w.Object(map[string]func() error{"key": func() (err error) { k, err = key(w); return err },
					"text": text(&r.value.Text), "validity": text(&validity),
					"gone": func() (err error) { r.gone, err = w.Bool(); return err }, "entry": num(&r.entry),
					"cause": func() error {
						return w.Object(map[string]func() error{"id": num(&c.ID), "effect": text(&c.Effect),
							"outcome": text(&c.Outcome), "by": text(&c.By), "at": at(&c.At)})
					}})
				r.value.Validity = machine.Validity(validity)
				if _, twice := s.overlay[k]; twice && err == nil {
					err = jsonwalk.ErrShape
				}
				s.overlay[k] = r
				return err
			})
		},
		"refused": func() error {
			return w.Elements(maxRefused, func() error {
				var r Refusal
				err := w.Object(map[string]func() error{"id": num(&r.ID), "effect": text(&r.Effect),
					"outcome": text(&r.Outcome), "at": at(&r.At)})
				s.refused = append(s.refused, r)
				return err
			})
		},
	})
	if err != nil {
		return nil, ErrState
	}
	return s, nil
}

func key(w *jsonwalk.Walk) (statekey.Key, error) {
	s, err := w.Text(maxText)
	if err != nil {
		return "", err
	}
	k, err := statekey.Parse(s)
	if err != nil {
		return "", jsonwalk.ErrShape
	}
	return k, nil
}

// readAct reads an act of a deferred effect: an object of one member, its kind.
func readAct(w *jsonwalk.Walk) (machine.Act, error) {
	var a machine.Act
	err := w.Members(maxText, func(kind string) error {
		if a != nil {
			return jsonwalk.ErrShape
		}
		var err error
		a, err = readKind(w, kind)
		return err
	})
	if err == nil && a == nil {
		err = jsonwalk.ErrShape
	}
	return a, err
}

func readKind(w *jsonwalk.Walk, kind string) (machine.Act, error) {
	text := func(to *string) func() error { return func() (err error) { *to, err = w.Text(maxText); return err } }
	flag := func(to *bool) func() error { return func() (err error) { *to, err = w.Bool(); return err } }
	list := func(to *[]string) func() error {
		return func() error {
			*to = []string{}
			return w.Elements(maxList, func() error {
				s, err := w.Text(maxText)
				*to = append(*to, s)
				return err
			})
		}
	}
	choose := func() (a machine.Choose, err error) {
		err = w.Object(map[string]func() error{"component": text(&a.Component), "choice": text(&a.Choice),
			"slot": text(&a.Slot), "value": text(&a.Value)})
		return a, err
	}
	var op, class string
	switch kind {
	case "power":
		var a machine.Power
		err := w.Object(map[string]func() error{"computer": text(&a.Computer), "op": text(&op)})
		a.Op = machine.PowerOp(op)
		return a, err
	case "reset":
		var a machine.Reset
		err := w.ObjectWith(map[string]func() error{"target": text(&a.Target), "class": text(&class)},
			map[string]func() error{"forced": flag(&a.Forced)})
		a.Class = machine.ResetClass(class)
		return a, err
	case "boot":
		var a machine.Boot
		err := w.Object(map[string]func() error{"computer": text(&a.Computer), "target": text(&a.Target),
			"mode": text(&a.Mode), "next": text(&a.Next), "continuous": flag(&a.Continuous), "disabled": flag(&a.Disabled),
			"order": func() error {
				if w.Kind() == 'n' {
					_, err := w.Raw(len("null"))
					return err
				}
				return list(&a.Order)()
			}})
		return a, err
	case "boot-order":
		var a machine.BootOrder
		err := w.Object(map[string]func() error{"computer": text(&a.Computer), "entries": list(&a.Entries)})
		return a, err
	case "stage":
		a := machine.Stage{Settings: map[string]string{}}
		err := w.Object(map[string]func() error{"computer": text(&a.Computer), "now": flag(&a.Now),
			"settings": func() error {
				return w.Members(maxText, func(name string) error {
					v, err := w.Text(maxText)
					a.Settings[name] = v
					if len(a.Settings) > maxList {
						err = jsonwalk.ErrBound
					}
					return err
				})
			}})
		return a, err
	case "media":
		var a machine.Media
		err := w.Object(map[string]func() error{"computer": text(&a.Computer), "slot": text(&a.Slot),
			"image": text(&a.Image)})
		return a, err
	case "write-slot":
		var a machine.WriteSlot
		err := w.Object(map[string]func() error{"component": text(&a.Component), "firmware": text(&a.Firmware),
			"slot": text(&a.Slot), "version": text(&a.Version)})
		return a, err
	case "choose":
		return choose()
	case "choose-all":
		var a machine.ChooseAll
		err := w.Object(map[string]func() error{"choices": func() error {
			return w.Elements(maxList, func() error {
				c, err := choose()
				a.Choices = append(a.Choices, c)
				return err
			})
		}})
		return a, err
	}
	return nil, jsonwalk.ErrShape
}

// Check says whether s is a state the wrapper could have saved: of its own rules, every id once, each count in range.
// It changes nothing.
func (b *Machine) Check(s *State) error {
	ids := map[int]bool{}
	id := func(n int) bool {
		ok := n > 0 && !ids[n]
		ids[n] = true
		return ok
	}
	ruled := func(effect string) bool { _, ok := b.rules[effect]; return ok }
	bad := s.dropped < 0 || s.overflow < 0
	for effect, n := range s.attempts {
		bad = bad || b.rules[effect].Pattern == nil || n < 0
	}
	for _, e := range s.armed {
		bad = bad || !id(e.id) || !ruled(e.effect) || !e.Valid()
	}
	for _, d := range s.deferred {
		r := b.rules[d.effect]
		bad = bad || !id(d.id) || r.Outcome != platform.DesyncDeferred || d.until != r.Until || effectOf(d.act) != d.effect
	}
	for _, r := range s.overlay {
		c := r.cause
		bad = bad || r.entry < 0 || !ruled(c.Effect) || c.ID < 0 || c.By != "act" && c.By != "pattern" ||
			!slices.Contains(machine.Validities, r.value.Validity)
	}
	for _, r := range s.refused {
		bad = bad || r.ID <= 0 || !ruled(r.Effect)
	}
	if bad {
		return ErrState
	}
	return nil
}

// Fit drops from s what the wrapper's rules do not hold and a level may lose: the attempts of an effect it counts by no
// pattern, and the refused landings and believed values of an effect it has no rule for, so that the truth is read
// again. What s holds armed or deferred it keeps, for Check to judge.
func (b *Machine) Fit(s *State) {
	ruled := func(effect string) bool { _, ok := b.rules[effect]; return ok }
	maps.DeleteFunc(s.attempts, func(effect string, _ int) bool { return b.rules[effect].Pattern == nil })
	s.refused = slices.DeleteFunc(s.refused, func(r Refusal) bool { return !ruled(r.Effect) })
	maps.DeleteFunc(s.overlay, func(_ statekey.Key, r *row) bool { return !ruled(r.cause.Effect) })
}

// Pending says whether s holds what is still to land, an armed entry or a deferred effect, which a level without its
// rule cannot take; counts, refused landings and believed values it may drop.
func (s *State) Pending() bool {
	return len(s.armed)+len(s.deferred) > 0
}

// Clear removes the armed entry id.
func (h *held) Clear(id int) error {
	n := len(h.armed)
	h.armed = slices.DeleteFunc(h.armed, func(e *entry) bool { return e.id == id })
	if len(h.armed) == n {
		return ErrNoID
	}
	return nil
}

// ClearAll removes every armed entry, and the history.
func (h *held) ClearAll() {
	h.armed, h.attempts, h.dropped, h.overflow, h.refused = nil, map[string]int{}, 0, 0, nil
}

// Report is the report of controller as s holds it, against the machine's truth.
func (s *State) Report(controller string, truth machine.Instant) Report {
	return report(controller, s.armed, s.asShown(), truth)
}

// Top is the largest id of an entry s holds, 0 for none.
func (s *State) Top() int {
	top := 0
	for _, e := range s.armed {
		top = max(top, e.id)
	}
	for _, d := range s.deferred {
		top = max(top, d.id)
	}
	return top
}

// Load makes a copy of s, checked, what the wrapper holds, what is pending moved by as much as the clock has moved since s was
// saved and history at its instants; none holds nothing. It runs on the machine's writer, beside the restore of the
// machine, and readers see it once the writer shows its step.
func (b *Machine) Load(s *State) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.dirty = true
	if s == nil {
		b.held = empty()
		return
	}
	shift := b.clk.Now().Sub(s.now)
	h := held{overlay: make(map[statekey.Key]*row, len(s.overlay)), attempts: maps.Clone(s.attempts), dropped: s.dropped,
		overflow: s.overflow, refused: slices.Clone(s.refused)}
	for _, e := range s.armed {
		c := *e
		c.Added = c.Added.Add(shift)
		h.armed = append(h.armed, &c)
	}
	for _, d := range s.deferred {
		c := *d
		c.at, c.targets = c.at.Add(shift), slices.Clone(c.targets)
		h.deferred = append(h.deferred, &c)
	}
	for k, r := range s.overlay {
		c := *r
		h.overlay[k] = &c
	}
	b.held = h
}
