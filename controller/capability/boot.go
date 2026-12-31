// SPDX-License-Identifier: BSD-3-Clause

package capability

import (
	"cmp"
	"encoding/json"
	"net/http"
	"path"
	"slices"
	"strings"

	"github.com/sineferro/libhootl/encoding/jsondoc"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
)

// The pointers of a system's boot override, next boot and order.
const (
	enabledAt = "/Boot/BootSourceOverrideEnabled"
	targetAt  = "/Boot/BootSourceOverrideTarget"
	modeAt    = "/Boot/BootSourceOverrideMode"
	nextAt    = "/Boot/BootNext"
	orderAt   = "/Boot/BootOrder"
)

// noTarget is the target of no override, which DMTF has a word for whether or not a system lists it.
const noTarget = "None"

// The values a boot override takes where its capability names none.
var (
	defaultEnablements = []string{"Disabled", "Once", "Continuous"}
	defaultModes       = []string{"UEFI", "Legacy"}
)

// bootOptions are the system's boot options: each one's reference, in captured order, and its display name.
type bootOptions struct {
	refs    []string
	display map[string]string
}

// optionsOf reads the system's boot options once.
func (b *building) optionsOf() (*bootOptions, error) {
	if b.options != nil {
		return b.options, nil
	}
	sys, err := b.systemOf()
	if err != nil {
		return nil, err
	}
	o := &bootOptions{display: map[string]string{}}
	paths, ok := members(b.ctx.Source, sys.Boot.BootOptions.ID)
	if !ok && sys.Boot.BootOptions.ID != "" {
		return nil, ErrConfig
	}
	for _, p := range paths {
		var opt struct {
			ID      string `json:"Id"`
			Ref     string `json:"BootOptionReference"`
			Display string `json:"DisplayName"`
		}
		if !body(b.ctx.Source, p, &opt) || opt.Ref == "" && opt.ID == "" {
			return nil, ErrConfig
		}
		o.refs = append(o.refs, cmp.Or(opt.Ref, opt.ID))
		o.display[cmp.Or(opt.Ref, opt.ID)] = opt.Display
	}
	b.options = o
	return o, nil
}

// boot is the boot-override and boot-order capabilities over the system: the override takes the enablements and
// modes it lists, a next boot one of the boot options; the order a permutation of them, where the capture shows one.
type boot struct {
	system, computer   string
	override, ordered  bool
	live               bool      // the capture shows an override, boot options or an order
	captured           [2]string // the override's target and mode as captured
	names              bool      // the capture names a next boot
	noneAfterOnce      bool      // a spent override shows no target
	overrideAlone      bool      // the settings resource alone takes the override, and orderAlone the order
	orderAlone         bool
	opts               *bootOptions
	modes, enablements []string
}

// BootStart is the boot request that the system of src shows armed, which computer's machine starts with; none where it
// shows none.
func BootStart(src controller.Recorded, system, computer string) map[statekey.Key]string {
	var sys systemBody
	if !body(src, system, &sys) || sys.Boot.Target == "" {
		return nil
	}
	enabled, err := statekey.MachineWord(statekey.Region(computer, statekey.BootEnabled), sys.Boot.Enabled)
	if err != nil || enabled == statekey.Disabled {
		return nil
	}
	out := map[statekey.Key]string{statekey.Region(computer, statekey.BootEnabled): enabled,
		statekey.Region(computer, statekey.BootTarget): sys.Boot.Target}
	if sys.Boot.Mode != "" {
		out[statekey.Region(computer, statekey.BootMode)] = sys.Boot.Mode
	}
	var next string
	if json.Unmarshal(sys.Boot.BootNext, &next) == nil && next != "" {
		out[statekey.Region(computer, statekey.BootNext)] = next
	}
	return out
}

