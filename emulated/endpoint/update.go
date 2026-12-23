// SPDX-License-Identifier: BSD-3-Clause

package endpoint

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"time"

	"github.com/sineferro/tyto/emulated/mctp"
	"github.com/sineferro/tyto/emulated/pldm"
)

// The states of a firmware device.
const (
	idle uint8 = iota
	learn
	ready
	download
	verify
	apply
	activate
)

const (
	// idleAfter is FD_T1, how long the device waits in update mode for its agent; retryAfter FD_T2, how long it waits
	// where the agent asks it to; answerWithin how long it waits for an answer to a request, which it sends again twice.
	idleAfter    = 120 * time.Second
	retryAfter   = time.Second
	answerWithin = 2 * time.Second
	sends        = 3
	// retries is how often a bad answer to a request for data is asked for again.
	retries = 3

	// maxChunk is the most asked for at once, and minChunk the least an agent answers.
	maxChunk = 1024
	minChunk = 32

	errorCode = 0x01

	// The results of a transfer and of an apply.
	resultOK      = 0x00
	resultFailed  = 0x02
	resultGeneric = 0x0a

	// Why the device is in IDLE: told to activate or cancel, or left alone in a state, which is the state and 2.
	reasonActivate = 1
	reasonCancel   = 2

	// The codes a component is refused with.
	codeVersion      = 3
	codePrerequisite = 5
	codeUnfit        = 6

	// progressUnknown is told where the device has no measure of its work.
	progressUnknown = 101
)

// asking is a request of the device's own that waits for its answer.
type asking struct {
	command, instance, tag uint8
	body                   []byte
	sends                  int
	due                    time.Time
	result                 uint8 // the one the request tells
}

func (e *Endpoint) enter(state uint8) {
	if state == e.state {
		return
	}
	e.previous, e.state, e.auxFail, e.done = e.state, state, 0, nil
}

// leave ends what the component in hand was about, and enters state.
func (e *Endpoint) leave(state uint8) {
	e.asked, e.waiting, e.delayUntil, e.digest = nil, false, time.Time{}, nil
	e.offset, e.size = 0, 0
	e.enter(state)
	if state == idle {
		e.idleAt = time.Time{}
	}
}

// heard restarts FD_T1: the agent is there.
func (e *Endpoint) heard(now time.Time) {
	if e.state != idle && !e.waiting {
		e.idleAt = now.Add(idleAfter)
	}
}

// firmware answers a command of firmware update, and gives what the device does once the answer is on its way.
func (e *Endpoint) firmware(cmd uint8, data []byte, now time.Time) (uint8, []byte, func()) {
	switch cmd {
	case pldm.CmdQueryDeviceIdentifiers:
		return e.identifiers(data)
	case pldm.CmdGetFirmwareParameters:
		return e.parameters(data)
	case pldm.CmdGetStatus:
		return e.getStatus(data)
	case pldm.CmdRequestUpdate:
		return e.requestUpdate(data)
	case pldm.CmdPassComponentTable, pldm.CmdUpdateComponent, pldm.CmdActivateFirmware, pldm.CmdCancelUpdateComponent,
		pldm.CmdCancelUpdate:
	default:
		return pldm.UnsupportedCommand, nil, nil
	}
	if e.state == idle {
		return pldm.NotInUpdateMode, nil, nil
	}
	switch cmd {
	case pldm.CmdPassComponentTable:
		return e.passComponent(data)
	case pldm.CmdUpdateComponent:
		return e.updateComponent(data, now)
	case pldm.CmdActivateFirmware:
		return e.activation(data)
	case pldm.CmdCancelUpdateComponent:
		if e.state < download {
			return pldm.InvalidState, nil, nil
		}
		e.leave(ready)
		return pldm.Success, nil, nil
	}
	e.leave(idle)
	e.reason = reasonCancel
	return pldm.Success, pldm.CancelUpdateData(false, 0), nil
}

func (e *Endpoint) identifiers(data []byte) (uint8, []byte, func()) {
	if len(data) != 0 {
		return pldm.InvalidLength, nil, nil
	}
	out, err := pldm.IdentifiersData([]pldm.Descriptor{
		{Type: pldm.DescriptorIANA, Value: binary.LittleEndian.AppendUint32(nil, e.cfg.IANA)},
		{Type: pldm.DescriptorUUID, Value: e.cfg.UUID[:]},
	})
	if err != nil {
		return errorCode, nil, nil
	}
	return pldm.Success, out, nil
}

