// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/platform/profile"
)

// Write is a write's body: each value it sets, in the order the body gives them.
type Write struct{ Props []Property }

// Property is one property a write sets: its JSON pointer and its value, raw, as the view's parse of the body gives it.
type Property = redfish.Set

// WriteClass is where an accepted write to a property lands.
type WriteClass int

const (
	// WriteEffect is an unbound property with a machine effect: its write is refused and recorded. It is the zero
	// class, so a property the family's data does not classify is one.
	WriteEffect WriteClass = iota
	// WriteStored is an unbound property of controller state, kept in the configuration store.
	WriteStored
	// WriteBound is a property the binding carries to the machine.
	WriteBound
	// WriteActed is controller state only an action of the family sets, kept in the configuration store; a write
	// of it is refused and recorded as one with a machine effect.
	WriteActed
)

// Place is one property of one resource: the resource's path and the property's JSON Pointer within its body.
type Place struct{ Path, Pointer string }

// WriteRule is what the family's data says of one property.
type WriteRule struct {
	Class    WriteClass
	ReadOnly bool
}

// Behaviour is a controller's code for what its data cannot say: how the bound properties of a write reach the
// machine, the values it shows from the machine, how it judges a bound value, and the actions it carries out.
type Behaviour interface {
	// Act is the machine act that applies props, the bound properties of one write to path, to the machine as snap
	// holds it; nil for none, which the controller refuses as a write the machine did not carry out.
	Act(path string, props []Property, snap machine.Instant) machine.Act
	// Shown is each value shown from snap in body, the resource captured at path, by its pointer.
	Shown(path string, body []byte, snap machine.Instant) []Property
	// Check judges p, a bound property a write sets at path; Unjudged leaves it to the captured checks.
	Check(path string, p Property, snap machine.Instant) Verdict
	// Action carries out the action advertised at path with the parameters props; Unjudged for one it does not.
	Action(path string, props []Property, snap machine.Instant) Acted
}

// FormActor is a Behaviour that states forms that are neither a POST of an action nor a PATCH of a resource.
type FormActor interface {
	// Form carries out the form of method at path with the parameters props; Unjudged for one it does not state.
	Form(method, path string, props []Property, snap machine.Instant) Acted
}

// Verdict is a family's judgement of a value or an action.
type Verdict int

const (
	// Unjudged leaves a value to the captured checks, and an action to the family's unsupported answer.
	Unjudged Verdict = iota
	// Passed accepts it.
	Passed
	// NotInList refuses a value outside the values the family takes.
	NotInList
	// TypeError refuses a value of a type the property does not take.
	TypeError
	// FormatError refuses a value of the right type that the family cannot read.
	FormatError
	// Malformed refuses an action whose parameters are not the action's.
	Malformed
)

// Acted is what a family makes of an action: its verdict, the parameter a refusal names, the machine act an
// accepted one carries out, nil for none, the values it keeps in the configuration store, and the body an accepted
// one answers with where the action's schema gives it a result, nil for the family's done form.
type Acted struct {
	Verdict  Verdict
	Property string
	Act      machine.Act
	Keep     []Kept
	Body     []byte
	// Serve is the certificate and key the controller's service presents from then on; nil changes nothing.
	Serve *Served
	// Secret marks the property a refusal names as one whose value it must not quote.
	Secret bool
}

// Writes are what a controller judges writes by, and where it lands the ones it accepts.
type Writes struct {
	Properties map[Place]WriteRule // the family's data on each property it names
	Settings   map[string]string   // the settings object that takes the writes of a live resource, by its path
	Systems    map[string]string   // the computer a system resource stands for, by the resource's path
	Behaviour  Behaviour           // the controller's behaviour code; nil for none, which carries no write to the machine
	Resets     Behaviour           // carries out a system's reset; nil refuses one as unsupported
	Forms      profile.Writes      // the family's answers
	// Update is what takes a firmware image pushed to the update service; nil refuses every upload as unsupported.
	Update *Update
	// Certificate is the place that reads back the certificate the service presents, which a snapshot keeps with its
	// key; zero for none.
	Certificate Place
	// Manager is the controller's own manager resource, whose reset action restarts it; "" for none.
	Manager string
	// KeepSessions leaves an account's sessions in place when its password changes; without it a change ends them,
	// as deleting the account does.
	KeepSessions bool
	// ResetKeepsSessions leaves the sessions in place across a reset of the controller, by its manager's action, the
	// operator's or IPMI's; without it a reset ends them, as every other reboot does with it too.
	ResetKeepsSessions bool
	// BootTargetStays leaves the target of a boot override that a factory default takes away, as a boot that takes a one-time
	// one does on such a system; without it the target is then None.
	BootTargetStays bool
	// Claimed are the places that the behaviour code shows or takes the writes of, where nothing else may show a value.
	Claimed []Place
	// Logs are the logs the controller grows, and Events the event service that sends what they append; nil for none.
	Logs   []EventLog
	Events *Events
}

