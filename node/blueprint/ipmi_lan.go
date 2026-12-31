// SPDX-License-Identifier: BSD-3-Clause

package blueprint

import (
	"github.com/sineferro/roost/platform/lanvalue"
	"github.com/sineferro/tyto/controller"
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
func (mo *Model) ipmiLAN() []controller.LANParameter {
	set := mo.ipmi()
	if set == nil {
		return nil
	}
	var out []controller.LANParameter
	for _, r := range set.LAN.Rows() {
		p := controller.LANParameter{Key: r.Key, Number: r.Number, Stated: r.Stated != nil, Data: lanvalue.Default(r.Number)}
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
