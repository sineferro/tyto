// SPDX-License-Identifier: BSD-3-Clause

package blueprint

import (
	"fmt"

	proto "github.com/sineferro/roost/ipmi"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/internal/rmcp"
)

// SuitesError is a family of the BMC that states cipher suites and none that a node can offer.
type SuitesError struct{ Family string }

func (e *SuitesError) Error() string {
	return "families/" + e.Family + ".yaml: /ipmi/cipherSuites/value: no cipher suite that tyto serves"
}

// servable is p, the profile of the family, without what it states and no node serves, and a remark on each such thing. A
// client that asks for none of them sees no difference, so they keep no node from starting, unless they leave no login at all.
func servable(family string, p profile.IPMI) (profile.IPMI, []Remark, error) {
	var remarks []Remark
	without := func(what, at, so string) {
		remarks = append(remarks, Remark{Family: family,
			Text: "states " + what + " in its profile at /ipmi/" + at + ", which tyto does not serve, so the node " + so})
	}
	var offered []profile.CipherSuite
	for n, c := range p.CipherSuites.V {
		if s, ok := proto.LookupSuite(*c.ID); ok && rmcp.Serves(s) {
			offered = append(offered, c)
			continue
		}
		without(fmt.Sprintf("cipher suite %d", *c.ID), fmt.Sprintf("cipherSuites/value/%d/id", n), "does not offer it")
	}
	p.CipherSuites.V = offered
	if offered == nil {
		return p, nil, modelRefused(stepIPMI, &SuitesError{family})
	}
	if p.Authentication.V.LegacySessions {
		p.Authentication.V.LegacySessions = false
		without("IPMI 1.5 sessions", "authentication/value/legacySessions", "reports those of 2.0 alone")
	}
	if p.Device.V.SDRs {
		p.Device.V.SDRs = false
		without("device SDRs", "device/value/sdrs", "reports none")
	}
	return p, remarks, nil
}