// ErrWrites is a write path missing a form a write the controller answers needs.
var ErrWrites = errors.New("controller: writes need every form, each one a controller answers")

// complete says whether w has every form in a Base message that its arguments fill or empty, with a status, and an update
// service that can run.
func (w *Writes) complete() bool {
	if w.Update != nil && !w.Update.valid() {
		return false
	}
	for _, f := range w.Forms.Forms() {
		unset := f.Optional && f.Refusal == (profile.Refusal{})
		if !unset && !answerable(f.Refusal) {
			return false
		}
		if m := f.Refusal.Message; !fills(m, f.Args) && m != unfilled {
			return false
		}
	}
	return true
}

// unfilled is the one message served with a place left open: how long a controller will be is not known.
const unfilled = "ServiceTemporarilyUnavailable"

// answerable says whether a controller can give r: a status, and a Base message or an empty body.
func answerable(r profile.Refusal) bool {
	_, known := messages[r.Message]
	return r.Status >= 100 && r.Status <= 599 && (r.Form == profile.Empty || r.Form == profile.Redfish && known)
}

// WithWrites has the controller judge writes and land those it accepts: a modelled controller.
func WithWrites(w Writes) Option { return func(s *settings) { s.writes = &w } }

// WithReports has the controller hold r, the metric report entries it refreshes, in its snapshot.
func WithReports(r *Reports) Option { return func(s *settings) { s.reports = r } }

// Unmodelled is one write the model cannot carry out, refused and listed in the run's validity: its method,
// path and property, the last empty for an upload, and how often it came.
type Unmodelled struct {
	Method, Path, Property string
	Count                  int
}

// Unmodelled lists the writes refused as unmodelled, in the order each first came.
func (s *Sim) Unmodelled() []Unmodelled {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	return slices.Clone(s.unmod)
}

// Storable is how many places the controller's write rules let it keep in its configuration store: none for a
// controller that judges no writes.
func (s *Sim) Storable() int {
	if s.writeRules == nil {
		return 0
	}
	places := slices.Collect(maps.Keys(s.writeRules.Properties))
	for pl := range ranges {
		if _, ok := s.writeRules.Properties[pl]; !ok {
			places = append(places, pl)
		}
	}
	n := 0
	for _, pl := range places {
		if r := s.rule(pl, s.setting(pl)); (r.Class == WriteStored || r.Class == WriteActed) && !r.ReadOnly {
			n++
		}
	}
	return n
}

// Unlisted is how many unmodelled writes the list had no room for.
func (s *Sim) Unlisted() int {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	return s.unlisted
}

// operate takes the write turn for an operator's call, so that the call lands between whole writes, and gives what
// hands it back.
func (s *Sim) operate() func() {
	s.writer.take(context.Background(), waits)
	return s.writer.give
}

const (
	maxUnmodelled = 1024
	maxArg        = 256
	maxPerRequest = 64
)

// setProps is what w sets: every property of its body but the annotations, of the resource or of a property, which
// describe one and are never one of its properties.
func setProps(w *Write) []Property {
	if w == nil {
		return nil
	}
	var out []Property
	for _, p := range w.Props {
		if !annotated(p.Pointer) {
			out = append(out, p)
		}
	}
	return out
}

// parameters are the parameters of an action request: its properties, a parameter that links a resource among them
// by the @odata.id it names, and no other annotation.
func parameters(w *Write) []Property {
	if w == nil {
		return nil
	}
	var out []Property
	for _, p := range w.Props {
		link, isLink := strings.CutSuffix(p.Pointer, "/@odata.id")
		if !annotated(p.Pointer) || isLink && link != "" && !annotated(link) {
			out = append(out, p)
		}
	}
	return out
}

func annotated(pointer string) bool {
	return strings.Contains(pointer, "@odata.") || strings.Contains(pointer, "@Redfish.")
}

