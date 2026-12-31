// SPDX-License-Identifier: BSD-3-Clause

package capability

import (
	"encoding/json"
	"net/http"
	"path"
	"slices"
	"strings"

	"github.com/sineferro/libhootl/encoding/jsondoc"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/profile"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
)

// stored is the stored-settings capability: properties of controller state with no machine effect, kept in the
// configuration store as written.
type stored struct {
	places    []controller.Place
	lists     []controller.Place        // those of places that hold lists of texts
	resources []string                  // the resources kept whole, sorted
	swept     map[controller.Place]bool // those of places that a pointer finds, in resources that the set names nowhere
	named     map[controller.Place]bool // those of places that a pointer finds
}

// kindName is the name the platform gives the kind of a value, "" for one it has none for.
func kindName(v []byte) string {
	if controller.JSONKind(v) == '[' {
		var texts []string
		if json.Unmarshal(v, &texts) != nil {
			return ""
		}
		return listOfTexts
	}
	return map[byte]string{'b': "boolean", '0': "number", '"': "string"}[controller.JSONKind(v)]
}

// listOfTexts is the platform's name of the kind that is no JSON kind.
const listOfTexts = "strings"

func buildStored(s *Set, b *building, caps platform.Capabilities) error {
	c := caps.StoredSettings
	st := &stored{swept: map[controller.Place]bool{}, named: map[controller.Place]bool{}}
	for _, r := range c.Resources {
		at, err := b.resolved(r)
		if err != nil {
			return err
		}
		res, ok := b.ctx.Source.Captured(at)
		if !ok || platform.NotSettings(at) || res.Status/100 != 2 || len(res.Body) > maxBody {
			return ErrConfig
		}
		ms, err := jsondoc.Members(res.Body)
		if err != nil || len(ms) > maxMembers {
			return ErrConfig
		}
		for _, mb := range ms {
			var name string
			if json.Unmarshal(res.Body[mb.Key.Start:mb.Key.End], &name) != nil {
				return ErrConfig
			}
			if platform.Unstored(jsondoc.Pointer(name)) {
				continue
			}
			st.places = append(st.places, controller.Place{Path: at, Pointer: jsondoc.Pointer(name)})
			if !slices.Contains(st.resources, at) {
				st.resources = append(st.resources, at)
			}
		}
	}
	slices.Sort(st.resources)
	for _, p := range c.Pointers {
		found, patched := false, false
		for _, at := range b.ctx.Paths {
			res, ok := b.ctx.Source.Captured(at)
			if !ok || platform.NotSettings(at) || res.Status/100 != 2 || len(res.Body) > maxBody {
				continue
			}
			if v, err := jsondoc.Locate(res.Body, p.Pointer); err == nil && kindName(res.Body[v.Start:v.End]) == p.Kind {
				pl := controller.Place{Path: at, Pointer: p.Pointer}
				st.places, st.named[pl] = append(st.places, pl), true
				found, patched = true, patched || controller.Allows(res.Header, http.MethodPatch)
				st.swept[pl] = !slices.Contains(st.resources, at)
				if p.Kind == listOfTexts {
					st.lists = append(st.lists, pl)
				}
			}
		}
		if found && !patched {
			s.remarks = append(s.remarks, "keeps "+p.Pointer+", and the capture gives no resource that holds it an Allow with "+
				"PATCH, so that every PATCH of it is answered 405: add PATCH to the Allow of each resource that takes one "+
				"in the capture")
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
		out[p] = controller.WriteRule{Class: controller.WriteStored, Whole: !st.named[p]}
	}
	for _, p := range st.lists {
		out[p] = controller.WriteRule{Class: controller.WriteStored, Strings: true}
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
		": every property but annotations, identity and what the DMTF has read-only, stored as written",
		From: profile.Provisional}}
}
