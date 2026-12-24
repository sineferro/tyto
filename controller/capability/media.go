// SPDX-License-Identifier: BSD-3-Clause

package capability

import (
	"encoding/json"
	"net/url"
	"slices"
	"strings"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/platform"
)

// The properties of a slot the actions set, and the most bytes of an image.
const (
	imageAt  = "/Image"
	protoAt  = "/TransferProtocolType"
	maxImage = 1 << 10
)

// insertParams are the parameters InsertMedia takes; the credentials are taken and never kept.
var insertParams = []string{imageAt, protoAt, "/UserName", "/Password", "/Inserted", "/WriteProtected", "/TransferMethod"}

// media is the virtual-media capability: the slots' insert and eject actions attach and detach an image.
type media struct {
	computer  string
	protocols []string
	optional  bool // an insert may name no protocol, its image's scheme naming one
	keepImage bool
	slots     map[string]string // each slot's id, by its path
	// via are the slots whose captured body shows how the image is connected. A null there is a BMC that does not tell,
	// and is left as captured.
	via     map[string]bool
	inserts map[string]string // the slot each insert action is of, by its target
	ejects  map[string]string
}

func buildMedia(s *Set, b *building, caps platform.Capabilities) error {
	c := caps.VirtualMedia
	collection, err := b.resolved(c.Collection)
	if c.Collection == "" {
		var sys *systemBody
		sys, err = b.systemOf()
		if sys != nil {
			collection = sys.VirtualMedia.ID
		}
	}
	if err != nil || b.ctx.Computer == "" {
		return ErrConfig
	}
	paths, ok := members(b.ctx.Source, collection)
	if !ok {
		return ErrConfig
	}
	m := &media{computer: b.ctx.Computer, protocols: c.Protocols, optional: c.ProtocolOptional, keepImage: c.EjectKeepsImage,
		slots: map[string]string{}, via: map[string]bool{}, inserts: map[string]string{}, ejects: map[string]string{}}
	for _, p := range paths {
		var slot struct {
			ID      string          `json:"Id"`
			Via     json.RawMessage `json:"ConnectedVia"`
			Actions map[string]struct {
				Target string `json:"target"`
			}
		}
		if !body(b.ctx.Source, p, &slot) || slot.ID == "" {
			return ErrConfig
		}
		m.slots[p], m.via[p] = slot.ID, slot.Via != nil && string(slot.Via) != "null"
		if a, ok := slot.Actions["#VirtualMedia.InsertMedia"]; ok {
			m.inserts[a.Target] = p
		}
		if a, ok := slot.Actions["#VirtualMedia.EjectMedia"]; ok {
			m.ejects[a.Target] = p
		}
	}
	s.parts = append(s.parts, m)
	return nil
}

func (m *media) claims() []controller.Place {
	var out []controller.Place
	for p := range m.slots {
		for _, ptr := range []string{imageAt, protoAt, "/Inserted", "/ConnectedVia"} {
			out = append(out, controller.Place{Path: p, Pointer: ptr})
		}
	}
	return out
}

func (m *media) properties(out map[controller.Place]controller.WriteRule) {
	for p := range m.slots {
		for _, ptr := range []string{imageAt, protoAt} {
			out[controller.Place{Path: p, Pointer: ptr}] = controller.WriteRule{Class: controller.WriteActed}
		}
	}
}

// shown is a slot's attachment as the machine holds it.
func (m *media) shown(path string, snap machine.Instant) []controller.Property {
	id, ok := m.slots[path]
	if !ok {
		return nil
	}
	var out []controller.Property
	image := text(snap, machine.Attached(m.computer, id))
	attached := image != ""
	if attached {
		out = append(out, controller.Property{Pointer: imageAt, Value: quoted(image)})
	}
	inserted, _ := json.Marshal(attached)
	out = append(out, controller.Property{Pointer: "/Inserted", Value: inserted})
	if !m.via[path] {
		return out
	}
	via := "NotConnected"
	if attached {
		via = "URI"
	}
	return append(out, controller.Property{Pointer: "/ConnectedVia", Value: quoted(via)})
}

