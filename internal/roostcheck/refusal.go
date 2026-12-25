// SPDX-License-Identifier: BSD-3-Clause

package roostcheck

import (
	"cmp"
	"errors"

	"github.com/sineferro/roost/characterize/admission"
	"github.com/sineferro/roost/characterize/quantity"
	"github.com/sineferro/roost/format/roostdir"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/belief"
	"github.com/sineferro/tyto/controller/capability"
	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/ingest/placement"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/node"
	"github.com/sineferro/tyto/node/blueprint"
)

// reasons are the sentinels, of a model and of the check of an act, whose own words may follow a refusal's; those of what
// was read are admission's.
var reasons = []error{
	machine.ErrUnreplaceable, machine.ErrNeverCleared, machine.ErrSettle, machine.ErrMidBoot,
	generate.ErrHost, generate.ErrPart, belief.ErrConfig, belief.ErrRule,
	controller.ErrLAN, controller.ErrChassis, controller.ErrIdentifyPlace, controller.ErrIdentifyValue,
	controller.ErrBootStore, errNoAct, errBody, errStatus, errSchedule, errPast,
}

// refusedStart is a refusal as it prints: where, its kind's words, and the one reason the cause gives.
type refusedStart struct {
	text string
	ref  *admission.Refusal
}

func (e *refusedStart) Error() string { return e.text }
func (e *refusedStart) Unwrap() error { return e.ref }

// Refused is ref as it prints where nothing but the refusal says of what start it is.
func Refused(ref *admission.Refusal) error {
	return &refusedStart{ref: ref, text: ref.Describe("", modelled)}
}

// suiteError is a scenario's command over IPMI under a cipher suite that tyto does not serve, by its place in the file.
type suiteError struct{ at string }

func (e *suiteError) Error() string { return e.at + ": a cipher suite that tyto does not serve" }

// modelled is why a model refused, of a firmware, a reading, a device or a LAN parameter that IPMI's set cannot have, of a log
// that the capture cannot grow, of a family without a cipher suite to offer, of what a recipe or a step asks and tyto cannot do,
// of stated rows, or one of reasons, and else the step of the model that refused.
func modelled(err error) string {
	why := cmp.Or(said[*blueprint.FirmwareError](err), said[*blueprint.ReadingError](err), said[*blueprint.DeviceError](err),
		said[*blueprint.ParameterError](err), said[*blueprint.CommandError](err), said[*blueprint.SuitesError](err),
		said[*emulated.RecipeError](err), said[*capability.LogError](err), said[*suiteError](err),
		said[*placement.PointerError](err), quantity.Words(err), wordsOf(err, reasons), admission.Unread(err))
	if m, ok := errors.AsType[*blueprint.ModelError](err); ok && why == "" {
		why = m.Step
	}
	return why
}

// said is the words of the E that err holds, none where it holds none.
func said[E error](err error) string {
	if e, ok := errors.AsType[E](err); ok {
		return e.Error()
	}
	return ""
}

// wordsOf is the words of the first of among that err is, none where it is none.
func wordsOf(err error, among []error) string {
	for _, e := range among {
		if errors.Is(err, e) {
			return e.Error()
		}
	}
	return ""
}

// Models is why roost check would refuse the start req of r, in the words it prints after the place it names: the
// refusal, and the finer reason it gives; nil where it would model it.
func Models(r *roostdir.Roost, req admission.Request) error {
	res, err := admission.Resolve(r, req)
	if err == nil {
		err = node.Check(res)
	}
	var ref *admission.Refusal
	switch {
	case err == nil:
		return nil
	case !errors.As(err, &ref):
		return ErrInternal
	}
	return Refused(ref)
}
