// SPDX-License-Identifier: BSD-3-Clause

package capability

import (
	"cmp"
	"encoding/json"
	"maps"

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
	codes         map[string]string // of each of the host's POST states and of boot complete, whose code is the one captured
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
	codes := map[string]string{}
	for i, state := range b.ctx.Post {
		codes[state] = c.Init[i%len(c.Init)]
	}
	codes[b.ctx.Complete] = booted
	s.post = &post{path: at, pointer: c.Pointer, computer: b.ctx.Computer, off: c.Off, init: c.Init, codes: codes}
	s.parts = append(s.parts, s.post)
	return nil
}

// code is the code shown for the host as snap holds it: off until it is on, an initialisation code at each POST
// state in turn, and the captured booted code from boot complete on.
func (p *post) code(snap machine.Instant) string {
	if item(snap, p.computer, statekey.PowerRegion) != statekey.PowerOn {
		return p.off
	}
	return cmp.Or(p.codes[item(snap, p.computer, statekey.BootProgress)], p.init[0])
}

// PostCodes is the code of each of the host's POST states and of boot complete; none where the set names no post codes.
func (s *Set) PostCodes() map[string]string {
	if s.post == nil {
		return nil
	}
	return maps.Clone(s.post.codes)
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
