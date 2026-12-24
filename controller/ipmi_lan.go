// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"slices"
	"time"

	"github.com/sineferro/roost/ipmi"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/internal/rfbody"
	"github.com/sineferro/tyto/machine"
)

// LANParameter is a parameter of IPMI's LAN configuration: a place that shows it, or a constant. One that is not Stated is at
// its place in the first Ethernet interface of the controller's manager, where the capture holds one there.
type LANParameter struct {
	Key    string
	Number uint8
	Stated bool
	// At is the place of its value, and after it that of whether a VLAN is on; none for a constant.
	At       []Place
	Data     []byte // the constant, and what it is where it has no place
	Settable bool
}

// LANError is a parameter that the controller cannot have at its place, by its key.
type LANError struct {
	Key string
	Err error
}

func (e *LANError) Error() string { return "/ipmi/lan/" + e.Key + ": " + e.Err.Error() }
func (e *LANError) Unwrap() error { return e.Err }

// The reasons of a LANError.
var (
	ErrLANPlace    = errors.New("a place where the controller's capture holds nothing")
	ErrLANValue    = errors.New("a place whose captured value the parameter cannot have")
	ErrLANSettable = errors.New("settable, at a place that no PATCH changes")
)

// lanParameters is what the controller holds for IPMI of the LAN configuration. Sim.wmu guards setting, resets and levels.
type lanParameters struct {
	list   []LANParameter
	locks  bool    // logins over IPMI count for the lockout of their accounts
	tells  bool    // the threshold of bad passwords is one of the parameters
	suites []uint8 // the cipher suites offered, by id
	levels []byte  // of suites, nil where none were set; replaced, never changed in place
	// setting is whether parameters are being set, until the computer's resets are no longer as given.
	setting bool
	resets  string
}

// interfacePointers are where an EthernetInterface shows each parameter that it has.
var interfacePointers = map[uint8][]string{
	ipmi.LANAddress: {"/IPv4Addresses/0/Address"},
	ipmi.LANSource:  {"/IPv4Addresses/0/AddressOrigin"},
	ipmi.LANMAC:     {"/MACAddress"},
	ipmi.LANMask:    {"/IPv4Addresses/0/SubnetMask"},
	ipmi.LANGateway: {"/IPv4Addresses/0/Gateway"},
	ipmi.LANVLAN:    {"/VLAN/VLANId", "/VLAN/VLANEnable"},
}

// newLANParameters places the parameters stated, which it judges by the capture: what the machine holds as the controller starts
// is no fault of the set.
func (s *Sim) newLANParameters(stated []LANParameter) error {
	own := s.firstInterface()
	for _, p := range stated {
		if !p.Stated {
			var at []Place
			for _, pointer := range interfacePointers[p.Number] {
				at = append(at, Place{own, pointer})
			}
			if _, held := s.capturedAt(at); held {
				p.At = at
			}
		} else if err := s.lanFault(p); err != nil {
			return &LANError{p.Key, err}
		}
		s.ipmi.params.list = append(s.ipmi.params.list, p)
	}
	return nil
}

// firstInterface is the path of the first Ethernet interface that the controller's manager lists, "" for none.
func (s *Sim) firstInterface() string {
	if s.writeRules == nil {
		return ""
	}
	type link struct {
		ID string `json:"@odata.id"`
	}
	var manager struct{ EthernetInterfaces link }
	var listed struct{ Members []link }
	if res, ok := s.src.Captured(s.writeRules.Manager); !ok || strictly(res.Body, &manager) != nil {
		return ""
	}
	if res, ok := s.src.Captured(manager.EthernetInterfaces.ID); !ok || strictly(res.Body, &listed) != nil ||
		len(listed.Members) == 0 {
		return ""
	}
	return listed.Members[0].ID
}

// capturedAt is the values that the capture holds at places of one resource, if it holds each.
func (s *Sim) capturedAt(at []Place) ([]json.RawMessage, bool) {
	if len(at) == 0 {
		return nil, false
	}
	res, ok := s.src.Captured(at[0].Path)
	if !ok || res.Status/100 != 2 {
		return nil, false
	}
	return valuesOf(res.Body, at)
}

// valuesOf is the values that the body of a resource holds at places of it, if it holds each.
func valuesOf(body []byte, at []Place) ([]json.RawMessage, bool) {
	out := make([]json.RawMessage, len(at))
	for i, pl := range at {
		held := capturedFor(body, []Property{{Pointer: pl.Pointer}})[0]
		if !held.isValue {
			return nil, false
		}
		out[i] = held.value
	}
	return out, true
}