// parameters tells the versions the machine holds, the pending one only once the agent has activated it.
func (e *Endpoint) parameters(data []byte) (uint8, []byte, func()) {
	if len(data) != 0 {
		return pldm.InvalidLength, nil, nil
	}
	s := e.look()
	pending := pldm.String{}
	if e.activated && s.Pending != "" {
		pending = pldm.ASCII(s.Pending)
	}
	out, err := pldm.Parameters{ActiveSet: pldm.ASCII(s.Active), PendingSet: pending, Component: pldm.Component{
		Classification: pldm.ClassFirmware, Identifier: e.cfg.Component, Active: pldm.ASCII(s.Active), Pending: pending,
		ActivationMethods: s.Methods}}.Data()
	if err != nil {
		return errorCode, nil, nil
	}
	return pldm.Success, out, nil
}

func (e *Endpoint) getStatus(data []byte) (uint8, []byte, func()) {
	if len(data) != 0 {
		return pldm.InvalidLength, nil, nil
	}
	s := pldm.Status{Current: e.state, Previous: e.previous, Aux: 3, Progress: progressUnknown}
	switch {
	case e.state == idle:
		s.Reason = e.reason
	case e.state >= download && e.auxFail != 0:
		s.Aux, s.AuxStatus = 2, resultGeneric
	case e.state >= download:
		s.Aux = 0
	}
	if e.state == download && e.size > 0 {
		s.Progress = uint8(uint64(e.offset) * 100 / uint64(e.size)) //nolint:gosec // at most 100
	}
	return pldm.Success, s.Data(), nil
}

func (e *Endpoint) requestUpdate(data []byte) (uint8, []byte, func()) {
	if e.state != idle {
		return pldm.AlreadyInUpdateMode, nil, nil
	}
	r, err := pldm.DecodeRequestUpdate(data)
	switch {
	case err != nil:
		return codeOf(err), nil, nil
	case r.Components != 1:
		return pldm.UnableToInitiate, nil, nil
	}
	e.transfer = min(r.MaxTransfer, maxChunk)
	e.applied, e.activated, e.reason = false, false, 0
	e.leave(learn)
	return pldm.Success, pldm.RequestUpdateData(), nil
}

func (e *Endpoint) own(class, id uint16, index uint8) bool {
	return class == pldm.ClassFirmware && id == e.cfg.Component && index == 0
}

func (e *Endpoint) passComponent(data []byte) (uint8, []byte, func()) {
	if e.state != learn {
		return pldm.InvalidState, nil, nil
	}
	c, err := pldm.DecodePassComponent(data)
	if err != nil {
		return codeOf(err), nil, nil
	}
	code := uint8(0)
	if !e.own(c.Classification, c.Identifier, c.Index) {
		code = codeUnfit
	}
	if c.Flag == 4 || c.Flag == 5 { // the last of the table
		e.leave(ready)
	}
	return pldm.Success, pldm.PassComponentData(code), nil
}

func (e *Endpoint) updateComponent(data []byte, now time.Time) (uint8, []byte, func()) {
	if e.state != ready {
		return pldm.InvalidState, nil, nil
	}
	c, err := pldm.DecodeUpdateComponent(data)
	if err != nil {
		return codeOf(err), nil, nil
	}
	refuse := func(code uint8) (uint8, []byte, func()) { return pldm.Success, pldm.UpdateComponentData(code), nil }
	switch {
	case !e.own(c.Classification, c.Identifier, c.Index) || c.Size == 0 || c.Size > maxImage:
		return refuse(codeUnfit)
	case !c.Version.IsVersion():
		return refuse(codeVersion)
	case e.part == nil || !e.part.Allowed(string(c.Version.Bytes)):
		return refuse(codePrerequisite)
	}
	e.leave(download)
	e.version, e.size, e.digest, e.bad, e.applied = string(c.Version.Bytes), c.Size, sha256.New(), 0, false
	return pldm.Success, pldm.UpdateComponentData(0), func() { e.askData(now) }
}

func (e *Endpoint) activation(data []byte) (uint8, []byte, func()) {
	if e.state != ready {
		return pldm.InvalidState, nil, nil
	}
	self, err := pldm.DecodeActivate(data)
	switch {
	case err != nil:
		return codeOf(err), nil, nil
	case !e.applied:
		return pldm.IncompleteUpdate, nil, nil
	case self:
		return pldm.SelfContainedNotPermitted, nil, nil
	}
	e.activated = true
	e.leave(activate)
	e.leave(idle)
	e.reason = reasonActivate
	return pldm.Success, pldm.ActivateData(0), nil
}

// request sends a request of the device's own, which tells result where it ends something.
func (e *Endpoint) request(cmd uint8, data []byte, result uint8, now time.Time) {
	e.instance, e.tag = (e.instance+1)&0x1f, (e.tag+1)&7
	h := pldm.Header{Instance: e.instance, Request: true, Type: pldm.TypeUpdate, Command: cmd}
	e.asked = &asking{command: cmd, instance: e.instance, tag: e.tag, body: append(h.Append(nil), data...), result: result}
	e.sendAsked(now)
}

