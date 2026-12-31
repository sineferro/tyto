// SPDX-License-Identifier: BSD-3-Clause

package ipmi

import (
	"encoding/binary"
	"math"

	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/libhootl/net/rmcp"
	"github.com/sineferro/tyto/controller/ipmitable"
)

// Serial is how serial over LAN is served, as the payload commands and the SOL configuration parameters write and read it.
type Serial interface {
	SOL() ipmitable.SOLSettings
	// SetSOL has change change the settings, and fails with its error.
	SetSOL(change func(*ipmitable.SOLSettings) error) error
	// SetSOLAccess says whether a user may activate it.
	SetSOLAccess(id uint8, on bool) error
}

// The completion codes that IPMI fixes for the payload commands. The SOL configuration parameters have those of the LAN's.
const (
	payloadActive   = 0x80
	payloadInactive = 0x80
	payloadDisabled = 0x81
	needsEncryption = 0x84
)

// solCommands are the commands that Config.SOL serves. The level to activate is a parameter.
var solCommands = map[ipmi.Command]entry{
	{NetFn: netFnApp, Number: 0x48}:            {ipmi.PrivilegeUser, (*call).activatePayload},
	{NetFn: netFnApp, Number: 0x49}:            {ipmi.PrivilegeUser, (*call).deactivatePayload},
	{NetFn: netFnApp, Number: 0x4a}:            {ipmi.PrivilegeUser, (*call).payloadStatus},
	{NetFn: netFnApp, Number: 0x4b}:            {ipmi.PrivilegeUser, (*call).payloadInstance},
	{NetFn: netFnApp, Number: 0x4c}:            {ipmi.PrivilegeAdministrator, (*call).setUserPayloads},
	{NetFn: netFnApp, Number: 0x4d}:            {ipmi.PrivilegeOperator, (*call).userPayloads},
	{NetFn: netFnApp, Number: 0x4e}:            {ipmi.PrivilegeUser, (*call).payloadSupport},
	{NetFn: netFnApp, Number: 0x4f}:            {ipmi.PrivilegeUser, (*call).payloadVersion},
	{NetFn: ipmi.NetFnTransport, Number: 0x21}: {ipmi.PrivilegeAdministrator, (*call).setSOLParameter},
	{NetFn: ipmi.NetFnTransport, Number: 0x22}: {ipmi.PrivilegeUser, (*call).solParameter},
}

// theInstance says whether a request names the one payload that can be activated, in the one instance of it.
func theInstance(data []byte) bool { return data[0] == rmcp.PayloadSOL && data[1] == 1 }

// activatePayload is Activate Payload. Every packet of a session is protected as its cipher suite says, so a request to do
// without is refused. The test mode is not served, as the answer says.
func (c *call) activatePayload(s *session, data []byte) (uint8, []byte) {
	e, codes := c.e, &c.e.cfg.codes
	if len(data) != 6 {
		return codes.Length, nil
	}
	const encrypt, authenticate, alerts, reserved = 1 << 7, 1 << 6, 3 << 2, 1
	if !theInstance(data) || data[2]&reserved != 0 || data[2]&alerts == alerts || data[3] != 0 || data[4] != 0 || data[5] != 0 {
		return codes.Field, nil
	}
	encrypted, authenticated := s.cipher.Protects()
	switch {
	case encrypted && data[2]&encrypt == 0:
		return needsEncryption, nil
	case authenticated && data[2]&authenticate == 0:
		return codes.Field, nil
	}
	var how ipmitable.SOLSettings
	denied := false
	if code := c.ask(s, func(t Table) error {
		how = t.SOL()
		for _, u := range t.Users().Users {
			denied = denied || u.ID == s.userID && u.NoSOL
		}
		return nil
	}); code != 0 {
		return code, nil
	}
	switch {
	case s.level < how.Level:
		return codes.Privilege, nil
	case !how.Enabled || denied || c.access.Disabled():
		return payloadDisabled, nil
	case e.active() != nil:
		return payloadActive, nil
	}
	p := &payload{s: s}
	port := uint16(0)
	c.outside(func() {
		_, p.next, _ = e.cfg.sol.Console().Output(math.MaxUint64) // what was written before is none of it
		port = e.cfg.sol.Port()
	})
	if e.active() != nil { // of another request, while this one was outside
		return payloadActive, nil
	}
	e.sol = p
	out := binary.LittleEndian.AppendUint16(make([]byte, 4, 12), rmcp.MaxSOL)
	out = binary.LittleEndian.AppendUint16(out, rmcp.MaxSOL)
	out = binary.LittleEndian.AppendUint16(out, port)
	const noVLAN = 0xffff
	return 0, binary.LittleEndian.AppendUint16(out, noVLAN)
}

