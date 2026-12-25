// SPDX-License-Identifier: BSD-3-Clause

package capability

import (
	"encoding/json"
	"slices"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/redfish/rfbody"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
)

// post is the post-code capability: the code the controller shows for the host, as its POST goes.
type post struct {
	path, pointer string
	computer      string
	off           string
	init          []string
	states        []string // the host's POST states, in order
	complete      string   // the host's boot complete state
	booted        string   // the code captured, the host booted
}

func buildPost(s *Set, b *building, caps platform.Capabilities) error {
	c := caps.PostCode
	if len(c.Init) == 0 {
		return ErrConfig
	}
	at, err := b.resolved(c.Resource)
	if err != nil {
		return err
	}
	res, ok := b.ctx.Source.Captured(at)
	if b.ctx.Complete == "" || !ok || res.Status/100 != 2 || len(res.Body) > maxBody {
		return ErrConfig
	}
	var booted string
	if v, err := rfbody.Locate(res.Body, c.Pointer); err != nil || json.Unmarshal(res.Body[v.Start:v.End], &booted) != nil ||
		booted == "" {
		return ErrConfig
	}
	s.post = &post{path: at, pointer: c.Pointer, computer: b.ctx.Computer, off: c.Off, init: c.Init,
		states: b.ctx.Post, complete: b.ctx.Complete, booted: booted}
	s.parts = append(s.parts, s.post)
	return nil
}

// code is the code shown for the host as snap holds it: off until it is on, an initialisation code at each POST
// state in turn, and the captured booted code from boot complete on.
func (p *post) code(snap machine.Instant) string {
	state := item(snap, p.computer, statekey.BootProgress)
	switch {
	case item(snap, p.computer, statekey.PowerRegion) != statekey.PowerOn:
		return p.off
	case state == p.complete:
		return p.booted
	}
	if i := slices.Index(p.states, state); i >= 0 {
		return p.init[i%len(p.init)]
	}
	return p.init[0]
}

func (p *post) claims() []controller.Place {
	return []controller.Place{{Path: p.path, Pointer: p.pointer}}
}

func (*post) properties(map[controller.Place]controller.WriteRule) {}

func (p *post) shown(path string, snap machine.Instant) []controller.Property {
	if path != p.path {
		return nil
	}
	return []controller.Property{{Pointer: p.pointer, Value: quoted(p.code(snap))}}
}

func (p *post) sourced() []profile.Sourced {
	return []profile.Sourced{{Name: "post code while off", Value: p.off, From: profile.Provisional},
		{Name: "post codes through POST", Value: append([]string{}, p.init...), From: profile.Provisional}}
}