// identifyOnly says whether r is a PATCH of the identify indicator alone, of a resource of the controller's own, or of the
// place alone that IPMI's Chassis Identify shows at.
func (s *Sim) identifyOnly(r *Request) bool {
	props := setProps(r.Write)
	if r.Method != http.MethodPatch || len(props) == 0 || s.relayOf(r.Path) != nil {
		return false
	}
	for _, p := range props {
		if !s.identifying(Place{r.Path, p.Pointer}) {
			return false
		}
	}
	return true
}

// identifying says whether at is a place of the controller's own that shows the identify state, which a lockdown lets be set.
func (s *Sim) identifying(at Place) bool {
	return at.Pointer == "/LocationIndicatorActive" || at == s.chassis.Identify
}

// gate answers a write the controller refuses before it is routed: while it boots, in lockdown, and unread.
func (s *Sim) gate(r *Request, snap machine.Instant) (Answer, bool) {
	if s.writeRules == nil {
		if r.Unread {
			if s.table != nil {
				return s.form(s.table.rules.Malformed, r.Path, snap.Now()), true
			}
			return Answer{Status: http.StatusBadRequest}, true
		}
		return Answer{}, false
	}
	if !writes[r.Method] && !r.Unread {
		return Answer{}, false
	}
	now := snap.Now()
	f := s.writeRules.Forms
	s.wmu.Lock()
	locked := s.locked
	s.wmu.Unlock()
	_, isReset := s.resetTarget(r)
	if locked && !isReset && !s.identifyOnly(r) {
		return s.reply(f.Lockdown.V, now, ""), true
	}
	if r.Unread {
		if r.Method == http.MethodPost && s.updates != nil && (s.isPush(r.Path) || s.isFormURI(r.Path)) {
			return s.image(context.Background(), r, snap), true
		}
		if r.Method == http.MethodPost && s.fetches(r.Path) {
			return s.simple(context.Background(), r, snap), true
		}
		if r.Method == http.MethodPost && s.upload(r.Path) {
			s.record(r.Method, r.Path, "")
			return s.reply(f.Unsupported.V, now, "", action(r.Path)), true
		}
		return s.reply(f.Malformed.V, now, ""), true
	}
	return Answer{}, false
}

// write judges one PATCH or POST and lands it, or refuses it whole. The gates run in order, each over the whole
// body: the resource's Allow, the body's form, read-only properties, the values, then unclassified properties, each
// of which a refusal from the read-only gate on records. It reports false, with no answer, where the write is not one it
// takes, which the capture then answers.
func (s *Sim) write(r *Request, snap machine.Instant) (Answer, bool) {
	now := snap.Now()
	f := s.writeRules.Forms
	sys, isReset := s.resetTarget(r)
	if a, ok := s.subscriptions(r, now); ok {
		return a, true
	}
	if a, ok := s.stated(r, snap); ok {
		return a, true
	}
	switch {
	case r.Method == http.MethodPost && s.upload(r.Path):
		s.record(r.Method, r.Path, "")
		return s.reply(f.Unsupported.V, now, "", action(r.Path)), true
	case isReset:
		return s.reset(r, sys, snap), true
	case r.Method == http.MethodPost && s.writeRules.Manager != "" && r.Path == s.writeRules.Manager+"/Actions/Manager.Reset":
		return s.managerReset(r, now), true
	case r.Method == http.MethodPost && s.acts(r.Path):
		if !s.advertised(r.Path) {
			return s.reply(f.Unsupported.V, now, "", action(r.Path)), true
		}
		if a, cleared := s.clearsLog(r, now); cleared {
			return a, true
		}
		if a, acted := s.act(r, snap); acted {
			return a, true
		}
		s.record(r.Method, r.Path, "")
		return s.reply(f.Unsupported.V, now, "", action(r.Path)), true
	case s.acts(r.Path) && !s.advertised(r.Path):
		a := s.notFound(r.Path)
		a.Header = s.dated(a.Header, now)
		return a, true
	case r.Method != http.MethodPatch:
		if res, ok := s.src.Captured(r.Path); ok && res.Status/100 == 2 {
			s.record(r.Method, r.Path, "")
		}
		return Answer{}, false
	}
	target := r.Path
	if st, ok := s.writeRules.Settings[r.Path]; ok {
		target = st
	}
	res, ok := s.src.Captured(target)
	if !ok {
		return Answer{}, false
	}
	if !Allows(res.Header, r.Method) {
		a := s.notAllowed(r.Method, res)
		a.Header = s.dated(a.Header, now)
		return a, true
	}
	if tags, n := joined(r.Header, "If-Match"); n > 0 && f.Precondition.V != (profile.Refusal{}) &&
		!s.current(r.Path, tags, snap) {
		return s.reply(f.Precondition.V, now, ""), true
	}
	props := setProps(r.Write)
	if !wellFormed(props) {
		return s.reply(f.Malformed.V, now, ""), true
	}
	if bad := s.patch(target, res, props, snap); bad != nil {
		s.record(r.Method, r.Path, bad.unclassified...)
		return s.reply(bad.form, now, bad.prop, bad.args...), true
	}
	return s.reply(f.Done.V, now, ""), true
}

