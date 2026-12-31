// SPDX-License-Identifier: BSD-3-Clause

package blueprint

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sineferro/libhootl/encoding/jsondoc"
	"github.com/sineferro/libhootl/ipmi/records"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/start/quantity"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
)

// DeviceError is a FRU inventory device of the BMC's that is stated to have what the machine or the capture does not: the set by
// its id, the device's place in it, and the key of it that is at fault.
type DeviceError struct {
	Set    string
	Device int
	Key    string
	Err    error
}

func (e *DeviceError) Error() string {
	return fmt.Sprintf("controllers/%s.yaml: /ipmi/fru/%d/%s: %v", e.Set, e.Device, e.Key, e.Err)
}

func (e *DeviceError) Unwrap() error { return e.Err }

// NumberError is a number that the settings give a part of the machine, and that no FRU inventory device can hold.
type NumberError struct {
	Key statekey.Key
	Err error
}

func (e *NumberError) Error() string { return e.Err.Error() }

func (e *NumberError) Unwrap() error { return e.Err }

var errNoTextAt = errors.New("a place at which the capture holds no text")

// ipmiDevices are the FRU inventory devices of the BMC at the model's level, none where it serves no IPMI. own is its capture.
func (mo *Model) ipmiDevices(own controller.Recorded) ([]controller.Device, []profile.Sourced, error) {
	set := mo.ipmi()
	if set == nil {
		return nil, nil, nil
	}
	devices, err := set.Devices()
	if err != nil {
		return nil, nil, modelRefused(stepIPMI, err)
	}
	refused := func(n int, key string, err error) error {
		return modelRefused(stepIPMI, &DeviceError{mo.pl.Sets[string(answerer.BMC)].ID, n, key, err})
	}
	var out []controller.Device
	for n, d := range devices {
		c := controller.Device{ID: d.ID, Part: d.Part, Image: d.Image, Sources: map[string]controller.TextSource{}}
		for _, b := range d.Bound {
			if c.Sources[b.Source], err = mo.textSource(b.Source, own); err != nil {
				return nil, nil, refused(n, b.At, err)
			}
		}
		out = append(out, c)
	}
	return out, deviceRows(devices, set), nil
}

// textSource is where a text is read that a device is bound to. It refuses one that no area can hold as the level starts: what
// a part brings later, which may be as bad, stops no node that recovers or moves. Where the text is that of a number that the
// settings give, or has it, that is a NumberError.
func (mo *Model) textSource(source string, own controller.Recorded) (s controller.TextSource, err error) {
	var text string
	if strings.HasPrefix(source, "/") {
		s.Place = placeOf(&source)
		if text, err = textAt(own, s.Place); err != nil {
			return s, err
		}
		for _, r := range mo.Binding.Rows {
			if k, _ := r.Source.Key(); r.Path == s.Place.Path && r.Pointer == s.Place.Pointer && mo.stated[k] != "" {
				text = mo.stated[k] // which the capture's text may not follow, as a part number's does not
			}
		}
	} else {
		s.Key, _ = quantity.Source(source).Key()
		if !mo.Machine.MayHold(s.Key) {
			return s, errNoSource
		}
		text = mo.start[s.Key]
	}
	if records.Holds(text) {
		return s, nil
	}
	for _, k := range slices.Sorted(maps.Keys(mo.stated)) {
		kind := machine.KindOf(k)
		if (kind == statekey.SerialKind || kind == statekey.PartNumberKind) && strings.Contains(text, mo.stated[k]) {
			return s, &NumberError{k, platform.ErrUnfit}
		}
	}
	return s, platform.ErrUnfit
}

// textAt is the text that own holds at a place.
func textAt(own controller.Recorded, at controller.Place) (text string, err error) {
	res, ok := own.Captured(at.Path)
	if !ok || res.Status/100 != 2 {
		return "", errNoTextAt
	}
	text, ok = textIn(res.Body, at.Pointer)
	if !ok {
		return "", errNoTextAt
	}
	return text, nil
}

// textIn is the text at a pointer of a body, not held where that is none.
func textIn(body []byte, pointer string) (text string, held bool) {
	span, err := jsondoc.Locate(body, pointer)
	if err != nil || body[span.Start] != '"' || json.Unmarshal(body[span.Start:span.End], &text) != nil {
		return "", false
	}
	return text, true
}

// locatesOwn says whether l is of a device of the controller's own, which are those of its first unit.
func locatesOwn(l *records.FRULocator) bool {
	const ownAddress = 0x20
	return l.Logical && l.AccessAddress == ownAddress && l.LUN == 0 && l.Channel == 0
}
