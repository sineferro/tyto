// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller/update"
	"github.com/sineferro/tyto/machine"
)

// operate takes the write turn for an operator's call, so that the call lands between whole writes, and gives what
// hands it back.
func (s *Sim) operate() func() {
	s.writer.take(context.Background(), waits)
	return s.writer.give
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
	return at.Pointer == "/LocationIndicatorActive" || at == s.ipmi.chassis.Identify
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
	_, isReset := s.resetTarget(r)
	if s.lockedDown() && !isReset && !s.identifyOnly(r) {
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
	if a, ok := s.certificates(r, now); ok {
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
		return s.missing(r.Path, now), true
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
	typ := odataType(res.Body)
	for i, p := range props {
		settings[i] = s.settingAt(Place{target, p.Pointer}, held[i].isValue)
		rules[i] = s.rule(Place{target, p.Pointer}, settings[i], typ)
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
	set := make([]StoredValue, len(props))
	for i, p := range props {
		set[i] = StoredValue{Place: Place{target, p.Pointer}, Value: p.Value}
	}
	if bad := s.clash(set, lookup(s.storeNow())); bad != "" {
		return refuse(f.NotInList.V, bad, "", bad)
	}
	if len(unclassified) > 0 {
		return refuse(f.NotWritable.V, unclassified[0], unclassified[0])
	}
	if i := slices.IndexFunc(set, func(k StoredValue) bool { return s.shows.owns(k.Place) }); i >= 0 &&
		s.ntpOn(s.storeNow(), snap) {
		return conflicts(props[i].Pointer, s.ntpAt.Pointer, true)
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
	if b := s.writeRules.Behaviour; b != nil {
		if sole, other := b.Sole(target, bound); sole != "" {
			return conflicts(sole, other, false)
		}
	}
	if len(bound) > 0 {
		if r := s.enactProps(target, bound, snap, false); r.Outcome != machine.Applied {
			if r.Constraint == machine.LimitOrder || r.Constraint == machine.LimitRange {
				p := s.atFault(target, bound, r.At, snap)
				return refuse(f.NotInList.V, name(p), argOf(p.Value), name(p))
			}
			return &denied{form: s.refusedBy(r), machine: true}
		}
	}
	ks := make([]StoredValue, len(stored))
	for i, p := range stored {
		at := Place{target, p.Pointer}
		ks[i] = StoredValue{Place: at, Value: s.writeRules.Properties[at].kept(p.Value)}
	}
	s.keep(ks)
	return nil
}

// atFault is the one of props, bound properties of one write to path, that by itself sets the threshold at k.
func (s *Sim) atFault(path string, props []Property, k statekey.Key, snap machine.Instant) Property {
	i := slices.IndexFunc(props, func(p Property) bool {
		act := s.writeRules.Behaviour.Act(path, []Property{p}, snap)
		acts := []machine.Act{act}
		if all, ok := act.(machine.Together); ok {
			acts = all.Acts
		}
		return slices.ContainsFunc(acts, func(a machine.Act) bool {
			set, _ := a.(machine.SetThresholds)
			for word := range set.Numbers {
				if statekey.LimitNumber(set.Signal, word) == k {
					return true
				}
			}
			return false
		})
	})
	return props[max(i, 0)]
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
	fam := s.writeRules.Behaviour
	action := strings.Contains(r.Path, "/Actions/")
	props := setProps(r.Write)
	bare := len(props) == 0 && (r.Write != nil || len(bytes.TrimSpace(r.Body)) == 0)
	if fam == nil || (r.Method != http.MethodPatch || !action) && (r.Method != http.MethodPost || action) ||
		!bare && !wellFormed(props) {
		return Answer{}, false
	}
	// An action its owner does not list is not found by either method.
	if action && s.acts(r.Path) && !s.advertised(r.Path) {
		return Answer{}, false
	}
	acted := fam.Form(r.Method, r.Path, props, snap)
	if acted.Verdict == Unjudged {
		return Answer{}, false
	}
	return s.carryOut(acted, props, snap.Now()), true
}

// carryOut is the answer to a write the family's code judged as acted, with props: its refusal, or its act carried out
// and its values kept.
func (s *Sim) carryOut(acted ActionOutcome, props []Property, now time.Time) Answer {
	if bad := s.verdict(acted.Verdict); bad != nil {
		if acted.Property == "" {
			return s.reply(*bad, now, "")
		}
		arg := ""
		if i := slices.IndexFunc(props, func(p Property) bool { return p.Pointer == "/"+acted.Property }); i >= 0 &&
			!acted.Secret {
			arg = stringOf(props[i].Value)
			if acted.Address {
				arg = update.ShownAddress(arg)
			}
		}
		return s.reply(*bad, now, acted.Property, capped(arg), acted.Property)
	}
	if acted.Act != nil {
		if r := s.actFor(acted.Act); r.Outcome != machine.Applied {
			return s.reply(s.refusedBy(r), now, "")
		}
	}
	s.land(acted.Keep, acted.Serve)
	if acted.Body != nil {
		return Answer{Status: http.StatusOK, Header: s.dated(typed(s.src.Head(), profile.Redfish), now), Body: acted.Body}
	}
	return s.reply(s.writeRules.Forms.Done.V, now, "")
}

// refusedBy is the form of the machine's refusal r: a family that has none for a transition under way answers one as any other,
// and a write that contradicts itself is refused for its body, whatever the machine is at.
func (s *Sim) refusedBy(r machine.Result) profile.Refusal {
	f := s.writeRules.Forms
	if r.Constraint == machine.InTransition && f.Transition.V != (profile.Refusal{}) {
		return f.Transition.V
	}
	if r.Constraint == machine.Contradicted {
		return f.Malformed.V
	}
	return f.Machine.V
}

// refusalID is the id of the message in the form of the machine's refusal r, "" for a form of no body.
func (s *Sim) refusalID(r machine.Result) string { return s.messageID(s.refusedBy(r)) }

// messageID is the id of the message in form, "" for a form of no body.
func (s *Sim) messageID(form profile.Refusal) string {
	if form.Form != profile.Redfish {
		return ""
	}
	return s.errs.MessageID.V + form.Message
}

// conflicts is the refusal of a write of the property at pointer for what the one at with is: a clock while NTP is on, by the
// controller's state, or an act that is done by itself beside another property.
func conflicts(pointer, with string, byState bool) *denied {
	prop, other := name(Property{Pointer: pointer}), name(Property{Pointer: with})
	return &denied{form: profile.Refusal{Status: http.StatusBadRequest, Form: profile.Redfish, Message: "PropertyValueConflict"},
		prop: prop, args: []string{prop, other}, machine: byState}
}

func name(p Property) string { return strings.TrimPrefix(p.Pointer, "/") }

func argOf(v json.RawMessage) string { return capped(stringOf(v)) }

// stringOf is the string that v is, or v as written where it is none.
func stringOf(v json.RawMessage) string {
	var str string
	if len(v) > 0 && v[0] == '"' && json.Unmarshal(v, &str) == nil {
		return str
	}
	return string(v)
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

// reply is the family's answer ref, for property prop where it names one, each echo cut to what a refusal holds.
func (s *Sim) reply(ref profile.Refusal, now time.Time, prop string, args ...string) Answer {
	prop = capped(prop)
	echoed := make([]string, len(args))
	for i, a := range args {
		echoed[i] = capped(a)
	}
	a := Answer{Status: ref.Status, Header: s.dated(borrowed(s.errorHead(), ref.Status), now)}
	switch {
	case ref.Form == profile.Empty:
		a.Header = s.dated(borrowed(typed(s.src.Head(), profile.Empty), ref.Status), now)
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