// denied is the refusal of a write: the family's form, the property that it names and what it says of that, and the properties
// that the family classes in no way that takes a write, which are recorded. machine marks a refusal by the state that the
// machine or the controller's clock is in, whatever was written.
type denied struct {
	form         profile.Refusal
	prop         string
	args         []string
	unclassified []string
	machine      bool
}

// patch judges props as a PATCH of the resource at target, captured as res, and lands them, or gives the refusal of them all.
// It holds the writer turn. An object without a member asks for nothing, so that a PATCH of no more is done and changes nothing.
func (s *Sim) patch(target string, res Resource, body []Property, snap machine.Instant) *denied {
	f := s.writeRules.Forms
	props, held := asked(res.Body, body)
	rules := make([]WriteRule, len(props))
	settings := make([]bool, len(props))
	var unclassified []string
	schema := schemaOf(res.Body)
	for i, p := range props {
		settings[i] = s.settingAt(Place{target, p.Pointer}, held[i].isValue)
		rules[i] = s.rule(Place{target, p.Pointer}, settings[i])
		rules[i].ReadOnly = rules[i].ReadOnly || schemaReadOnly(schema, p.Pointer)
		if (rules[i].Class == WriteEffect || rules[i].Class == WriteActed) && !rules[i].ReadOnly {
			unclassified = append(unclassified, name(p))
		}
	}
	refuse := func(form profile.Refusal, prop string, args ...string) *denied {
		return &denied{form: form, prop: prop, args: args, unclassified: unclassified}
	}
	for i, p := range props {
		if rules[i].ReadOnly {
			return refuse(f.NotWritable.V, name(p), name(p))
		}
	}
	// A resource holding state only an action sets, such as a certificate, may be sent what that action takes, a
	// private key among it: no refusal of a write to it quotes a value.
	secret := slices.ContainsFunc(slices.Collect(maps.Keys(s.writeRules.Properties)), func(pl Place) bool {
		return pl.Path == target && s.writeRules.Properties[pl].Class == WriteActed
	})
	for i, p := range props {
		bad := s.writeRefusal(Place{target, p.Pointer}, p, held[i], rules[i].Class, settings[i], snap)
		arg := argOf(p.Value)
		if settings[i] || secret {
			arg = ""
		}
		if bad != nil {
			return refuse(*bad, name(p), arg, name(p))
		}
	}
	set := make([]Kept, len(props))
	for i, p := range props {
		set[i] = Kept{Place: Place{target, p.Pointer}, Value: p.Value}
	}
	if bad := s.clash(set, lookup(s.storeNow())); bad != "" {
		return refuse(f.NotInList.V, bad, "", bad)
	}
	if len(unclassified) > 0 {
		return refuse(f.NotWritable.V, unclassified[0], unclassified[0])
	}
	if i := slices.IndexFunc(set, func(k Kept) bool { return s.shows.owns(k.Place) }); i >= 0 && s.ntpOn(s.storeNow(), snap) {
		return &denied{form: clockSynchronised, prop: name(props[i]),
			args: []string{name(props[i]), name(Property{Pointer: s.ntpAt.Pointer})}, machine: true}
	}
	var bound, stored []Property
	for i, p := range props {
		if JSONKind(p.Value) == '{' {
			continue // one the capture has no object for, which has no member to write
		}
		switch rules[i].Class {
		case WriteBound:
			bound = append(bound, p)
		case WriteStored:
			stored = append(stored, p)
		}
	}
	if len(bound) > 0 && !s.enactProps(target, bound, snap, false) {
		return &denied{form: f.Machine.V, machine: true}
	}
	ks := make([]Kept, len(stored))
	for i, p := range stored {
		ks[i] = Kept{Place: Place{target, p.Pointer}, Value: p.Value}
	}
	s.keep(ks)
	return nil
}

