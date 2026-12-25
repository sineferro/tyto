// SPDX-License-Identifier: BSD-3-Clause

package blueprint

import (
	"errors"
	"slices"

	"github.com/sineferro/roost/characterize/admission"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/program/exit"
	"github.com/sineferro/tyto/controller"
)

// ModelError is why a platform cannot model a capture: the step of the model that refused it, in fixed words, for its
// cause.
type ModelError struct {
	Step string
	Err  error
}

func (e *ModelError) Error() string { return "node: " + e.Step }

func (e *ModelError) Unwrap() error { return e.Err }

// The steps of the model a refusal names.
const (
	stepSets         = "the tree holds no set of the BMC, or of a relay that answered"
	stepDerive       = "the tree's rows and hosts derive no start from the capture"
	stepPlaces       = "the capture does not bear out the tree's placement"
	stepStart        = "the machine does not start at the state the capture shows"
	stepMachine      = "the hardware is not one the machine can run"
	stepBelief       = "a set's desync rules are not ones its controller can run"
	stepReports      = "a metric report entry is not one the machine can refresh"
	stepShown        = "the binding writes a resource the staged settings show"
	stepChosen       = "a row writes a place that shows a choice"
	stepCapabilities = "a set's capabilities do not build over the capture"
	stepIPMI         = "the IPMI the BMC's set states cannot be served over the capture"
)

// The kinds of refusal that are the simulator's own, beside those of what a start is asked to start on.
var (
	KindWrites  = admission.NewKind("writes", "the family's profile gives no form for a write the node must answer", exit.Policy)
	KindPin     = admission.NewKind("pin", "a modelled node judges writes as its family does, so it cannot pin them", exit.Usage)
	KindAccount = admission.NewKind("account", "the family names accounts by their users, and a user name given makes no path",
		exit.Usage)
	// KindUnable is a recipe of an emulation file, or a step of a scenario, that says something possible which the simulator
	// cannot do; the cause says where and what.
	KindUnable = admission.NewKind("unable", "it asks what the simulator cannot do", exit.Policy)
)

// modelRefused is the refusal of a platform that cannot model the capture, at step, for cause.
func modelRefused(step string, cause error) error {
	return admission.Refuse(admission.KindModel, &ModelError{Step: step, Err: cause})
}

// RefuseIPMI is the refusal of a start whose IPMI the engine that answers it cannot serve, for cause.
func RefuseIPMI(cause error) error { return modelRefused(stepIPMI, cause) }

// built is err, the failure of a controller to build, as a refusal where what it is built from is at fault.
func (mo *Model) built(err error) error {
	if errors.Is(err, controller.ErrWrites) {
		return admission.Refuse(KindWrites, err)
	}
	if errors.Is(err, controller.ErrAccountName) {
		return admission.Refuse(KindAccount, err)
	}
	if l, ok := errors.AsType[*controller.LANError](err); ok {
		return modelRefused(stepIPMI, &ParameterError{mo.pl.Sets[string(answerer.BMC)].ID, l})
	}
	if c, ok := errors.AsType[*controller.OEMError](err); ok {
		return mo.oemRefused(c)
	}
	if slices.ContainsFunc([]error{controller.ErrLAN, controller.ErrChassis, controller.ErrIdentifyPlace,
		controller.ErrIdentifyValue, controller.ErrBootStore, controller.ErrClockPlace,
		controller.ErrNTPPlace}, func(refusal error) bool {
		return errors.Is(err, refusal)
	}) {
		return modelRefused(stepIPMI, err)
	}
	return err
}