func buildBoot(s *Set, b *building, caps platform.Capabilities) error {
	sys, err := b.systemOf()
	if err != nil {
		return err
	}
	opts, err := b.optionsOf()
	if err != nil {
		return err
	}
	bt := &boot{system: b.ctx.System, computer: b.ctx.Computer, override: caps.BootOverride != nil,
		ordered: caps.BootOrder != nil && sys.Boot.BootOrder != nil, captured: [2]string{sys.Boot.Target, sys.Boot.Mode},
		opts: opts, modes: defaultModes, enablements: defaultEnablements, noneAfterOnce: true}
	bt.live = sys.Boot.Enabled != "" || opts.refs != nil || bt.ordered
	bt.names = namesNext(sys.Boot.BootNext)
	if o := caps.BootOverride; o != nil {
		bt.overrideAlone = o.LivePatch == "refuse"
		bt.modes, bt.enablements = cmpList(o.Modes, defaultModes), cmpList(o.Enablements, defaultEnablements)
		bt.noneAfterOnce = o.TargetAfterOnce != "keep"
	}
	// A target the system does not list would fail a client's write of what it reads.
	var listed []string
	if json.Unmarshal(sys.Boot.Allowed, &listed) == nil && listed != nil && !slices.Contains(listed, noTarget) {
		if caps.BootOverride != nil && caps.BootOverride.TargetAfterOnce == "none" {
			s.remarks = append(s.remarks, "states targetAfterOnce none, which its capture's allowable targets lack, so the "+
				"target stays")
		}
		bt.noneAfterOnce = false
	}
	for _, e := range bt.enablements {
		if _, err := statekey.MachineWord(bt.enabledKey(), e); err != nil {
			return ErrConfig
		}
	}
	s.bootTargetStays = !bt.noneAfterOnce
	s.parts = append(s.parts, bt)
	var override, order string
	if o := caps.BootOverride; o != nil && o.Settings != "" {
		if override, err = b.resolved(o.Settings); err != nil {
			return err
		}
		s.bootSettings = map[string]string{override: bt.system}
	}
	if o := caps.BootOrder; o != nil && o.Settings != "" {
		bt.orderAlone = o.LivePatch == "refuse"
		if order, err = b.resolved(o.Settings); err != nil {
			return err
		}
	}
	for _, at := range slices.Compact([]string{override, order}) {
		if at == "" {
			continue
		}
		o, err := buildBootSettings(b, bt, at, at == override, at == order)
		if err != nil {
			return err
		}
		s.parts = append(s.parts, o)
	}
	return nil
}

// namesNext says whether v, a captured BootNext, names one.
func namesNext(v json.RawMessage) bool {
	var next string
	return json.Unmarshal(v, &next) == nil && next != ""
}

func cmpList(given, otherwise []string) []string {
	if len(given) > 0 {
		return given
	}
	return otherwise
}

func (bt *boot) claims() []controller.Place {
	var out []controller.Place
	for _, p := range []string{enabledAt, targetAt, modeAt, nextAt, orderAt} {
		if bt.override || p == orderAt {
			out = append(out, controller.Place{Path: bt.system, Pointer: p})
		}
	}
	return out
}

func (bt *boot) properties(out map[controller.Place]controller.WriteRule) {
	if !bt.live {
		return
	}
	bound := func(alone bool, pointers ...string) {
		for _, p := range pointers {
			out[controller.Place{Path: bt.system, Pointer: p}] = controller.WriteRule{Class: controller.WriteBound,
				ReadOnly: alone}
		}
	}
	if bt.override {
		bound(bt.overrideAlone, bt.overridden()...)
	}
	if bt.ordered {
		bound(bt.orderAlone, orderAt)
	}
}

// overridden are the pointers that a write of the override may give.
func (bt *boot) overridden() []string {
	out := []string{enabledAt, targetAt, modeAt}
	if bt.opts.refs != nil || bt.ordered {
		out = append(out, nextAt)
	}
	return out
}

func (bt *boot) check(p controller.Property) controller.Verdict {
	switch p.Pointer {
	case enabledAt:
		return in(p.Value, bt.enablements)
	case modeAt:
		return in(p.Value, bt.modes)
	case nextAt:
		if string(p.Value) == "null" {
			return controller.Passed
		}
		return in(p.Value, bt.opts.refs)
	case orderAt:
		return bt.opts.order(p.Value)
	}
	return controller.Unjudged
}

