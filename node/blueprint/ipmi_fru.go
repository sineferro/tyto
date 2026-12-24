// SPDX-License-Identifier: BSD-3-Clause

package blueprint

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/sineferro/roost/ipmi/records"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/internal/rfbody"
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
		if _, ok := mo.pl.Hardware.Components[d.Part]; d.Part != "" && !ok {
			return nil, nil, refused(n, "part", errNoPart)
		}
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
// a part brings later, which may be as bad, stops no node that recovers or moves.
func (mo *Model) textSource(source string, own controller.Recorded) (s controller.TextSource, err error) {
	var text string
	if strings.HasPrefix(source, "/") {
		s.Place = placeOf(&source)
		if text, err = textAt(own, s.Place); err != nil {
			return s, err
		}
	} else {
		s.Key, _ = generate.Source(source).Key()
		if !mo.Machine.MayHold(s.Key) {
			return s, errNoSource
		}
		text = mo.start[s.Key]
	}
	if !records.Holds(text) {
		return s, platform.ErrUnfit
	}
	return s, nil
}

// textAt is the text that own holds at a place.
func textAt(own controller.Recorded, at controller.Place) (text string, err error) {
	res, ok := own.Captured(at.Path)
	if !ok || res.Status/100 != 2 {
		return "", errNoTextAt
	}
	span, err := rfbody.Locate(res.Body, at.Pointer)
	if err != nil || res.Body[span.Start] != '"' || json.Unmarshal(res.Body[span.Start:span.End], &text) != nil {
		return "", errNoTextAt
	}
	return text, nil
}

// deviceRows say what of the devices never changes, and where they and the locators of set's records do not agree. The first
// device is the controller's own, which no locator need name.
func deviceRows(devices []platform.Device, set *platform.IPMI) []profile.Sourced {
	var constant, stated, raw, unlocated, astray []string
	located := map[uint8]bool{}
	sdr, _ := set.Records() // which loaded
	for _, r := range sdr {
		l, ok := r.Record.(*records.FRULocator)
		if !ok || !locatesOwn(l) {
			continue
		}
		located[l.Device] = true
		if !slices.ContainsFunc(devices, func(d platform.Device) bool { return d.ID == l.Device }) {
			astray = append(astray, fmt.Sprintf("%#04x", r.ID))
		}
	}
	for _, d := range devices {
		id := strconv.Itoa(int(d.ID))
		switch {
		case d.Raw():
			raw = append(raw, id)
		case d.Bound == nil:
			constant = append(constant, id)
		case d.Constant != nil:
			stated = append(stated, "of device "+id+" "+strings.Join(d.Constant, ", "))
		}
		if d.ID != 0 && !located[d.ID] {
			unlocated = append(unlocated, id)
		}
	}
	var out []profile.Sourced
	if stated != nil {
		out = append(out, profile.Sourced{Name: "IPMI constant FRU texts", Value: strings.Join(stated, "; "),
			From: profile.Manual})
	}
	for _, l := range []struct {
		name, of string
		ids      []string
	}{{"constant FRU devices", "devices", constant},
		{"FRU devices of bytes alone", "devices", raw}, {"FRU devices without a locator", "devices", unlocated},
		{"FRU locators of no device", "records", astray}} {
		if l.ids != nil {
			out = append(out, profile.Sourced{Name: "IPMI " + l.name, Value: "of " + l.of + " " + strings.Join(l.ids, ", "),
				From: profile.Manual})
		}
	}
	return out
}

// locatesOwn says whether l is of a device of the controller's own, which are those of its first unit.
func locatesOwn(l *records.FRULocator) bool {
	const ownAddress = 0x20
	return l.Logical && l.AccessAddress == ownAddress && l.LUN == 0 && l.Channel == 0
}
