// SPDX-License-Identifier: BSD-3-Clause

package capability

import (
	"encoding/json"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/platform"
)

const linkAt = "/LinkStatus"

// iface is one network interface a capture holds: its path, its id, and whether its body states a link status.
type iface struct {
	path, id string
	stated   bool
}

// interfaces are the interfaces of the members of collection, the system's EthernetInterfaces where it is empty.
func (b *building) interfaces(collection string) ([]iface, error) {
	collection, err := b.resolved(collection)
	if err == nil && collection == "" {
		var sys *systemBody
		if sys, err = b.systemOf(); err == nil {
			collection = sys.EthernetInterfaces.ID
		}
	}
	paths, ok := members(b.ctx.Source, collection)
	if err != nil || !ok {
		return nil, ErrConfig
	}
	out := make([]iface, len(paths))
	for i, p := range paths {
		var port struct {
			ID     string          `json:"Id"`
			Status json.RawMessage `json:"LinkStatus"`
		}
		if !body(b.ctx.Source, p, &port) || port.ID == "" {
			return nil, ErrConfig
		}
		out[i] = iface{p, port.ID, port.Status != nil && string(port.Status) != "null"}
	}
	return out, nil
}

// Ports are the ids of the network interfaces of ctx's system, as its capture holds them: those of collection, or of the
// system's EthernetInterfaces where it is empty. It is none where the capture does not hold them whole.
func Ports(ctx Context, collection string) []string {
	ifaces, err := (&building{ctx: ctx}).interfaces(collection)
	if err != nil {
		return nil
	}
	out := make([]string, len(ifaces))
	for i, f := range ifaces {
		out[i] = f.id
	}
	return out
}

// links is the network-links capability: an interface whose cable is pulled shows its link down.
type links struct {
	computer string
	ports    map[string]string // each interface's id, by its path, for those whose captured body states a link status
}

func buildNetworkLinks(s *Set, b *building, caps platform.Capabilities) error {
	ifaces, err := b.interfaces(caps.NetworkLinks.Collection)
	if err != nil || b.ctx.Computer == "" {
		return ErrConfig
	}
	l := &links{computer: b.ctx.Computer, ports: map[string]string{}}
	for _, f := range ifaces {
		if f.stated {
			l.ports[f.path] = f.id
		}
	}
	s.parts = append(s.parts, l)
	return nil
}

func (l *links) claims() []controller.Place {
	var out []controller.Place
	for p := range l.ports {
		out = append(out, controller.Place{Path: p, Pointer: linkAt})
	}
	return out
}

func (*links) properties(map[controller.Place]controller.WriteRule) {}

// shown is an interface's link status as the machine holds its cable; none while the cable is in.
func (l *links) shown(path string, snap machine.Instant) []controller.Property {
	id, ok := l.ports[path]
	if !ok {
		return nil
	}
	if _, out := snap.Value(machine.Unplugged(l.computer, id)); !out {
		return nil
	}
	return []controller.Property{{Pointer: linkAt, Value: quoted("LinkDown")}}
}
