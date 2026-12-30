// SPDX-License-Identifier: BSD-3-Clause

package ipmitable

import (
	"testing"

	"github.com/sineferro/libhootl/net/rmcp"
	"github.com/sineferro/roost/ipmi"
)

func TestSOLSettingsValid(t *testing.T) {
	t.Parallel()
	good := SOLSettings{Level: rmcp.PrivilegeUser, Accumulate: 1, Threshold: 1, Retries: ipmi.MaxSOLRetries}
	for name, c := range map[string]struct {
		change func(s *SOLSettings)
		valid  bool
	}{
		"as it is":             {func(*SOLSettings) {}, true},
		"of the highest level": {func(s *SOLSettings) { s.Level = rmcp.PrivilegeOEM }, true},
		"of a level over it":   {func(s *SOLSettings) { s.Level = rmcp.PrivilegeOEM + 1 }, false},
		"of a level under":     {func(s *SOLSettings) { s.Level = rmcp.PrivilegeCallback }, false},
		"no accumulation":      {func(s *SOLSettings) { s.Accumulate = 0 }, false},
		"no threshold":         {func(s *SOLSettings) { s.Threshold = 0 }, false},
		"too many retries":     {func(s *SOLSettings) { s.Retries++ }, false},
	} {
		s := good
		if c.change(&s); s.Valid() != c.valid {
			t.Errorf("%s: valid is %v, want %v", name, !c.valid, c.valid)
		}
	}
}