// writeRefusal is the family's refusal of p, a write at pl of class: what its code says of a bound property, and else what
// the capture holds for it, c, does; nil where it passes.
func (s *Sim) writeRefusal(pl Place, p Property, c onCapture, class WriteClass, setting bool,
	snap machine.Instant) *profile.Refusal {
	if s.writeRules.Behaviour != nil && class == WriteBound {
		if v := s.writeRules.Behaviour.Check(pl.Path, p, snap); v != Unjudged {
			return s.verdict(v)
		}
	}
	return s.weighed(pl, p, c, setting)
}

// verdict is the family's answer to a value or an action its code refuses; nil for one it passes or leaves.
func (s *Sim) verdict(v Verdict) *profile.Refusal {
	f := s.writeRules.Forms
	switch v {
	case NotInList:
		return &f.NotInList.V
	case TypeError:
		return &f.TypeError.V
	case FormatError:
		return &f.Format.V
	case Malformed:
		return &f.Malformed.V
	}
	return nil
}

// act carries out an advertised action by the family's code, and says whether the code took it: the machine act it
// gives, then the values it keeps, or the family's refusal.
func (s *Sim) act(r *Request, snap machine.Instant) (Answer, bool) {
	return s.actBy(s.writeRules.Behaviour, r, snap)
}

// actBy is act by fam's code; nil takes nothing.
func (s *Sim) actBy(fam Behaviour, r *Request, snap machine.Instant) (Answer, bool) {
	if fam == nil {
		return Answer{}, false
	}
	now := snap.Now()
	props := parameters(r.Write)
	if r.Write == nil && len(bytes.TrimSpace(r.Body)) > 0 || len(props) > 0 && !wellFormed(props) {
		return s.reply(s.writeRules.Forms.Malformed.V, now, ""), true
	}
	acted := fam.Action(r.Path, props, snap)
	if acted.Verdict == Unjudged {
		return Answer{}, false
	}
	return s.carryOut(acted, props, now), true
}

// stated carries out a form the family's code states that is neither a POST of an action nor a PATCH of a resource, and
// says whether the code took it; one it does not state, or with a body it cannot read, is left as where none is stated.
func (s *Sim) stated(r *Request, snap machine.Instant) (Answer, bool) {
	fa, ok := s.writeRules.Behaviour.(FormActor)
	action := strings.Contains(r.Path, "/Actions/")
	props := setProps(r.Write)
	if !ok || (r.Method != http.MethodPatch || !action) && (r.Method != http.MethodPost || action) || !wellFormed(props) {
		return Answer{}, false
	}
	// An action its owner does not list is not found by either method.
	if action && s.acts(r.Path) && !s.advertised(r.Path) {
		return Answer{}, false
	}
	acted := fa.Form(r.Method, r.Path, props, snap)
	if acted.Verdict == Unjudged {
		return Answer{}, false
	}
	return s.carryOut(acted, props, snap.Now()), true
}

// carryOut is the answer to a write the family's code judged as acted, with props: its refusal, or its act carried out
// and its values kept.
func (s *Sim) carryOut(acted Acted, props []Property, now time.Time) Answer {
	if bad := s.verdict(acted.Verdict); bad != nil {
		if acted.Property == "" {
			return s.reply(*bad, now, "")
		}
		arg := ""
		if i := slices.IndexFunc(props, func(p Property) bool { return p.Pointer == "/"+acted.Property }); i >= 0 &&
			!acted.Secret {
			arg = argOf(props[i].Value)
		}
		return s.reply(*bad, now, acted.Property, arg, acted.Property)
	}
	if acted.Act != nil && !s.actOn(acted.Act) {
		return s.reply(s.writeRules.Forms.Machine.V, now, "")
	}
	s.land(acted.Keep, acted.Serve)
	if acted.Body != nil {
		return Answer{Status: http.StatusOK, Header: s.dated(typed(s.src.Head(), profile.Redfish), now), Body: acted.Body}
	}
	return s.reply(s.writeRules.Forms.Done.V, now, "")
}

func wellFormed(props []Property) bool {
	if len(props) == 0 {
		return false
	}
	seen := map[string]bool{}
	for _, p := range props {
		if !strings.HasPrefix(p.Pointer, "/") || seen[p.Pointer] || len(p.Value) == 0 || !json.Valid(p.Value) {
			return false
		}
		seen[p.Pointer] = true
	}
	return true
}

// clockSynchronised is the refusal of a write of the clock while NTP is on.
var clockSynchronised = profile.Refusal{Status: http.StatusBadRequest, Form: profile.Redfish, Message: "PropertyValueConflict"}

