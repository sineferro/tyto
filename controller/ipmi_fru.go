// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"slices"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

// Device is a FRU inventory device of IPMI.
type Device struct {
	ID uint8
	// Part is the part that the device is on and is gone with, empty for none.
	Part string
	// Image is the contents of the device, with each of its sources as read gives it.
	Image func(read func(source string) string) []byte
	// Sources are where its sources are read.
	Sources map[string]TextSource
}

// TextSource is a place in the controller's tree or, where that is zero, a key of the machine.
type TextSource struct {
	Place Place
	Key   statekey.Key
}

// Device is the contents of a FRU inventory device with what the controller has its sources hold, as a controller that reads the
// part itself at each request has them. It is nil where there is none, or its part is gone.
func (i IPMITable) Device(id uint8) []byte {
	s, view := i.s, i.view()
	n := slices.IndexFunc(s.ipmi.devices, func(d Device) bool { return d.ID == id })
	if n < 0 {
		return nil
	}
	d := s.ipmi.devices[n]
	if d.Part != "" && goneIn(d.Part, view.Machine) {
		return nil
	}
	var places []Place
	for _, from := range d.Sources {
		if from.Key == "" {
			places = append(places, from.Place)
		}
	}
	texts := s.textsAt(places, view)
	return d.Image(func(source string) string {
		from := d.Sources[source]
		if from.Key == "" {
			return texts[from.Place]
		}
		if v, ok := view.Machine.Value(from.Key); ok && v.Validity == machine.Valid {
			return statekey.Rendered(from.Key, s.ownText(from.Key, v.Text, view))
		}
		return "" // where Redfish shows what was captured at the place, which a key alone does not tell
	})
}
