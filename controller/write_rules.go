// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"encoding/json"
	"errors"
	"slices"

	"github.com/sineferro/libhootl/redfish/dmtf"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/controller/update"
	"github.com/sineferro/tyto/machine"
)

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
	// Strings has a stored property take a list of texts alone.
	Strings bool
	// Whole is of a stored property that the family does not name: it keeps the whole resource.
	Whole bool
}

// kept is what the store keeps of v, a value that the rule's property takes.
func (r WriteRule) kept(v json.RawMessage) json.RawMessage {
	if r.Strings {
		v, _ = texts(v)
	}
	return v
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
	Action(path string, props []Property, snap machine.Instant) ActionOutcome
	// Form carries out a form that is neither a POST of an action nor a PATCH of a resource, that of method at path with the
	// parameters props; Unjudged for one it does not state.
	Form(method, path string, props []Property, snap machine.Instant) ActionOutcome
	// Sole is the pointer of the first of props, the bound properties of one write to path, whose act is done by itself, and of
	// one beside it, with which it conflicts; "" for both where there is none.
	Sole(path string, props []Property) (sole, other string)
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

// ActionOutcome is what a family makes of an action: its verdict, the parameter a refusal names, the machine act an
// accepted one carries out, nil for none, the values it keeps in the configuration store, and the body an accepted
// one answers with where the action's schema gives it a result, nil for the family's done form.
type ActionOutcome struct {
	Verdict  Verdict
	Property string
	Act      machine.Act
	Keep     []StoredValue
	Body     []byte
	// Serve is the certificate and key the controller's service presents from then on; nil changes nothing.
	Serve *ServiceCertificate
	// Secret marks the property a refusal names as one whose value it must not quote.
	Secret bool
	// Address marks it as the address of an image, which the refusal quotes with no login and no query.
	Address bool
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
	Update *update.Config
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
	// BootSettings are the systems whose boot override a settings resource takes too, by that resource's path.
	BootSettings map[string]string
	// Claimed are the places that the behaviour code shows or takes the writes of, where nothing else may show a value.
	Claimed []Place
	// Logs are the logs the controller grows, and Events the event service that sends what they append; nil for none.
	Logs   []EventLog
	Events *Events
	// Alarms are what the entries of Logs need that are written from a change of the machine, zero where none is.
	Alarms Alarms
	// Certificates are the collections that clients post certificates to.
	Certificates []CertificateCollection
}

// ErrWrites is a write path missing a form a write the controller answers needs.
var ErrWrites = errors.New("controller: writes need every form, each one a controller answers")

// complete says whether w has every form in a Base message that its arguments fill or empty, with a status, and an update
// service that can run.
func (w *Writes) complete() bool {
	if w.Update != nil && !answersUpdates(w.Update) || w.Update == nil &&
		slices.ContainsFunc(w.Certificates, func(c CertificateCollection) bool { return c.Task }) {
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
	_, known := dmtf.BaseMessage(r.Message)
	return r.Status >= 100 && r.Status <= 599 && (r.Form == profile.Empty || r.Form == profile.Redfish && known)
}
