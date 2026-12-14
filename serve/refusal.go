// SPDX-License-Identifier: BSD-3-Clause

package serve

import (
	"errors"

	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/machine"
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
	machine.ErrEvent, machine.ErrResetClass, machine.ErrRequest,
}

// refusedStart is a refusal as it prints: where, its kind's words, and the one reason the cause gives.
type refusedStart struct {
	text string
	ref  *admission.Refusal
}

func (e *refusedStart) Error() string { return e.text }
func (e *refusedStart) Unwrap() error { return e.ref }

// describe is "<where> is refused: <words>", with ": <reason>" where the cause is one of reasons, or is an import's
// refusal, whose cause and place are fixed words; where falls back to
// the refusal's own, and the words stand alone for neither.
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
	for _, why := range reasons {
		if errors.Is(ref, why) {
			return text + ": " + why.Error()
		}
	}
	return text
}
