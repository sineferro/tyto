// SPDX-License-Identifier: BSD-3-Clause

package roostcheck

import (
	"errors"
	"fmt"

	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/belief"
	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/signal"
	"github.com/sineferro/tyto/node"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/platform/profile"
	"github.com/sineferro/tyto/roost"
)

// reasons are the sentinels whose own words may follow a refusal's: the errors of what was read, never the bytes of it.
var reasons = []error{
	platform.ErrMissing, platform.ErrRead, platform.ErrTooLarge, platform.ErrVersion, platform.ErrMalformed,
	platform.ErrReference, platform.ErrTemplates, platform.ErrTwoSources, platform.ErrChain, platform.ErrKey,
	roost.ErrLayout, roost.ErrTooMany, roost.ErrBytes, roost.ErrNoSuchBundle, roost.ErrMachine, roost.ErrNoFamily,
	roost.ErrNoTree, profile.ErrClash, profile.ErrBaseline, profile.ErrDecoded, profile.ErrInvalid, profile.ErrTooMany,
	profile.ErrStray, importer.ErrUnsanitized, importer.ErrVersion, importer.ErrLimit, importer.ErrMalformed,
	importer.ErrAbsent, importer.ErrDefect,
	machine.ErrEvent, machine.ErrResetClass, machine.ErrRequest, machine.ErrOutcome, machine.ErrUnreplaceable,
	machine.ErrStandby, machine.ErrNeverReset, machine.ErrNeverCleared, machine.ErrSettle, machine.ErrMidBoot,
	generate.ErrHost, generate.ErrPart, belief.ErrConfig, belief.ErrRule,
	controller.ErrLAN, controller.ErrChassis, controller.ErrIdentifyPlace, controller.ErrIdentifyValue,
	controller.ErrBootStore, signal.ErrExponent, signal.ErrDefinition,
}

// rowReasons are the words of each way a stated row is refused, which follow the row they name.
var rowReasons = []error{generate.ErrRow, generate.ErrUnplaced, generate.ErrConflict, generate.ErrQuantity,
	generate.ErrReported, generate.ErrTooLarge, generate.ErrWord}

// rowWords are the words of a refusal of stated rows: the row of a set and how it is refused, a row of no set, rows over
// a bound only together, and none for a cause of no row.
func rowWords(err error) string {
	why := "is refused"
	for _, r := range rowReasons {
		if errors.Is(err, r) {
			why = r.Error()
			break
		}
	}
	at, ok := errors.AsType[*generate.StatedError](err)
	switch {
	case ok:
		return fmt.Sprintf("row %d of controllers/%s.yaml %s", at.Row, at.Set, why)
	case errors.Is(err, generate.ErrManyRows):
		return generate.ErrManyRows.Error()
	case errors.Is(err, generate.ErrManyTries):
		return generate.ErrManyTries.Error()
	case errors.Is(err, generate.ErrManyPlaces):
		return generate.ErrManyPlaces.Error()
	case errors.Is(err, generate.ErrTooLarge):
		return "the stated rows are over a bound they are read within"
	case why != "is refused":
		return "a row " + why
	}
	return ""
}

// refusedStart is a refusal as it prints: where, its kind's words, and the one reason the cause gives.
type refusedStart struct {
	text string
	ref  *admission.Refusal
}

func (e *refusedStart) Error() string { return e.text }
func (e *refusedStart) Unwrap() error { return e.ref }

// Refused is ref as it prints where nothing but the refusal says of what start it is.
func Refused(ref *admission.Refusal) error { return &refusedStart{ref: ref, text: describe(ref, "")} }

// describe is "<where> is refused: <words>", with ": <reason>" where the cause is one of reasons, a refusal of stated
// rows, a firmware, a reading, a device or a LAN parameter that IPMI's set cannot have, bundles that differ, or an import's
// refusal, whose cause and place are fixed words, and else the step of the model that refused it; where falls back to the
// refusal's own, and the words stand alone for none.
func describe(ref *admission.Refusal, where string) string {
	if ref.Where != "" {
		where = ref.Where
	}
	text := ref.Error()
	if where != "" {
		text = where + " is refused: " + text
	}
	if r, ok := errors.AsType[*importer.Refusal](ref); ok {
		return text + ": " + r.Error()
	}
	if u, ok := errors.AsType[*admission.UsersError](ref); ok {
		return text + ": " + u.Error()
	}
	if f, ok := errors.AsType[*node.FirmwareError](ref); ok {
		return text + ": " + f.Error()
	}
	if r, ok := errors.AsType[*node.ReadingError](ref); ok {
		return text + ": " + r.Error()
	}
	if d, ok := errors.AsType[*node.DeviceError](ref); ok {
		return text + ": " + d.Error()
	}
	if l, ok := errors.AsType[*node.ParameterError](ref); ok {
		return text + ": " + l.Error()
	}
	if c, ok := errors.AsType[*node.CommandError](ref); ok {
		return text + ": " + c.Error()
	}
	if why := rowWords(ref); why != "" {
		return text + ": " + why
	}
	for _, why := range reasons {
		if errors.Is(ref, why) {
			return text + ": " + why.Error()
		}
	}
	if m, ok := errors.AsType[*node.Unmodelled](ref); ok {
		return text + ": " + m.Step
	}
	return text
}

// Models is why roost check would refuse the start req of r, in the words it prints after the place it names: the
// refusal, and the finer reason it gives; "" where it would model it.
func Models(r *roost.Roost, req admission.Request) string {
	res, err := admission.Resolve(r, req)
	if err == nil {
		err = node.Check(res)
	}
	var ref *admission.Refusal
	switch {
	case err == nil:
		return ""
	case !errors.As(err, &ref):
		return ErrInternal.Error()
	}
	return describe(ref, "")
}
