// SPDX-License-Identifier: BSD-3-Clause

package endpoint

import (
	"errors"

	"github.com/sineferro/tyto/emulated/mctp"
)

// The versions the device tells: of the base and control messages, up to 1.3.3, and of PLDM over MCTP, 1.0.0.
var (
	baseVersions = []uint32{0xf1f0ff00, 0xf1f1ff00, 0xf1f2ff00, 0xf1f3f300}
	pldmVersions = []uint32{0xf1f0f000}
)

const anyType = 0xff

// control answers a control request.
func (e *Endpoint) control(m mctp.Message) {
	if !m.TagOwner {
		e.drop(errUnasked)
		return
	}
	req, err := mctp.DecodeControl(m.Body)
	if err != nil {
		e.drop(err)
		return
	}
	code, data := e.controlled(req)
	e.respond(m, mctp.AppendControlResponse(nil, req, code, data))
}

func (e *Endpoint) controlled(req mctp.ControlRequest) (uint8, []byte) {
	switch req.Command {
	case mctp.CmdSetEID:
		eid, err := mctp.DecodeSetEID(req.Data)
		if err != nil {
			return refusalOf(err), nil
		}
		e.eid = eid
		return mctp.Success, mctp.SetEIDData(eid)
	case mctp.CmdGetEID:
		return mctp.Success, mctp.GetEIDData(e.eid)
	case mctp.CmdGetUUID:
		return mctp.Success, e.cfg.UUID[:]
	case mctp.CmdGetVersions:
		typ, err := mctp.DecodeGetVersions(req.Data)
		switch {
		case err != nil:
			return refusalOf(err), nil
		case typ == anyType || typ == mctp.TypeControl:
			return mctp.Success, mctp.VersionsData(baseVersions...)
		case typ == mctp.TypePLDM:
			return mctp.Success, mctp.VersionsData(pldmVersions...)
		}
		return mctp.TypeUnsupported, nil
	case mctp.CmdGetMessageTypes:
		return mctp.Success, mctp.MessageTypesData(mctp.TypePLDM)
	}
	return mctp.Unsupported, nil
}

func refusalOf(err error) uint8 {
	if errors.Is(err, mctp.ErrLength) {
		return mctp.InvalidLength
	}
	return mctp.InvalidData
}