func (m *media) action(path string, props []controller.Property) controller.Acted {
	if slot, ok := m.ejects[path]; ok {
		if len(props) > 0 {
			return controller.Acted{Verdict: controller.Malformed}
		}
		acted := controller.Acted{Verdict: controller.Passed, Act: machine.Media{Computer: m.computer, Slot: m.slots[slot]}}
		if !m.keepImage {
			null := json.RawMessage("null")
			acted.Keep = []controller.Kept{{Place: controller.Place{Path: slot, Pointer: imageAt}, Value: null},
				{Place: controller.Place{Path: slot, Pointer: protoAt}, Value: null}}
		}
		return acted
	}
	slot, ok := m.inserts[path]
	if !ok {
		return controller.Acted{}
	}
	var image, protocol string
	var hasImage, hasProtocol bool
	for _, p := range props {
		var s string
		isString := p.Value[0] == '"' && json.Unmarshal(p.Value, &s) == nil
		switch {
		case !slices.Contains(insertParams, p.Pointer):
			return controller.Acted{Verdict: controller.Malformed}
		case p.Pointer == "/Inserted" || p.Pointer == "/WriteProtected":
			if controller.JSONKind(p.Value) != 'b' {
				return controller.Acted{Verdict: controller.Malformed}
			}
		case !isString:
			return controller.Acted{Verdict: controller.Malformed}
		case p.Pointer == imageAt:
			image, hasImage = s, true
		case p.Pointer == protoAt:
			protocol, hasProtocol = s, true
		}
	}
	if !hasProtocol && m.optional && hasImage {
		if protocol, hasProtocol = m.protocolOf(image), true; protocol == "" {
			return controller.Acted{Verdict: controller.FormatError, Property: imageAt[1:]}
		}
	}
	switch {
	case !hasImage || !hasProtocol:
		return controller.Acted{Verdict: controller.Malformed}
	case !slices.Contains(m.protocols, protocol):
		return controller.Acted{Verdict: controller.NotInList, Property: protoAt[1:]}
	case !parsable(image, protocol):
		return controller.Acted{Verdict: controller.FormatError, Property: imageAt[1:]}
	}
	return controller.Acted{Verdict: controller.Passed,
		Act: machine.Media{Computer: m.computer, Slot: m.slots[slot], Image: image},
		Keep: []controller.Kept{{Place: controller.Place{Path: slot, Pointer: imageAt}, Value: quoted(image)},
			{Place: controller.Place{Path: slot, Pointer: protoAt}, Value: quoted(protocol)}}}
}

// protocolOf is the protocol taken whose schemes hold the one image names, or none; "" where none does.
func (m *media) protocolOf(image string) string {
	scheme := ""
	if s, _, ok := strings.Cut(image, "://"); ok {
		scheme = strings.ToLower(s)
	}
	for _, p := range m.protocols {
		if slices.Contains(platform.TransferProtocols[p], scheme) {
			return p
		}
	}
	return ""
}

// parsable says whether image is a URL the controller can read for protocol: no blank, control, C1 or bidirectional
// formatting character, a host, and one of the protocol's schemes. An image that may name no scheme may be host/path
// or //host/path.
func parsable(image, protocol string) bool {
	if image == "" || len(image) > maxImage || strings.ContainsFunc(image, controller.Unaddressable) {
		return false
	}
	text := image
	schemes := platform.TransferProtocols[protocol]
	if slices.Contains(schemes, "") && !strings.Contains(image, "://") && !strings.HasPrefix(image, "//") {
		if !strings.Contains(strings.Trim(image, "/"), "/") {
			return false
		}
		text = "//" + image
	}
	u, err := url.Parse(text)
	if err != nil || u.Hostname() == "" {
		return false
	}
	return slices.Contains(schemes, u.Scheme)
}
