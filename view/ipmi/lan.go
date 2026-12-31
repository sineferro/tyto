// SPDX-License-Identifier: BSD-3-Clause

package ipmi

import (
	"bytes"

	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/libhootl/net/rmcp"
	"github.com/sineferro/tyto/controller/ipmitable"
)

// LAN is the parameters of the LAN configuration but those of the engine's own, which are what it offers a login. It has the
// levels of the cipher suites only where a Set gave them.
type LAN interface {
	LANParameters() ipmitable.LANParameters
	// SetLANParameter sets a settable parameter. It refuses data of another size than it has with ipmitable.ErrLength.
	SetLANParameter(number uint8, data []byte) error
}

// The completion codes that IPMI fixes for these commands, beside parameterUnserved and settingAlready. Of its fourth, for a
// parameter that can only be written, none here has a use.
const parameterReadOnly = 0x82

var lanCommands = map[ipmi.Command]entry{
	{NetFn: ipmi.NetFnTransport, Number: 0x01}: {ipmi.PrivilegeAdministrator, (*call).setLANParameter},
	{NetFn: ipmi.NetFnTransport, Number: 0x02}: {ipmi.PrivilegeOperator, (*call).lanParameter},
}

// ownLAN is the data of a parameter that says what the engine offers a login, nil for any other. The levels of the suites are in
// the order that their parameter lists them, two in a byte.
func (s *settings) ownLAN(number uint8) []byte {
	const levels = 5
	out := []byte{0}
	switch number {
	case ipmi.LANAuthSupport:
		return []byte{s.types}
	case ipmi.LANAuthEnables:
		return bytes.Repeat([]byte{s.types}, levels)
	case ipmi.LANSuiteCount:
		return []byte{byte(len(s.suites))} //nolint:gosec // rmcp.MostSuites at most
	case ipmi.LANSuites:
		for _, o := range s.suites {
			out = append(out, o.ID)
		}
		return out
	case ipmi.LANSuiteLevels:
		out = append(out, make([]byte, rmcp.MostSuites/2)...)
		for i, o := range s.suites {
			out[1+i/2] |= byte(o.told()) << (i % 2 * 4)
		}
		return out
	}
	return nil
}

// lanNow is a parameter as it is, or the code that refuses one that there is not.
func (c *call) lanNow(s *session, number uint8) (ipmitable.LANParameter, uint8) {
	own := c.e.cfg.ownLAN(number)
	if own != nil && number != ipmi.LANSuiteLevels {
		return ipmitable.LANParameter{Data: own}, 0
	}
	var all ipmitable.LANParameters
	if code := c.ask(s, func(t Table) error { all = t.LANParameters(); return nil }); code != 0 {
		return ipmitable.LANParameter{}, code
	}
	p, ok := all[number]
	switch {
	case ok:
		return p, 0
	case own != nil:
		return ipmitable.LANParameter{Data: own, Settable: true}, 0
	}
	return p, parameterUnserved
}

// lanParameter is Get LAN Configuration Parameters. No parameter here has sets or blocks, which a request selects with zeros
// then.
func (c *call) lanParameter(s *session, data []byte) (uint8, []byte) {
	const revisionOnly, revision = 0x80, 0x11
	switch {
	case len(data) != 4:
		return c.e.cfg.codes.Length, nil
	case !c.e.onlyThisChannel(data[0] &^ revisionOnly):
		return c.e.cfg.codes.Field, nil
	}
	p, code := c.lanNow(s, data[1])
	switch {
	case code != 0:
		return code, nil
	case data[2] != 0 || data[3] != 0:
		return c.e.cfg.codes.Field, nil
	case data[0]&revisionOnly != 0:
		return 0, []byte{revision}
	}
	return 0, append([]byte{revision}, p.Data...)
}

// setLANParameter is Set LAN Configuration Parameters.
func (c *call) setLANParameter(s *session, data []byte) (uint8, []byte) {
	switch {
	case len(data) < 2:
		return c.e.cfg.codes.Length, nil
	case !c.e.onlyThisChannel(data[0]):
		return c.e.cfg.codes.Field, nil
	}
	number, value := data[1], data[2:]
	p, code := c.lanNow(s, number)
	switch {
	case code != 0:
		return code, nil
	case !p.Settable:
		return parameterReadOnly, nil
	}
	return c.ask(s, func(t Table) error { return t.SetLANParameter(number, value) }), nil
}