// deactivatePayload is Deactivate Payload. That of another session is for one of the same user or an
// administrator, or a level above it, to ask for.
func (c *call) deactivatePayload(s *session, data []byte) (uint8, []byte) {
	codes := &c.e.cfg.codes
	switch {
	case len(data) != 6:
		return codes.Length, nil
	case !theInstance(data):
		return codes.Field, nil
	}
	p := c.e.active()
	switch {
	case p == nil:
		return payloadInactive, nil
	case p.s.user != s.user && s.level < ipmi.PrivilegeAdministrator:
		return codes.Privilege, nil
	}
	c.deactivate()
	return 0, nil
}

// payloadStatus is Get Payload Activation Status.
func (c *call) payloadStatus(_ *session, data []byte) (uint8, []byte) {
	switch {
	case len(data) != 1:
		return c.e.cfg.codes.Length, nil
	case data[0] != rmcp.PayloadSOL:
		return c.e.cfg.codes.Field, nil
	}
	const instances = 1
	out := []byte{instances, 0, 0}
	if c.e.active() != nil {
		out[1] = 1
	}
	return 0, out
}

// payloadInstance is Get Payload Instance Info.
func (c *call) payloadInstance(_ *session, data []byte) (uint8, []byte) {
	switch {
	case len(data) != 2:
		return c.e.cfg.codes.Length, nil
	case !theInstance(data):
		return c.e.cfg.codes.Field, nil
	}
	out := make([]byte, 12) // the serial port, which follows the session, is of no number
	if p := c.e.active(); p != nil {
		binary.LittleEndian.PutUint32(out, p.s.id)
	}
	return 0, out
}

// solAccess is the bit of serial over LAN among the payloads that a user may activate.
const solAccess = 1 << rmcp.PayloadSOL

// setUserPayloads is Set User Payload Access.
func (c *call) setUserPayloads(s *session, data []byte) (uint8, []byte) {
	codes := &c.e.cfg.codes
	if len(data) != 6 {
		return codes.Length, nil
	}
	const enable, disable = 0, 1
	id, operation := data[1]&0x3f, data[1]>>6
	if !c.e.onlyThisChannel(data[0]) || operation != enable && operation != disable || data[2]&^solAccess != 0 ||
		data[3] != 0 || data[4] != 0 || data[5] != 0 {
		return codes.Field, nil
	}
	if data[2] == 0 {
		_, _, code := c.userOf(s, id)
		return code, nil
	}
	return c.ask(s, func(t Table) error { return t.SetSOLAccess(id, operation == enable) }), nil
}

// userPayloads is Get User Payload Access.
func (c *call) userPayloads(s *session, data []byte) (uint8, []byte) {
	switch {
	case len(data) != 2:
		return c.e.cfg.codes.Length, nil
	case !c.e.onlyThisChannel(data[0]) || data[1]&0xc0 != 0:
		return c.e.cfg.codes.Field, nil
	}
	u, _, code := c.userOf(s, data[1])
	if code != 0 {
		return code, nil
	}
	out := make([]byte, 4)
	if u.ID != 0 && !u.NoSOL {
		out[0] = solAccess
	}
	return 0, out
}

// payloadSupport is Get Channel Payload Support: IPMI messages and serial over LAN, and the messages of a session setup.
func (c *call) payloadSupport(_ *session, data []byte) (uint8, []byte) {
	switch {
	case len(data) != 1:
		return c.e.cfg.codes.Length, nil
	case !c.e.onlyThisChannel(data[0]):
		return c.e.cfg.codes.Field, nil
	}
	return 0, []byte{1<<rmcp.PayloadIPMI | solAccess, 0, 0x3f, 0, 0, 0, 0, 0}
}

// payloadVersion is Get Channel Payload Version, which is 1.0 of each payload.
func (c *call) payloadVersion(_ *session, data []byte) (uint8, []byte) {
	switch {
	case len(data) != 2:
		return c.e.cfg.codes.Length, nil
	case !c.e.onlyThisChannel(data[0]):
		return c.e.cfg.codes.Field, nil
	}
	if t := data[1]; t != rmcp.PayloadIPMI && t != rmcp.PayloadSOL && (t < rmcp.PayloadOpenRequest || t > rmcp.PayloadRAKP4) {
		return payloadUnserved, nil
	}
	return 0, []byte{0x10}
}

// The SOL configuration parameters.
const (
	solProgress = iota
	solEnable
	solAuthentication
	solAccumulation
	solRetry
	solBitRate
	solVolatileBitRate
	solChannel
	solPort
)