func name(p Property) string { return strings.TrimPrefix(p.Pointer, "/") }

func argOf(v json.RawMessage) string {
	text := string(v)
	var str string
	if len(v) > 0 && v[0] == '"' && json.Unmarshal(v, &str) == nil {
		text = str
	}
	return capped(text)
}

// capped is text cut to what a refusal echoes, never inside a character.
func capped(text string) string {
	if len(text) > maxArg {
		text = text[:maxArg]
		for !utf8.ValidString(text) {
			text = text[:len(text)-1]
		}
	}
	return text
}

// action is the action path names, for a refusal to name: what follows "/Actions/", an OEM action's without its
// "Oem/", or the path's last segment, which an upload is sent to.
func action(path string) string {
	if _, a, ok := strings.Cut(path, "/Actions/"); ok {
		return strings.TrimPrefix(a, "Oem/")
	}
	return path[strings.LastIndexByte(path, '/')+1:]
}

// onCapture is what the captured body holds for one property a write sets: its value and its allowable values.
type onCapture struct {
	value, allowed     json.RawMessage
	isValue, isAllowed bool
}

// capturedFor is what body holds for each of props, read in one pass however many there are. A body the reader
// refuses holds nothing.
func capturedFor(body []byte, props []Property) []onCapture {
	as := make([]redfish.Address, 0, 2*len(props))
	for _, p := range props {
		as = append(as, redfish.Address{Pointer: p.Pointer}, redfish.Address{Pointer: p.Pointer + "@Redfish.AllowableValues"})
	}
	out := make([]onCapture, len(props))
	spans, found, err := redfish.LocateAll(body, as)
	if err != nil {
		return out
	}
	for i := range props {
		if v, a := 2*i, 2*i+1; found[v] || found[a] {
			out[i] = onCapture{value: body[spans[v].Start:spans[v].End], allowed: body[spans[a].Start:spans[a].End],
				isValue: found[v], isAllowed: found[a]}
		}
	}
	return out
}

// asked is props but for each object without a member where body has an object, which it leaves as it is, with what body holds
// for each.
func asked(body []byte, props []Property) (out []Property, held []onCapture) {
	for i, c := range capturedFor(body, props) {
		if JSONKind(props[i].Value) != '{' || JSONKind(c.value) != '{' {
			out, held = append(out, props[i]), append(held, c)
		}
	}
	return out, held
}

// captureRefusal is the family's refusal of p against what the capture holds for it, or nil if p passes the value checks.
func (s *Sim) captureRefusal(p Property, c onCapture) *profile.Refusal {
	return s.verdict(c.takes(p.Value))
}

// takes judges v by what the capture holds for a property: Unjudged for a value that the property could hold.
func (c onCapture) takes(v json.RawMessage) Verdict {
	if len(v) > maxValue {
		return FormatError
	}
	if c.isValue && JSONKind(c.value) != 'n' && JSONKind(c.value) != JSONKind(v) {
		return TypeError
	}
	if c.isAllowed {
		var vals []string
		var text string
		if json.Unmarshal(c.allowed, &vals) != nil || json.Unmarshal(v, &text) != nil || !slices.Contains(vals, text) {
			return NotInList
		}
	}
	return Unjudged
}

// JSONKind is the kind of the value v holds: 'b' for a boolean, '0' for a number, else its first byte, and 0 for none.
func JSONKind(v json.RawMessage) byte {
	v = json.RawMessage(strings.TrimSpace(string(v)))
	if len(v) == 0 {
		return 0
	}
	switch c := v[0]; {
	case c == 't' || c == 'f':
		return 'b'
	case c == '-' || (c >= '0' && c <= '9'):
		return '0'
	default:
		return c
	}
}

// Allows says whether the Allow of the headers h lists method; headers with no Allow list none.
func Allows(h []wire.Header, method string) bool {
	for _, x := range h {
		if strings.EqualFold(x.Name, "Allow") {
			for m := range strings.SplitSeq(x.Value, ",") {
				if strings.TrimSpace(m) == method {
					return true
				}
			}
		}
	}
	return false
}

// advertised says whether the resource owning the action at path advertises it at path.
func (s *Sim) advertised(path string) bool {
	owner, act, _ := strings.Cut(path, "/Actions/")
	tokens := []string{"Actions"}
	if oem, ok := strings.CutPrefix(act, "Oem/"); ok {
		tokens, act = append(tokens, "Oem"), oem
	}
	res, _ := s.src.Captured(owner)
	span, err := redfish.Locate(res.Body, redfish.Pointer(append(tokens, "#"+act, "target")...))
	var target string
	return err == nil && json.Unmarshal(res.Body[span.Start:span.End], &target) == nil && target == path
}