// order judges a boot order: a permutation of the options.
func (o *bootOptions) order(v json.RawMessage) controller.Verdict {
	var order []string
	if json.Unmarshal(v, &order) != nil || v[0] != '[' {
		return controller.TypeError
	}
	if !permutation(order, o.refs) {
		return controller.NotInList
	}
	return controller.Passed
}

// permutation says whether order holds each of options once and nothing else.
func permutation(order, options []string) bool {
	return len(order) == len(options) && unique(order) && !slices.ContainsFunc(order, func(e string) bool {
		return !slices.Contains(options, e)
	})
}

// act is the act a write of the system's boot properties asks for: the order alone, or the request as the machine
// holds it with the write's values over it, bringing any order with it in the same act.
func (bt *boot) act(props []controller.Property, snap machine.Instant) machine.Act {
	enabled := cmp.Or(item(snap, bt.computer, statekey.BootEnabled), statekey.Disabled)
	target := bt.target(snap)
	mode := cmp.Or(item(snap, bt.computer, statekey.BootMode), bt.captured[1])
	next := bt.next(snap)
	var order []string
	for _, p := range props {
		var s string
		_ = json.Unmarshal(p.Value, &s)
		switch p.Pointer {
		case orderAt:
			_ = json.Unmarshal(p.Value, &order)
		case enabledAt:
			enabled, _ = statekey.MachineWord(bt.enabledKey(), s)
		case targetAt:
			target = s
		case modeAt:
			mode = s
		case nextAt:
			next = s
		}
	}
	if order != nil && len(props) == 1 {
		return machine.BootOrder{Computer: bt.computer, Entries: order}
	}
	return machine.Boot{Computer: bt.computer, Target: cmp.Or(target, bt.captured[0]), Mode: mode, Next: next,
		Continuous: enabled == statekey.Continuous, Disabled: enabled == statekey.Disabled, Order: order}
}

func (bt *boot) enabledKey() statekey.Key { return statekey.Region(bt.computer, statekey.BootEnabled) }

// spent says whether a boot took the last override there was. What a controller that a desync misleads still believes of its
// target and its next boot is then of none, but an enablement that it believes in stands.
func (bt *boot) spent(snap machine.Instant) bool {
	return item(snap, bt.computer, statekey.BootEnabled) == "" && item(snap, bt.computer, statekey.BootConsumed) != ""
}

// target is the override target as the system shows it: none once a boot took the override, unless the system keeps its
// target, else the request's, or the one the last boot consumed where the controller believes in a request that is gone.
func (bt *boot) target(snap machine.Instant) string {
	if bt.spent(snap) && bt.noneAfterOnce {
		return noTarget
	}
	return cmp.Or(item(snap, bt.computer, statekey.BootTarget), item(snap, bt.computer, statekey.BootConsumed))
}

func (bt *boot) next(snap machine.Instant) string {
	if bt.spent(snap) {
		return ""
	}
	return item(snap, bt.computer, statekey.BootNext)
}

func (bt *boot) shown(path string, snap machine.Instant) []controller.Property {
	if path != bt.system || !bt.live {
		return nil
	}
	var out []controller.Property
	if bt.override {
		out = bt.request(snap, bt.names)
	}
	if order := item(snap, bt.computer, statekey.BootEntries); order != "" {
		out = append(out, controller.Property{Pointer: orderAt, Value: json.RawMessage(order)})
	}
	return out
}

// request is the override as a resource shows it. names says that the resource's capture names a next boot.
func (bt *boot) request(snap machine.Instant, names bool) []controller.Property {
	var out []controller.Property
	show := func(pointer string, v json.RawMessage) {
		out = append(out, controller.Property{Pointer: pointer, Value: v})
	}
	show(enabledAt, quoted(statekey.Rendered(bt.enabledKey(), cmp.Or(item(snap, bt.computer, statekey.BootEnabled),
		statekey.Disabled))))
	if t := bt.target(snap); t != "" {
		show(targetAt, quoted(t))
	}
	if mode := item(snap, bt.computer, statekey.BootMode); mode != "" {
		show(modeAt, quoted(mode))
	}
	if next := bt.next(snap); next != "" {
		show(nextAt, quoted(next))
	} else if names && (item(snap, bt.computer, statekey.BootEnabled) != "" ||
		item(snap, bt.computer, statekey.BootConsumed) != "") {
		show(nextAt, json.RawMessage("null")) // as the one captured was of the override before the machine's own
	}
	return out
}

