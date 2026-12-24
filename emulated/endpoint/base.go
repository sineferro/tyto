// SPDX-License-Identifier: BSD-3-Clause

package endpoint

import (
	"bytes"
	"errors"
	"slices"
	"time"

	"github.com/sineferro/tyto/emulated/mctp"
	"github.com/sineferro/tyto/emulated/pldm"
)

const (
	// remembered is how long an instance ID stands for its request, and kept how many answers are held for it. Only the
	// answers of requests that change something are held, and none past a change of state, so that a request comes again
	// as a retry and never as a new one.
	remembered = 6 * time.Second
	kept       = 8
)

// answered is a request that succeeded and its answer, given again where the request comes again.
type answered struct {
	eid           uint8
	request, body []byte
	at            time.Time
}

// message takes a PLDM message: a request to answer, or an answer to the device's own request.
func (e *Endpoint) message(m mctp.Message, now time.Time) {
	h, data, err := pldm.Decode(m.Body)
	if err != nil {
		e.drop(err)
		return
	}
	switch {
	case !h.Request:
		e.answer(m, h, data, now)
		return
	case h.Datagram || !m.TagOwner:
		e.drop(pldm.ErrHeader)
		return
	}
	e.done = slices.DeleteFunc(e.done, func(a answered) bool { return now.Sub(a.at) >= remembered })
	for _, a := range e.done {
		if a.eid == m.SrcEID && bytes.Equal(a.request, m.Body) {
			e.respond(m, a.body)
			e.heard(now)
			return
		}
	}
	code, out := pldm.UnsupportedCommand, []byte(nil)
	var then func()
	switch h.Type {
	case pldm.TypeBase:
		code, out = e.base(h.Command, data)
	case pldm.TypeUpdate:
		code, out, then = e.firmware(h.Command, data, now)
		if h.Command == pldm.CmdRequestUpdate && code == pldm.Success {
			e.agent = m.SrcEID
		}
		e.heard(now)
	default:
		code = pldm.InvalidType
	}
	body := h.AppendResponse(nil, code, out)
	e.respond(m, body)
	if code == pldm.Success && !readOnly(h.Type, h.Command) {
		if len(e.done) == kept {
			e.done = slices.Delete(e.done, 0, 1)
		}
		e.done = append(e.done, answered{m.SrcEID, bytes.Clone(m.Body), body, now})
	}
	// The answer goes before what the command has the device ask.
	if then != nil {
		then()
	}
}

func readOnly(typ, cmd uint8) bool {
	if typ == pldm.TypeBase {
		return cmd != pldm.CmdSetTID
	}
	return cmd == pldm.CmdQueryDeviceIdentifiers || cmd == pldm.CmdGetFirmwareParameters || cmd == pldm.CmdGetStatus
}

func (e *Endpoint) base(cmd uint8, data []byte) (uint8, []byte) {
	switch cmd {
	case pldm.CmdSetTID:
		tid, err := pldm.DecodeSetTID(data)
		if err != nil {
			return codeOf(err), nil
		}
		e.tid = tid
		return pldm.Success, nil
	case pldm.CmdGetTID:
		return pldm.Success, []byte{e.tid}
	case pldm.CmdGetTypes:
		return pldm.Success, pldm.TypesData(pldm.TypeBase, pldm.TypeUpdate)
	case pldm.CmdGetVersion:
		r, err := pldm.DecodeGetVersion(data)
		version, known := versionOf(r.Type)
		switch {
		case err != nil:
			return codeOf(err), nil
		case !known:
			return pldm.InvalidTypeQuery, nil
		case r.Operation != 1: // the one part is the first
			return pldm.InvalidOperation, nil
		}
		return pldm.Success, pldm.VersionData(version)
	case pldm.CmdGetCommands:
		typ, asked, err := pldm.DecodeGetCommands(data)
		version, known := versionOf(typ)
		switch {
		case err != nil:
			return codeOf(err), nil
		case !known:
			return pldm.InvalidTypeQuery, nil
		case asked != version:
			return pldm.InvalidVersionQuery, nil
		}
		if typ == pldm.TypeBase {
			return pldm.Success, pldm.CommandsData(pldm.CmdSetTID, pldm.CmdGetTID, pldm.CmdGetVersion, pldm.CmdGetTypes,
				pldm.CmdGetCommands)
		}
		return pldm.Success, pldm.CommandsData(pldm.CmdQueryDeviceIdentifiers, pldm.CmdGetFirmwareParameters,
			pldm.CmdRequestUpdate, pldm.CmdPassComponentTable, pldm.CmdUpdateComponent, pldm.CmdActivateFirmware,
			pldm.CmdGetStatus, pldm.CmdCancelUpdateComponent, pldm.CmdCancelUpdate)
	}
	return pldm.UnsupportedCommand, nil
}

func versionOf(typ uint8) (uint32, bool) {
	switch typ {
	case pldm.TypeBase:
		return pldm.VersionBase, true
	case pldm.TypeUpdate:
		return pldm.VersionUpdate, true
	}
	return 0, false
}

func codeOf(err error) uint8 {
	if errors.Is(err, pldm.ErrLength) {
		return pldm.InvalidLength
	}
	return pldm.InvalidData
}
