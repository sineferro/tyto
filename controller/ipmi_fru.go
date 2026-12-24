// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"slices"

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
	Key   machine.Key
}

// Device is the contents of a FRU inventory device with what the controller has its sources hold now, as a controller that
// reads the part itself at each request has them. It is nil where there is none, or its part is gone.
func (i IPMITable) Device(id uint8) []byte {
	n := slices.IndexFunc(i.s.ipmi.devices, func(d Device) bool { return d.ID == id })
	if n < 0 {
		return nil
	}
	return i.s.contents(i.s.ipmi.devices[n : n+1])[id]
}

// Devices are what Device gives of every FRU inventory device, at one instant.
func (i IPMITable) Devices() map[uint8][]byte { return i.s.contents(i.s.ipmi.devices) }

// contents are those of each of devices that is there, by its id.
func (s *Sim) contents(devices []Device) map[uint8][]byte {
	snap := s.m.View()
	there := slices.DeleteFunc(slices.Clone(devices), func(d Device) bool { return d.Part != "" && goneIn(d.Part, snap) })
	var places []Place
	for _, d := range there {
		for _, from := range d.Sources {
			if from.Key == "" {
				places = append(places, from.Place)
			}
		}
	}
	texts, out := s.textsAt(places, snap), map[uint8][]byte{}
	for _, d := range there {
		out[d.ID] = d.Image(func(source string) string {
			from := d.Sources[source]
			if from.Key == "" {
				return texts[from.Place]
			}
			if v, ok := snap.Value(from.Key); ok && v.Validity == machine.Valid {
				return Rendered(from.Key, s.ownText(from.Key, v.Text, snap))
			}
			return "" // where Redfish shows what was captured at the place, which a key alone does not tell
		})
	}
	return out
}
