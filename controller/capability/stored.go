// SPDX-License-Identifier: BSD-3-Clause

package capability

import (
	"encoding/json"
	"path"
	"slices"
	"strings"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/internal/rfbody"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/platform/profile"
)

// stored is the stored-settings capability: properties of controller state with no machine effect, kept in the
// configuration store as written.
type stored struct {
	places    []controller.Place
	resources []string // the resources kept whole, sorted
}

// kindName is the name the platform gives the JSON kind of a value.
func kindName(v []byte) string {
	return map[byte]string{'b': "boolean", '0': "number", '"': "string"}[controller.JSONKind(v)]
}

func buildStored(s *Set, b *building, caps platform.Capabilities) error {
	c := caps.StoredSettings
	st := &stored{}
	for _, r := range c.Resources {
		at, err := b.resolved(r)
		if err != nil {
			return err
		}
		res, ok := b.ctx.Source.Captured(at)
		if !ok || platform.NotSettings(at) || res.Status/100 != 2 || len(res.Body) > maxBody {
			return ErrConfig
		}
		ms, err := redfish.Members(res.Body)
		if err != nil || len(ms) > maxMembers {
			return ErrConfig
		}
		for _, mb := range ms {
			var name string
			if json.Unmarshal(res.Body[mb.Key.Start:mb.Key.End], &name) != nil {
				return ErrConfig
			}
			if platform.Unstored(redfish.Pointer(name)) {
				continue
			}
			st.places = append(st.places, controller.Place{Path: at, Pointer: redfish.Pointer(name)})
			if !slices.Contains(st.resources, at) {
				st.resources = append(st.resources, at)
			}
		}
	}
	slices.Sort(st.resources)
	for _, p := range c.Pointers {
		for _, at := range b.ctx.Paths {
			res, ok := b.ctx.Source.Captured(at)
			if !ok || platform.NotSettings(at) || res.Status/100 != 2 || len(res.Body) > maxBody {
				continue
			}
			if v, err := rfbody.Locate(res.Body, p.Pointer); err == nil && kindName(res.Body[v.Start:v.End]) == p.Kind {
				st.places = append(st.places, controller.Place{Path: at, Pointer: p.Pointer})
			}
		}
	}
	s.stored = st
	s.parts = append(s.parts, st)
	return nil
}

func (st *stored) claims() []controller.Place { return st.places }

func (*stored) shown(string, machine.Instant) []controller.Property { return nil }

func (st *stored) properties(out map[controller.Place]controller.WriteRule) {
	for _, p := range st.places {
		out[p] = controller.WriteRule{Class: controller.WriteStored}
	}
}

// sourced names the resources kept whole, by the controller that keeps them.
func (st *stored) sourced(id string) []profile.Sourced {
	var names []string
	for _, r := range st.resources {
		names = append(names, path.Base(r))
	}
	if len(names) == 0 {
		return nil
	}
	return []profile.Sourced{{Name: strings.ToUpper(id) + " settings stored", Value: strings.Join(names, ", ") +
		": every property but annotations and identity, stored as written", From: profile.Provisional}}
}