// lanFault is why the controller cannot have p where it is stated to be.
func (s *Sim) lanFault(p LANParameter) error {
	if len(p.At) == 0 {
		return nil
	}
	values, held := s.capturedAt(p.At)
	if !held {
		return ErrLANPlace
	}
	if _, ok := ipmi.ReadLAN(p.Number, values...); !ok {
		return ErrLANValue
	}
	if p.Settable && slices.ContainsFunc(p.At, func(pl Place) bool { return !s.patchable(pl) }) {
		return ErrLANSettable
	}
	return nil
}

// patchable says whether a PATCH may change the value that the capture holds at pl, and Redfish then shows it there.
func (s *Sim) patchable(pl Place) bool {
	if s.writeRules == nil || s.writeRules.Settings[pl.Path] != "" {
		return false
	}
	res, _ := s.src.Captured(pl.Path)
	unit := unitOf(res.Body, pl.Pointer)
	at := Place{pl.Path, unit.Pointer}
	rule := s.rule(at, false)
	if rule.Class != WriteStored && rule.Class != WriteBound || rule.ReadOnly || schemaReadOnly(schemaOf(res.Body), at.Pointer) ||
		!Allows(res.Header, http.MethodPatch) {
		return false
	}
	if rule.Class == WriteBound {
		return true
	}
	// Of an array a Set stores what else the capture holds in it, which a write may be too short or too shallow for.
	if at != pl {
		if _, err := s.restorable([]StoredValue{{at, unit.Value}}); err != nil {
			return false
		}
	}
	// A row of the set shows the machine's value over a stored one.
	return s.binding == nil || s.binding.At == nil || !slices.ContainsFunc(s.binding.At(pl.Path), func(b BoundProperty) bool {
		return under(b.Pointer, pl.Pointer) || under(pl.Pointer, b.Pointer)
	})
}

// unitOf is what a PATCH gives to set the value at pointer in body: the whole of the outermost array that holds it, or that
// value alone, without white space, which would count toward the most that a write may be.
func unitOf(body []byte, pointer string) Property {
	unit := pointer
	for p := parentOf(pointer); p != ""; p = parentOf(p) {
		if at, err := rfbody.Locate(body, p); err == nil && body[at.Start] == '[' {
			unit = p
		}
	}
	var value bytes.Buffer
	_ = json.Compact(&value, capturedFor(body, []Property{{Pointer: unit}})[0].value) // none is no value that can be set
	return Property{Pointer: unit, Value: value.Bytes()}
}

// LANPlaced is the parameters that New was given, each with the place that the controller found for it.
func (i *IPMI) LANPlaced() []LANParameter { return slices.Clone(i.params.list) }

// LANParameters are the parameters of the LAN configuration, as the controller has them now. A place whose value is none that its
// parameter may have, or that is gone, reads as zeros, but that the mask of no address is one of every bit unless it is stated.
// The levels of the cipher suites are there only where they were set.
func (i IPMITable) LANParameters() ipmitable.LANParameters {
	s, snap := i.s, i.s.m.View()
	s.wmu.Lock()
	setting, levels := s.ipmi.params.goesOn(s.ipmi.chassis.resets(snap)), s.ipmi.params.levels
	s.wmu.Unlock()
	out := s.lanNow(snap)
	out[ipmi.LANProgress] = ipmitable.LANParameter{Data: []byte{ipmitable.LANComplete}, Settable: true}
	if setting {
		out[ipmi.LANProgress].Data[0] = ipmitable.LANSetting
	}
	if levels != nil {
		out[ipmi.LANSuiteLevels] = ipmitable.LANParameter{Data: append([]byte{0}, levels...), Settable: true}
	}
	if s.ipmi.params.tells {
		out[ipmi.LANBadPasswords] = ipmitable.LANParameter{Data: s.badPasswords()}
	}
	return out
}

// lanNow is the parameters that a set may state, as of snap.
func (s *Sim) lanNow(snap machine.Instant) ipmitable.LANParameters {
	out := ipmitable.LANParameters{}
	none, fixed := make([]byte, 4), false
	shown := map[string][]byte{}
	for _, p := range s.ipmi.params.list {
		data := p.Data
		fixed = fixed || p.Number == ipmi.LANMask && p.Stated && len(p.At) == 0
		if len(p.At) > 0 {
			path := p.At[0].Path
			if _, ok := shown[path]; !ok {
				shown[path] = s.foundAt(path, snap)
			}
			data = make([]byte, len(p.Data))
			if values, held := valuesOf(shown[path], p.At); held {
				if read, ok := ipmi.ReadLAN(p.Number, values...); ok {
					data = read
				}
			}
		}
		out[p.Number] = ipmitable.LANParameter{Data: data, Settable: p.Settable}
	}
	if mask := out[ipmi.LANMask]; !fixed && bytes.Equal(mask.Data, none) && bytes.Equal(out[ipmi.LANAddress].Data, none) {
		mask.Data = bytes.Repeat([]byte{0xff}, 4)
		out[ipmi.LANMask] = mask
	}
	return out
}