// record lists the writes one request made that the model cannot carry out: its method and path, with each of
// props. A request adds at most maxPerRequest entries, the list at most maxUnmodelled; what finds no room is
// counted unlisted.
func (s *Sim) record(method, path string, props ...string) {
	path = capped(path)
	s.wmu.Lock()
	defer s.wmu.Unlock()
	added := 0
	for _, prop := range props {
		prop = capped(prop)
		i := slices.IndexFunc(s.unmod, func(u Unmodelled) bool {
			return u.Method == method && u.Path == path && u.Property == prop
		})
		switch {
		case i >= 0:
			s.unmod[i].Count++
		case len(s.unmod) < maxUnmodelled && added < maxPerRequest:
			s.unmod = append(s.unmod, Unmodelled{Method: method, Path: path, Property: prop, Count: 1})
			added++
		default:
			s.unlisted++
		}
	}
}

func (s *Sim) upload(path string) bool {
	return path != "" && (path == s.uploads.push || path == s.uploads.form || path == s.uploads.simple)
}

// updateService is where a capture holds the update service.
const updateService = "/redfish/v1/UpdateService"

// uploadURIs are the upload targets the update service names: its push URI, its multipart push URI and its SimpleUpdate
// action.
type uploadURIs struct{ push, form, simple string }

func uploadsOf(src Recorded) uploadURIs {
	res, ok := src.Captured(updateService)
	var u struct {
		Push    string `json:"HttpPushUri"`
		Multi   string `json:"MultipartHttpPushUri"`
		Actions struct {
			Simple struct {
				Target string `json:"target"`
			} `json:"#UpdateService.SimpleUpdate"`
		} `json:"Actions"`
	}
	if !ok || strictly(res.Body, &u) != nil {
		return uploadURIs{}
	}
	return uploadURIs{u.Push, u.Multi, u.Actions.Simple.Target}
}

// current says whether tags, an If-Match's list, names the tag of the resource at path as a read of it as of snap
// would be given it. A resource served with no tag is never stale. Weak and strong forms of one tag match.
func (s *Sim) current(path, tags string, snap machine.Instant) bool {
	res, ok := s.src.Captured(path)
	if !ok {
		return true
	}
	res, _, _, _ = s.asServed(path, res, snap)
	tag, _ := header(res.Header, "ETag")
	if tag == "" {
		return true
	}
	for t := range strings.SplitSeq(tags, ",") {
		if t = strings.TrimSpace(t); t == "*" || strings.TrimPrefix(t, "W/") == strings.TrimPrefix(tag, "W/") {
			return true
		}
	}
	return false
}

// reply is the family's answer ref, for property prop where it names one, each echo cut to what a refusal holds.
func (s *Sim) reply(ref profile.Refusal, now time.Time, prop string, args ...string) Answer {
	prop = capped(prop)
	echoed := make([]string, len(args))
	for i, a := range args {
		echoed[i] = capped(a)
	}
	a := Answer{Status: ref.Status, Header: s.dated(s.errorHead(), now)}
	switch {
	case ref.Form == profile.Empty:
		a.Header = s.dated(typed(s.src.Head(), profile.Empty), now)
	case prop != "" && s.writeRules.Forms.Annotated.V:
		var d struct {
			Error map[string]json.RawMessage `json:"error"`
		}
		_ = json.Unmarshal(errorBody(s.errs, ref.Message, echoed...), &d)
		a.Body, _ = json.Marshal(map[string]json.RawMessage{prop + "@Message.ExtendedInfo": d.Error["@Message.ExtendedInfo"]})
	default:
		a.Body = errorBody(s.errs, ref.Message, echoed...)
	}
	return a
}

const ws = " \t\r\n"

// maxValue is the most bytes of one value a write may set.
const maxValue = 4 << 10

// lands says whether a value stored at pointer is served in body: in place of the one there, or as a new member of
// the object that would hold it.
func lands(body []byte, pointer string) bool {
	at, found, err := redfish.LocateAll(body, []redfish.Address{{Pointer: pointer}, {Pointer: parentOf(pointer)}})
	switch {
	case err != nil:
		return false
	case found[0]:
		return true
	case parentOf(pointer) == "":
		return bytes.HasPrefix(bytes.TrimLeft(body, ws), []byte("{"))
	}
	return found[1] && body[at[1].Start] == '{'
}