// bootSettings is a settings resource that takes writes of the system's override, its order or both. An override is the next
// boot's as it is on the system, and an order waits for the next POST, the system's own order as it was until then.
type bootSettings struct {
	path              string
	bt                *boot
	override, ordered bool                       // what it takes
	held              map[string]json.RawMessage // the Boot its capture shows, nil for none
	names, orders     bool                       // its capture names a next boot, and gives an order
	lists             bool                       // its capture gives the targets it takes
	targets           []string                   // the system's, nil where its capture gives none
}

func buildBootSettings(b *building, bt *boot, at string, override, ordered bool) (*bootSettings, error) {
	var held struct{ Boot map[string]json.RawMessage }
	res, _ := b.ctx.Source.Captured(at)
	if override && !bt.live || ordered && !bt.ordered || !body(b.ctx.Source, at, &held) ||
		allowed(res.Header) && !controller.Allows(res.Header, http.MethodPatch) {
		return nil, ErrConfig
	}
	o := &bootSettings{path: at, bt: bt, override: override, ordered: ordered, held: held.Boot}
	var order []string
	if v, ok := held.Boot[path.Base(orderAt)]; ok && json.Unmarshal(v, &order) != nil {
		return nil, ErrConfig
	}
	o.names, o.orders = namesNext(held.Boot[path.Base(nextAt)]), len(order) > 0
	_, o.lists = held.Boot[path.Base(targetAt)+"@Redfish.AllowableValues"]
	_ = json.Unmarshal(b.system.Boot.Allowed, &o.targets)
	return o, nil
}

func (o *bootSettings) pointers() []string {
	var out []string
	if o.override {
		out = o.bt.overridden()
	}
	if o.ordered {
		out = append(out, orderAt)
	}
	return out
}

func (o *bootSettings) claims() []controller.Place {
	var out []controller.Place
	for _, p := range o.pointers() {
		out = append(out, controller.Place{Path: o.path, Pointer: p})
	}
	return out
}

func (o *bootSettings) properties(out map[controller.Place]controller.WriteRule) {
	for _, pl := range o.claims() {
		out[pl] = controller.WriteRule{Class: controller.WriteBound}
	}
}

// check judges a target by what the resource lists, else by what the system does.
func (o *bootSettings) check(p controller.Property) controller.Verdict {
	switch {
	case p.Pointer != targetAt:
		return o.bt.check(p)
	case o.lists:
		return controller.Unjudged
	case o.targets != nil:
		return in(p.Value, o.targets)
	case p.Value[0] != '"':
		return controller.TypeError
	}
	return controller.Unjudged
}

func (o *bootSettings) act(props []controller.Property, snap machine.Instant) machine.Act {
	var override []controller.Property
	var acts []machine.Act
	for _, p := range props {
		if p.Pointer != orderAt {
			override = append(override, p)
			continue
		}
		var order []string
		_ = json.Unmarshal(p.Value, &order)
		b, _ := json.Marshal(order)
		acts = append(acts, machine.Stage{Computer: o.bt.computer, Settings: map[string]string{statekey.BootEntries: string(b)}})
	}
	if override != nil {
		acts = slices.Insert(acts, 0, o.bt.act(override, snap))
	}
	return machine.All(acts...)
}