// solForced are the bits of the parameter solAuthentication that force encryption and authentication, which are never clear.
const solForced = 0xc0

// solOption is how the data of a parameter that can be set is read and written. read says whether it may be set so.
type solOption struct {
	read  func(data []byte, s *ipmitable.SOLSettings) bool
	write func(s ipmitable.SOLSettings) []byte
}

func flagByte(on bool) []byte {
	if on {
		return []byte{1}
	}
	return []byte{0}
}

var solForms = map[uint8]solOption{
	solProgress: {func(data []byte, s *ipmitable.SOLSettings) bool {
		s.InProgress = data[0] == 1
		return data[0] <= 1
	}, func(s ipmitable.SOLSettings) []byte { return flagByte(s.InProgress) }},
	solEnable: {func(data []byte, s *ipmitable.SOLSettings) bool {
		s.Enabled = data[0] == 1
		return data[0] <= 1
	}, func(s ipmitable.SOLSettings) []byte { return flagByte(s.Enabled) }},
	solAuthentication: {func(data []byte, s *ipmitable.SOLSettings) bool {
		s.Level = ipmi.Privilege(data[0] &^ solForced)
		return data[0]&solForced == solForced
	}, func(s ipmitable.SOLSettings) []byte { return []byte{solForced | byte(s.Level)} }},
	solAccumulation: {func(data []byte, s *ipmitable.SOLSettings) bool {
		s.Accumulate, s.Threshold = data[0], data[1]
		return true
	}, func(s ipmitable.SOLSettings) []byte { return []byte{s.Accumulate, s.Threshold} }},
	solRetry: {func(data []byte, s *ipmitable.SOLSettings) bool {
		s.Retries, s.RetryInterval = data[0], data[1]
		return true
	}, func(s ipmitable.SOLSettings) []byte { return []byte{s.Retries, s.RetryInterval} }},
}

// fixedParameter is the data of a parameter that can only be read, nil for one that is not served.
func (c *call) fixedParameter(parameter uint8) []byte {
	sol := c.e.cfg.sol
	switch parameter {
	case solBitRate, solVolatileBitRate:
		if sol.BitRate != 0 {
			return []byte{sol.BitRate}
		}
	case solChannel:
		return []byte{c.e.cfg.channel}
	case solPort:
		port := uint16(0)
		c.outside(func() { port = sol.Port() })
		return binary.LittleEndian.AppendUint16(nil, port)
	}
	return nil
}

// solParameter is Get SOL Configuration Parameters. No parameter has sets or blocks, which a request selects with zeros then.
func (c *call) solParameter(s *session, data []byte) (uint8, []byte) {
	const revision, revisionAlone = 0x11, 1 << 7
	switch {
	case len(data) != 4:
		return c.e.cfg.codes.Length, nil
	case !c.e.onlyThisChannel(data[0] &^ revisionAlone):
		return c.e.cfg.codes.Field, nil
	case data[0]&revisionAlone != 0:
		return 0, []byte{revision}
	}
	form, ok := solForms[data[1]]
	var value []byte
	if ok {
		if code := c.ask(s, func(t Table) error { value = form.write(t.SOL()); return nil }); code != 0 {
			return code, nil
		}
	} else if value = c.fixedParameter(data[1]); value == nil {
		return parameterUnserved, nil
	}
	if data[2] != 0 || data[3] != 0 {
		return c.e.cfg.codes.Field, nil
	}
	return 0, append([]byte{revision}, value...)
}

// setSOLParameter is Set SOL Configuration Parameters. What is set holds for a payload that is active too, but for what says who
// may activate one.
func (c *call) setSOLParameter(s *session, data []byte) (uint8, []byte) {
	codes := &c.e.cfg.codes
	switch {
	case len(data) < 2:
		return codes.Length, nil
	case !c.e.onlyThisChannel(data[0]):
		return codes.Field, nil
	}
	parameter, value := data[1], data[2:]
	form, ok := solForms[parameter]
	if !ok {
		if c.fixedParameter(parameter) != nil {
			return parameterReadOnly, nil
		}
		return parameterUnserved, nil
	}
	if len(value) != len(form.write(ipmitable.SOLSettings{})) {
		return codes.Length, nil
	}
	return c.ask(s, func(t Table) error {
		return t.SetSOL(func(now *ipmitable.SOLSettings) error {
			began := now.InProgress
			if !form.read(value, now) || !now.Valid() {
				return ipmitable.ErrField
			}
			if parameter == solProgress && began && now.InProgress {
				return ipmitable.ErrInProgress
			}
			return nil
		})
	}), nil
}
