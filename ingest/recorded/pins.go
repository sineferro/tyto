// SPDX-License-Identifier: BSD-3-Clause

package recorded

import (
	"strings"

	"github.com/sineferro/libhootl/redfish"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/pins"
)

// Pins is the pin table p as the controllers answer through it: a path's pins are those of the controller that answers
// it, under the path the capture keeps its answer at.
func (t *Tree) Pins(p *pins.Pins) controller.Pins { return pinning{p, t} }

type pinning struct {
	p *pins.Pins
	t *Tree
}

func (x pinning) Over(path string, body []byte) ([]byte, []string) {
	k := x.t.Kept(path)
	return x.p.Over(string(x.t.Owner(k)), k, body)
}

func (x pinning) Write(path string, set []controller.Property) bool {
	k, owner, body, ok := x.t.Pinnable(path)
	if !ok || !throughObjects(body, set) {
		return false
	}
	list := make([]pins.Pin, 0, len(set))
	for _, v := range set {
		list = append(list, pins.Pin{Target: pins.Target{Controller: owner, Path: k, Pointer: v.Pointer},
			Value: v.Value})
	}
	return x.p.Set(body, list...) == nil
}

// throughObjects says whether each property a write sets lies in body through objects alone: a write sets members,
// and never reaches into an array by an element's place.
func throughObjects(body []byte, set []controller.Property) bool {
	var as []redfish.Address
	for _, p := range set {
		for i := strings.LastIndexByte(p.Pointer, '/'); i > 0; i = strings.LastIndexByte(p.Pointer[:i], '/') {
			as = append(as, redfish.Address{Pointer: p.Pointer[:i]})
		}
	}
	spans, found, err := redfish.LocateAddresses(body, as)
	if err != nil {
		return false
	}
	for i, s := range spans {
		if !found[i] || body[s.Start] != '{' {
			return false
		}
	}
	return true
}

// Pinnable is the path the capture keeps path's resource at, the controller that answers it, and its body, where
// the capture holds a resource there to pin: a 2xx answer, since a failure holds no value to pin, outside the session
// table, whose sessions are the node's own.
func (t *Tree) Pinnable(path string) (kept, owner string, body []byte, ok bool) {
	k := t.Kept(path)
	r, ok := t.store.Resource(k)
	if !ok || controller.InSessions(k, controller.SessionCollection(t.Source(answerer.BMC))) {
		return "", "", nil, false
	}
	return k, string(t.Owner(k)), r.Body, true
}
