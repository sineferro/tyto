// SPDX-License-Identifier: BSD-3-Clause

package blueprint

import (
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/start/quantity"
	"github.com/sineferro/tyto/controller"
)

// CommandError is an OEM command of the BMC's family that names what the machine or the capture does not have.
type CommandError struct {
	Family string
	*controller.OEMError
}

func (e *CommandError) Error() string { return "families/" + e.Family + ".yaml: " + e.OEMError.Error() }

func (mo *Model) oemRefused(err *controller.OEMError) error {
	return modelRefused(stepIPMI, &CommandError{mo.pl.Topology.Controllers[string(answerer.BMC)].Family, err})
}

var (
	errNoAct    = errors.New("no act that a reset does")
	errNoPart   = errors.New("a part that the hardware does not have")
	errFewWords = errors.New("words that leave out a state of the source")
)

// ipmiOEM are the OEM commands of the BMC at the model's level, as the family's profile p has them, none where it serves no
// IPMI. The controller judges their places, and this the rest.
func (mo *Model) ipmiOEM(p profile.IPMI) ([]controller.OEMCommand, error) {
	if mo.ipmi() == nil {
		return nil, nil
	}
	revision := p.Versions()
	var out []controller.OEMCommand
	for n, r := range p.OEM.V {
		c := controller.OEMCommand{Act: platform.ResetAct(r.Act)}
		if r.Act != "" && !slices.Contains(platform.ResetActs, c.Act) {
			return nil, mo.oemRefused(&controller.OEMError{Row: n, Key: "act", Err: errNoAct})
		}
		if r.Guard != nil {
			c.Guard = r.Guard.Host
		}
		if w := r.Write; w != nil {
			c.Set, c.Form = placeOf(&w.At), w.OEMForm
		}
		for m, a := range r.Answer {
			f, key, err := mo.oemField(a, revision)
			if err != nil {
				return nil, mo.oemRefused(&controller.OEMError{Row: n, Key: fmt.Sprintf("answer/%d/%s", m, key), Err: err})
			}
			c.Answer = append(c.Answer, f)
		}
		out = append(out, c)
	}
	return out, nil
}

// oemField is a field of an answer over what it names of the machine. A refusal comes with the key at fault. What a key holds is
// judged as a node starts at this level, and not as it is, which one that starts again after a crash or comes from another level
// may find changed.
func (mo *Model) oemField(a profile.OEMField, revision profile.Revision) (f controller.OEMField, key string, err error) {
	f.Form = a.OEMForm
	if a.Source == "" {
		f.Data, _ = hex.DecodeString(a.Value) // which the family's load has found there
		return f, "", nil
	}
	if strings.HasPrefix(a.Source, "/") {
		f.Place = placeOf(&a.Source)
		return f, "", nil
	}
	source := quantity.Source(a.Source)
	var known []string
	if part, ok := source.Part(); ok {
		if _, ok := mo.pl.Hardware.Components[part]; !ok {
			return f, "source", errNoPart
		}
		f.Part, known = part, []string{controller.PartPresent, controller.PartAbsent}
	} else {
		f.Key, _ = source.Key()
		if !mo.Machine.MayHold(f.Key) {
			return f, "source", errNoSource
		}
		if f.Form.Integer != nil && fixed(&mo.pl.Hardware, f.Key) {
			return f, "source", errFixed
		}
		known = statekey.States(f.Key)
	}
	for _, word := range slices.Sorted(maps.Keys(f.Form.Words)) {
		if known != nil && !slices.Contains(known, word) {
			return f, "words", errNoWord
		}
	}
	if f.Form.Words != nil && slices.ContainsFunc(known, func(state string) bool {
		_, named := f.Form.Words[state]
		return !named
	}) {
		return f, "words", errFewWords
	}
	if held := mo.start[f.Key]; held != "" {
		if _, ok := controller.OEMBytes(f.Form, f.Text(held), revision); !ok {
			return f, "source", controller.ErrOEMValue
		}
	}
	return f, "", nil
}