// parentOf is the pointer to the object holding the value pointer names.
func parentOf(pointer string) string { return pointer[:strings.LastIndexByte(pointer, '/')] }

// keptAt is what the controller holds for path as of now, the store's values and the identify state, and the chassis as it was
// in the same hold.
func (s *Sim) keptAt(path string, now time.Time) ([]Kept, chassis) {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	return s.chassis.over(path, heldAt(s.store, path), now), s.chassis
}

// heldAt is what store holds for path.
func heldAt(store []Kept, path string) []Kept {
	var ks []Kept
	for _, k := range store {
		if k.Path == path {
			ks = append(ks, k)
		}
	}
	return ks
}

// stored is body, captured at path, with ks, what the controller holds for path, and then what the family shows from snap
// spliced into their places, and whether that changed it.
func (s *Sim) stored(path string, body []byte, ks []Kept, pinned []string, snap machine.Instant) ([]byte, bool) {
	out, changed := spliced(body, ks, pinned)
	if s.writeRules == nil || s.writeRules.Behaviour == nil {
		return out, changed
	}
	var shown []Kept
	for _, p := range s.writeRules.Behaviour.Shown(path, body, s.storeOf(path, snap, false)) {
		shown = append(shown, Kept{Place: Place{path, p.Pointer}, Value: p.Value})
	}
	out, more := spliced(out, shown, pinned)
	return out, changed || more
}

// spliced is body with each of ks spliced into its place, a place the body lacks added to its object, and whether
// that changed it. A place at or above or below a pinned pointer is the pin's. Nothing else in body changes.
func spliced(body []byte, ks []Kept, pinned []string) ([]byte, bool) {
	var mine []Kept
	for _, k := range ks {
		meets := func(p string) bool { return under(k.Pointer, p) || under(p, k.Pointer) }
		if !slices.ContainsFunc(pinned, meets) {
			mine = append(mine, k)
		}
	}
	if len(mine) == 0 {
		return body, false
	}
	at := make([]redfish.Address, len(mine))
	in := make([]redfish.Address, len(mine))
	for i, k := range mine {
		at[i], in[i] = redfish.Address{Pointer: k.Pointer}, redfish.Address{Pointer: parentOf(k.Pointer)}
	}
	spans, found, err := redfish.LocateAll(body, at)
	if err != nil {
		return body, false
	}
	var objs []redfish.Span
	var held []bool
	if slices.Contains(found, false) {
		if objs, held, err = redfish.LocateAll(body, in); err != nil {
			return body, false
		}
	}
	type cut struct {
		at   redfish.Span
		text []byte
	}
	var cuts []cut
	adds := map[int]int{} // the cut adding members to the object that ends at each offset
	for i, k := range mine {
		if found[i] {
			cuts = append(cuts, cut{spans[i], k.Value})
			continue
		}
		obj := redfish.Span{Start: len(body) - len(bytes.TrimLeft(body, ws)), End: len(bytes.TrimRight(body, ws))}
		if parentOf(k.Pointer) != "" {
			if !held[i] {
				continue
			}
			obj = objs[i]
		}
		tokens, ok := redfish.Tokens(k.Pointer)
		if !ok || len(tokens) == 0 || body[obj.Start] != '{' {
			continue
		}
		key, err := jsontext.AppendQuote(nil, tokens[len(tokens)-1])
		if err != nil {
			continue
		}
		member := slices.Concat(key, []byte(":"), k.Value)
		end := obj.End - 1
		if c, ok := adds[end]; ok {
			cuts[c].text = slices.Concat(cuts[c].text, []byte(","), member)
			continue
		}
		if len(bytes.TrimSpace(body[obj.Start+1:end])) > 0 {
			member = slices.Concat([]byte(","), member)
		}
		adds[end] = len(cuts)
		cuts = append(cuts, cut{redfish.Span{Start: end, End: end}, member})
	}
	slices.SortStableFunc(cuts, func(a, b cut) int { return a.at.Start - b.at.Start })
	out := make([]byte, 0, len(body))
	from := 0
	for _, c := range cuts {
		if c.at.Start < from {
			continue
		}
		out = append(append(out, body[from:c.at.Start]...), c.text...)
		from = c.at.End
	}
	out = append(out, body[from:]...)
	return out, !bytes.Equal(out, body)
}