// goesOn says whether parameters are being set, where the computer's resets are as given: any since it began has ended it.
func (l *lanParameters) goesOn(resets string) bool { return l.setting && l.resets == resets }

// badPasswords is the data of the threshold of bad passwords: the policy that locks an account, its times in tens of seconds.
func (s *Sim) badPasswords() []byte {
	out := make([]byte, 6)
	p := s.ipmi.users.policy()
	if !s.ipmi.params.locks || p.threshold <= 0 || p.duration <= 0 {
		return out
	}
	tens := func(d time.Duration) uint16 {
		return uint16(min((d+10*time.Second-1)/(10*time.Second), math.MaxUint16)) //nolint:gosec // none is below 0
	}
	out[1] = math.MaxUint8
	if p.threshold < math.MaxUint8 {
		out[1] = byte(p.threshold)
	}
	binary.LittleEndian.PutUint16(out[2:], tens(p.resetAfter))
	binary.LittleEndian.PutUint16(out[4:], tens(p.duration))
	return out
}

// SetLANParameter sets a parameter that is settable. One at a place is a write of it, which passes what a PATCH does and is
// refused with ipmitable.ErrField where a Set or Redfish does not take the value, and with ipmitable.ErrGone where nothing is
// there that would hold it. Data of another size is refused with ipmitable.ErrLength. While DHCP gives the address,
// ipmitable.ErrState refuses it, its mask and its gateway, whatever the data.
func (i IPMITable) SetLANParameter(number uint8, data []byte) error {
	return i.writeIdle(false, func() error {
		s := i.s
		snap := s.m.View()
		if number == ipmi.LANProgress {
			return s.setProgress(data, s.ipmi.chassis.resets(snap))
		}
		if number == ipmi.LANSuiteLevels {
			return s.setLevels(data)
		}
		n := slices.IndexFunc(s.ipmi.params.list, func(p LANParameter) bool { return p.Number == number && p.Settable })
		if n < 0 {
			return ipmitable.ErrState
		}
		p := s.ipmi.params.list[n]
		if slices.Contains([]uint8{ipmi.LANAddress, ipmi.LANMask, ipmi.LANGateway}, number) &&
			bytes.Equal(s.lanNow(snap)[ipmi.LANSource].Data, []byte{ipmi.LANSourceDHCP}) {
			return ipmitable.ErrState
		}
		if len(data) != len(p.Data) {
			return ipmitable.ErrLength
		}
		values, ok := ipmi.WriteLAN(number, data)
		if !ok {
			return ipmitable.ErrField
		}
		return s.setAt(p.At, values, snap)
	})
}

// setProgress begins or ends the setting of parameters. A commit, which is taken while they are being set, does nothing, since
// each parameter is in force as it is set.
func (s *Sim) setProgress(data []byte, resets string) error {
	if len(data) != 1 {
		return ipmitable.ErrLength
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	goesOn := s.ipmi.params.goesOn(resets)
	switch data[0] {
	case ipmitable.LANComplete:
		s.ipmi.params.setting = false
	case ipmitable.LANSetting:
		if goesOn {
			return ipmitable.ErrInProgress
		}
		s.ipmi.params.setting, s.ipmi.params.resets = true, resets
	case ipmitable.LANCommitted:
		if !goesOn {
			return ipmitable.ErrField
		}
	default:
		return ipmitable.ErrField
	}
	return nil
}

// setAt writes values at places of one resource, by the PATCH that would: of an array it gives the whole, as it is but for
// the values and for the pins, which are of Redfish's view alone.
func (s *Sim) setAt(at []Place, values []json.RawMessage, snap machine.Instant) error {
	path := at[0].Path
	body := s.foundAt(path, snap)
	if slices.ContainsFunc(at, func(pl Place) bool { return !lands(body, pl.Pointer) }) {
		// A PATCH of the array that had the object has since left it out, or the family drops the resource.
		return ipmitable.ErrGone
	}
	set := make([]StoredValue, len(at))
	for i, pl := range at {
		set[i] = StoredValue{pl, values[i]}
	}
	body, _ = spliced(body, set, nil)
	var props []Property
	for _, pl := range at {
		unit := unitOf(body, pl.Pointer)
		if !rfbody.Settable(unit.Value) {
			return ipmitable.ErrState // the machine or the family shows in the array what no PATCH could give
		}
		props = append(props, unit) // twice where one array holds two, whose value is the same then
	}
	res, _ := s.src.Captured(path)
	switch bad := s.patch(path, res, props, snap); {
	case bad == nil:
		return nil
	case bad.machine:
		return ipmitable.ErrState
	}
	return ipmitable.ErrField
}
