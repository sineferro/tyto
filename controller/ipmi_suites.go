// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"slices"

	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/libhootl/net/rmcp"
	"github.com/sineferro/tyto/controller/ipmitable"
)

// SuiteLevels are the highest levels that a Set gave the cipher suites, two in a byte, by the place of a suite among those
// that were offered then. A place that has none has a level too, which says nothing.
type SuiteLevels struct {
	Suites []uint8 // the ids of those offered
	Levels []byte
}

// suiteLevels is what a snapshot keeps of the levels, nil where none were set. It requires Sim.wmu held.
func (l *lanParameters) suiteLevels() *SuiteLevels {
	if l.levels == nil {
		return nil
	}
	return &SuiteLevels{l.suites, l.levels}
}

// takesLevels says whether the controller could have saved k: one that offers the same suites, in the same places.
func (i *IPMI) takesLevels(k *SuiteLevels) bool {
	return k == nil || i.users != nil && i.users.ipmi && slices.Equal(k.Suites, i.params.suites) && validLevels(k.Levels)
}

func validLevels(levels []byte) bool {
	return len(levels) == rmcp.MostSuites/2 && !slices.ContainsFunc(levels, func(two byte) bool {
		return ipmi.Privilege(max(two&0x0f, two>>4)) > ipmi.PrivilegeOEM
	})
}

// setLevels takes the data of the parameter: a reserved byte, and the levels.
func (s *Sim) setLevels(data []byte) error {
	switch {
	case len(data) != 1+rmcp.MostSuites/2:
		return ipmitable.ErrLength
	case data[0] != 0 || !validLevels(data[1:]):
		return ipmitable.ErrField
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	s.ipmi.params.levels = slices.Clone(data[1:])
	return nil
}