// shown is what the capture shows of the override and the order, as they stand, or the order that waits. What it does not show
// is there while an override is armed, or an order waits.
func (o *bootSettings) shown(at string, snap machine.Instant) []controller.Property {
	if at != o.path {
		return nil
	}
	var out []controller.Property
	if o.override {
		enabled := item(snap, o.bt.computer, statekey.BootEnabled)
		armed := enabled != "" && enabled != statekey.Disabled
		for _, p := range o.bt.request(snap, o.names) {
			if _, holds := o.held[path.Base(p.Pointer)]; holds || armed {
				out = append(out, p)
			}
		}
	}
	if o.ordered {
		order := value(snap, statekey.Staged(o.bt.computer, statekey.BootEntries))
		if order == "" && o.orders {
			order = item(snap, o.bt.computer, statekey.BootEntries)
		}
		if order != "" {
			out = append(out, controller.Property{Pointer: orderAt, Value: json.RawMessage(order)})
		}
	}
	if o.held != nil || out == nil {
		return out
	}
	members := make([]string, len(out))
	for i, p := range out {
		members[i] = string(quoted(path.Base(p.Pointer))) + ":" + string(p.Value)
	}
	return []controller.Property{{Pointer: path.Dir(orderAt), Value: json.RawMessage("{" + strings.Join(members, ",") + "}")}}
}

// mirror is the mirrored-boot-order capability: a resource that holds the boot order and mode as a list of entries
// of its own, staged to the next POST, where the entries that name a boot option order the system's options.
type mirror struct {
	path, pointer, modePointer string
	showPointer, showMode      string
	setting                    string // the machine setting its entries are staged to and held in
	modes                      []string
	after                      string
	entries                    []string // as captured at the show pointer
	computer                   string
	opts                       *bootOptions
	order                      []string // the system's boot order as captured
}

func buildMirror(s *Set, b *building, caps platform.Capabilities) error {
	c := caps.MirroredBootOrder
	if c.ModePointer != "" && len(c.Modes) == 0 {
		return ErrConfig
	}
	sys, err := b.systemOf()
	if err != nil {
		return err
	}
	opts, err := b.optionsOf()
	if err != nil {
		return err
	}
	at, err := b.resolved(c.Resource)
	if err != nil {
		return err
	}
	m := &mirror{path: at, pointer: c.Pointer, modePointer: c.ModePointer, showPointer: cmp.Or(c.ShowPointer, c.Pointer),
		showMode: cmp.Or(c.ShowModePointer, c.ModePointer), setting: path.Base(at) + c.Pointer, modes: c.Modes,
		after: c.DeviceAfter, computer: b.ctx.Computer, opts: opts, order: sys.Boot.BootOrder}
	// A capture that holds no such resource, or no list of entries in it, has no order to mirror.
	res, ok := b.ctx.Source.Captured(at)
	var held map[string]json.RawMessage
	if !ok || res.Status/100 != 2 || len(res.Body) > maxBody || json.Unmarshal(res.Body, &held) != nil {
		return nil
	}
	if v, err := jsondoc.Locate(res.Body, m.showPointer); err == nil && json.Unmarshal(res.Body[v.Start:v.End],
		&m.entries) != nil {
		return nil
	}
	s.parts = append(s.parts, m)
	return nil
}

func (m *mirror) claims() []controller.Place {
	var out []controller.Place
	for _, p := range slices.Compact([]string{m.pointer, m.showPointer, m.modePointer, m.showMode}) {
		if p != "" && !slices.ContainsFunc(out, func(c controller.Place) bool { return c.Pointer == p }) {
			out = append(out, controller.Place{Path: m.path, Pointer: p})
		}
	}
	return out
}

func (m *mirror) properties(out map[controller.Place]controller.WriteRule) {
	for _, p := range []string{m.modePointer, m.pointer} {
		if p != "" {
			out[controller.Place{Path: m.path, Pointer: p}] = controller.WriteRule{Class: controller.WriteBound}
		}
	}
}

func (m *mirror) check(p controller.Property) controller.Verdict {
	switch p.Pointer {
	case m.modePointer:
		mode, ok := single(p.Value)
		if !ok {
			return controller.TypeError
		}
		return in(quoted(mode), m.modes)
	case m.pointer:
		var asked []string
		if json.Unmarshal(p.Value, &asked) != nil || p.Value[0] != '[' {
			return controller.TypeError
		}
		if len(asked) == 0 || !unique(asked) || slices.ContainsFunc(asked, func(e string) bool {
			return !slices.Contains(m.entries, e)
		}) {
			return controller.NotInList
		}
		return controller.Passed
	}
	return controller.Unjudged
}

