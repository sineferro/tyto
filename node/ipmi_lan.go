// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"strings"

	"github.com/sineferro/tyto/controller"
	proto "github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/platform/answerer"
	"github.com/sineferro/tyto/platform/profile"
)

// ParameterError is a parameter of the LAN configuration that the BMC cannot have at its place, with the id of the set that
// states it.
type ParameterError struct {
	Set string
	*controller.LANError
}

func (e *ParameterError) Error() string {
	return "controllers/" + e.Set + ".yaml: " + e.LANError.Error()
}

// ipmiLAN are the parameters of the LAN configuration of the BMC at the model's level, none where it serves no IPMI.
func (mo *model) ipmiLAN() []controller.LANParameter {
	set := mo.ipmi()
	if set == nil {
		return nil
	}
	var out []controller.LANParameter
	for _, r := range set.LAN.Rows() {
		p := controller.LANParameter{Key: r.Key, Number: r.Number, Stated: r.Stated != nil, Data: proto.DefaultLAN(r.Number)}
		if s := r.Stated; s != nil {
			p.Settable = s.Settable
			if s.Value != nil {
				p.Data, _ = r.Constant() // which the platform's load has found there
			}
			if s.At != nil {
				p.At = append(p.At, placeOf(s.At))
			}
			if s.EnabledAt != nil {
				p.At = append(p.At, placeOf(s.EnabledAt))
			}
		}
		out = append(out, p)
	}
	return out
}

// lanRows say at which place each parameter of the LAN configuration is, and which never change. They tell no value, as a
// community string is one.
func lanRows(placed []controller.LANParameter) []operator.Sourced {
	var out []operator.Sourced
	constants := map[bool][]string{}
	row := func(name, value string, stated bool) {
		from := profile.Provisional
		if stated {
			from = profile.Manual
		}
		out = append(out, operator.Sourced{Controller: string(answerer.BMC), Name: "IPMI LAN " + name, Value: value,
			From: string(from)})
	}
	for _, p := range placed {
		if len(p.At) == 0 {
			constants[p.Stated] = append(constants[p.Stated], p.Key)
			continue
		}
		value := p.At[0].Path + "#" + p.At[0].Pointer
		for _, pl := range p.At[1:] {
			value += " and " + pl.Path + "#" + pl.Pointer
		}
		if p.Settable {
			value += ", settable"
		}
		row(p.Key, value, p.Stated)
	}
	for _, stated := range []bool{true, false} {
		if keys := constants[stated]; keys != nil {
			row("constants", strings.Join(keys, ", "), stated)
		}
	}
	return out
}