func (e *Endpoint) sendAsked(now time.Time) {
	a := e.asked
	a.sends++
	a.due = now.Add(answerWithin)
	e.post(mctp.Message{DestEID: e.agent, TagOwner: true, Tag: a.tag, Type: mctp.TypePLDM, Body: bytes.Clone(a.body)})
}

// want is how much the device asks for next: what is left, but no less than an agent answers and no more than both take.
func (e *Endpoint) want() uint32 { return min(max(e.size-e.offset, minChunk), e.transfer) }

func (e *Endpoint) askData(now time.Time) {
	e.request(pldm.CmdRequestFirmwareData, pldm.FirmwareDataRequest(e.offset, e.want()), 0, now)
}

func (e *Endpoint) transferred(result uint8, now time.Time) {
	e.request(pldm.CmdTransferComplete, []byte{result}, result, now)
}

// again asks for the same data once more, or gives the transfer up.
func (e *Endpoint) again(now time.Time) {
	if e.bad++; e.bad > retries {
		e.transferred(resultGeneric, now)
		return
	}
	e.askData(now)
}

// answer takes the agent's answer to the device's request.
func (e *Endpoint) answer(m mctp.Message, h pldm.Header, data []byte, now time.Time) {
	a := e.asked
	if a == nil || m.TagOwner || m.Tag != a.tag || m.SrcEID != e.agent || h.Type != pldm.TypeUpdate || h.Command != a.command ||
		h.Instance != a.instance {
		e.drop(errUnasked)
		return
	}
	e.asked = nil
	e.heard(now)
	code, data := data[0], data[1:]
	if a.command == pldm.CmdRequestFirmwareData {
		e.data(code, data, now)
		return
	}
	if code != pldm.Success {
		return
	}
	if a.result != resultOK {
		e.auxFail = 1
		return
	}
	switch a.command {
	case pldm.CmdTransferComplete:
		e.enter(verify)
		e.request(pldm.CmdVerifyComplete, []byte{resultOK}, resultOK, now)
	case pldm.CmdVerifyComplete:
		e.enter(apply)
		e.write(now)
	case pldm.CmdApplyComplete:
		e.applied = true
		e.leave(ready)
	}
}

// data takes an answer to a request for data.
func (e *Endpoint) data(code uint8, data []byte, now time.Time) {
	switch {
	case code == pldm.RetryData:
		if e.bad++; e.bad > retries {
			e.transferred(resultGeneric, now)
			return
		}
		e.delayUntil = now.Add(retryAfter)
	case code == pldm.CancelPending: // the cancel is coming
	case code != pldm.Success || len(data) != int(e.want()):
		e.again(now)
	default:
		n := min(e.want(), e.size-e.offset)
		_, _ = e.digest.Write(data[:n])
		e.offset, e.bad = e.offset+n, 0
		if e.offset == e.size {
			e.transferred(resultOK, now)
			return
		}
		e.askData(now)
	}
}

// received is how many bytes of the image the device has taken, and their SHA-256.
func (e *Endpoint) received() (uint32, []byte) {
	if e.digest == nil {
		return 0, nil
	}
	return e.offset, e.digest.Sum(nil)
}

// write hands the version to the machine, on the way into APPLY.
func (e *Endpoint) write(now time.Time) {
	wanted := func() bool { return !e.cut.Load() && e.discards.Load() == e.discarded }
	if e.part == nil || !e.part.Flash(e.version, wanted) {
		if !wanted() {
			e.discard()
			return
		}
		e.request(pldm.CmdApplyComplete, pldm.ApplyCompleteRequest(resultFailed, 0), resultFailed, now)
		return
	}
	// How long the machine takes is not the agent's silence.
	e.waiting, e.idleAt = true, time.Time{}
	e.changed(now)
}

// changed looks at the machine again, where the device waits for it.
func (e *Endpoint) changed(now time.Time) {
	e.discard()
	s := e.look()
	if !e.waiting || s.Gone || s.Applying {
		return
	}
	result := uint8(resultFailed)
	if !s.FellBack && (s.Pending == e.version || s.Active == e.version) {
		result = resultOK
	}
	e.waiting = false
	e.heard(now)
	e.request(pldm.CmdApplyComplete, pldm.ApplyCompleteRequest(result, 0), result, now)
}

// expire does what is due at now.
func (e *Endpoint) expire(now time.Time) {
	e.discard()
	due := func(t time.Time) bool { return !t.IsZero() && !now.Before(t) }
	if due(e.idleAt) {
		why := e.state + 2
		e.leave(idle)
		e.reason = why
		return
	}
	if due(e.delayUntil) {
		e.delayUntil = time.Time{}
		e.askData(now)
	}
	if a := e.asked; a != nil && due(a.due) {
		switch {
		case a.sends < sends:
			e.sendAsked(now)
		case a.command == pldm.CmdRequestFirmwareData:
			e.asked = nil
			e.transferred(resultGeneric, now)
		default:
			e.asked = nil
		}
	}
}