// act stages the mode and the entries to the next POST: the entries asked for first, the rest after them as shown,
// and, where entries name boot options, the system's order with the options they name first, naming every option an
// entry does in the entries' order.
func (m *mirror) act(props []controller.Property, snap machine.Instant) machine.Act {
	settings := map[string]string{}
	for _, p := range props {
		switch p.Pointer {
		case m.modePointer:
			settings[statekey.BootMode], _ = single(p.Value)
		case m.pointer:
			var asked []string
			_ = json.Unmarshal(p.Value, &asked)
			fixed := joined(asked, m.shownOrder(snap))
			b, _ := json.Marshal(fixed)
			settings[m.setting] = string(b)
			if m.after == "" {
				continue
			}
			first := m.optionsNamed(asked)
			order := joined(first, m.orderNow(snap))
			// An order that lacks an option an entry names would not show the entries as asked.
			if len(first) > 0 {
				named := m.optionsNamed(fixed)
				order = joined(order, named)
				for i, k := 0, 0; i < len(order); i++ {
					if slices.Contains(named, order[i]) {
						order[i], k = named[k], k+1
					}
				}
			}
			if len(order) > 0 {
				b, _ = json.Marshal(order)
				settings[statekey.BootEntries] = string(b)
			}
		}
	}
	return machine.Stage{Computer: m.computer, Settings: settings}
}

// joined is list with those of more that it lacks after it, each once: a captured order may hold an option twice.
func joined(list, more []string) []string {
	out := append([]string{}, list...)
	for _, s := range more {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// optionsNamed are the boot options entries name, each once, in their order.
func (m *mirror) optionsNamed(entries []string) []string {
	var out []string
	for _, e := range entries {
		if o := m.optionOf(e); o != "" && !slices.Contains(out, o) {
			out = append(out, o)
		}
	}
	return out
}

// orderNow is the boot order the firmware reads now: the machine's, else the captured one.
func (m *mirror) orderNow(snap machine.Instant) []string {
	var order []string
	if json.Unmarshal([]byte(item(snap, m.computer, statekey.BootEntries)), &order) == nil && order != nil {
		return order
	}
	return m.order
}

// optionOf is the boot option an entry names by its device, "" for an entry that names none.
func (m *mirror) optionOf(entry string) string {
	if m.after == "" {
		return ""
	}
	_, device, ok := strings.Cut(entry, m.after)
	if !ok || device == "" {
		return ""
	}
	for _, o := range m.opts.refs {
		if strings.Contains(m.opts.display[o], device) {
			return o
		}
	}
	return ""
}

// held is the entries the firmware holds now.
func (m *mirror) held(snap machine.Instant) []string {
	var order []string
	if t := text(snap, statekey.Setting(m.computer, m.setting)); t != "" && json.Unmarshal([]byte(t), &order) == nil {
		return order
	}
	return m.entries
}

// shownOrder is the entries as they show the machine's boot order: those that name an option in the order of their
// options, each other in its place. Until the machine holds an order they are as held.
func (m *mirror) shownOrder(snap machine.Instant) []string {
	fixed := slices.Clone(m.held(snap))
	var order []string
	if json.Unmarshal([]byte(item(snap, m.computer, statekey.BootEntries)), &order) != nil {
		return fixed
	}
	var at []int
	var mapped []string
	for i, e := range fixed {
		if m.optionOf(e) != "" {
			at, mapped = append(at, i), append(mapped, e)
		}
	}
	slices.SortStableFunc(mapped, func(a, b string) int {
		return slices.Index(order, m.optionOf(a)) - slices.Index(order, m.optionOf(b))
	})
	for k, i := range at {
		fixed[i] = mapped[k]
	}
	return fixed
}

func (m *mirror) shown(path string, snap machine.Instant) []controller.Property {
	if path != m.path {
		return nil
	}
	var out []controller.Property
	if mode := item(snap, m.computer, statekey.BootMode); mode != "" && m.showMode != "" {
		out = append(out, controller.Property{Pointer: m.showMode, Value: quoted(mode)})
	}
	if order := m.shownOrder(snap); !slices.Equal(order, m.entries) {
		b, _ := json.Marshal(order)
		out = append(out, controller.Property{Pointer: m.showPointer, Value: b})
	}
	return out
}
