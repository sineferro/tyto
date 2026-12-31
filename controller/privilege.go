// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	jsonv2 "encoding/json/v2"
	"errors"
	"net/http"
	"slices"
	"strings"
)

const (
	accountService = "/redfish/v1/AccountService"
	maxPrivileges  = 1 << 20 // the most bytes of a captured body the controller reads for its rules
	maxMappings    = 1024    // the most entities, and the most targets of one entity's overrides, a map holds
)

var errCaptured = errors.New("controller: a captured body it cannot read strictly")

// strictly reads a captured body into v, as every reader of a body does: within maxPrivileges, each name once and
// matched with case.
func strictly(body []byte, v any) error {
	if len(body) > maxPrivileges {
		return errCaptured
	}
	return jsonv2.Unmarshal(body, v)
}

// The privileges of the roles a family predefines, where the capture holds none of a role's own.
var predefined = map[string][]string{
	administrator: {"Login", "ConfigureManager", "ConfigureUsers", "ConfigureSelf", "ConfigureComponents"},
	"Operator":    {"Login", "ConfigureSelf", "ConfigureComponents"},
	"ReadOnly":    {"Login", "ConfigureSelf"},
}

// operations are, by method, the privilege sets that allow it: any one set, each privilege of it.
type operations map[string][][]string

// privileges are what the captured privilege map says each write needs: the operations by entity, and the
// overrides of each entity's named targets. A nil value says nothing, and the family's default decides.
type privileges struct {
	entities  map[string]operations
	overrides map[string][]override
	roles     string // the path of the role collection
}

type override struct {
	targets [][]string // each target's path segments, "{...}" matching any one
	ops     operations
}

type mapFile struct {
	Mappings []struct {
		Entity               string  `json:"Entity"`
		OperationMap         opsFile `json:"OperationMap"`
		ResourceURIOverrides []struct {
			OperationMap opsFile  `json:"OperationMap"`
			Targets      []string `json:"Targets"`
		} `json:"ResourceURIOverrides"`
	} `json:"Mappings"`
}

type opsFile map[string][]struct {
	Privilege []string `json:"Privilege"`
}

func (o opsFile) read() operations {
	out := operations{}
	for method, sets := range o {
		for _, set := range sets {
			out[strings.ToUpper(method)] = append(out[strings.ToUpper(method)], set.Privilege)
		}
	}
	return out
}

// readPrivileges is the privilege map src's account service names, or nil for one it does not hold whole.
func readPrivileges(src Recorded) *privileges {
	svc, ok := src.Captured(accountService)
	var links struct {
		Map struct {
			ID string `json:"@odata.id"`
		} `json:"PrivilegeMap"`
		Roles struct {
			ID string `json:"@odata.id"`
		} `json:"Roles"`
	}
	if !ok || strictly(svc.Body, &links) != nil || links.Map.ID == "" {
		return nil
	}
	res, ok := src.Captured(links.Map.ID)
	var f mapFile
	if !ok || res.Status/100 != 2 || strictly(res.Body, &f) != nil ||
		len(f.Mappings) > maxMappings {
		return nil
	}
	p := &privileges{entities: map[string]operations{}, overrides: map[string][]override{},
		roles: strings.TrimSuffix(links.Roles.ID, "/")}
	if p.roles == "" {
		p.roles = accountService + "/Roles"
	}
	for _, m := range f.Mappings {
		if m.Entity == "" || len(m.ResourceURIOverrides) > maxMappings {
			return nil
		}
		p.entities[m.Entity] = m.OperationMap.read()
		for _, o := range m.ResourceURIOverrides {
			if len(o.Targets) > maxMappings {
				return nil
			}
			ov := override{ops: o.OperationMap.read()}
			for _, t := range o.Targets {
				ov.targets = append(ov.targets, strings.Split(strings.Trim(t, "/"), "/"))
			}
			p.overrides[m.Entity] = append(p.overrides[m.Entity], ov)
		}
	}
	return p
}

// matches says whether path stands at target, segment by segment.
func matches(target []string, path string) bool {
	segs := strings.Split(strings.Trim(path, "/"), "/")
	if len(segs) != len(target) {
		return false
	}
	for i, t := range target {
		wild := strings.HasPrefix(t, "{") && strings.HasSuffix(t, "}")
		if segs[i] == "" || !wild && t != segs[i] {
			return false
		}
	}
	return true
}

// needs is what the map says a write by method to path, a resource of entity, needs; false where it says nothing.
func (p *privileges) needs(entity, method, path string) ([][]string, bool) {
	for _, o := range p.overrides[entity] {
		if sets, ok := o.ops[method]; ok && slices.ContainsFunc(o.targets, func(t []string) bool {
			return matches(t, path)
		}) {
			return sets, true
		}
	}
	sets, ok := p.entities[entity][method]
	return sets, ok
}

// needed is what a write by method to path, a resource of entity, needs: what the map says, or def where it says nothing
// or names no privilege a session must hold.
func (s *Sim) needed(entity, method, path string, def [][]string) [][]string {
	if s.priv == nil {
		return def
	}
	sets, ok := s.priv.needs(entity, method, path)
	if !ok || slices.ContainsFunc(sets, func(set []string) bool { return slices.Contains(set, "NoAuth") }) {
		return def
	}
	return sets
}

// mayEnd says whether role may end the session of another account at path. ConfigureSelf, which the DMTF's base map names
// too, grants a session's own account alone.
func (s *Sim) mayEnd(role, path string) bool {
	sets := s.needed("Session", http.MethodDelete, path, [][]string{{"ConfigureManager"}})
	return satisfied(others(sets), s.held(role))
}

// others is sets without those that grant an account only itself.
func others(sets [][]string) [][]string {
	return slices.DeleteFunc(slices.Clone(sets), func(set []string) bool { return slices.Contains(set, "ConfigureSelf") })
}

// entity is the type of the resource a write to path reaches, an action's owner's, as its @odata.type names it.
func (s *Sim) entity(path string) string {
	owner, _, _ := strings.Cut(path, "/Actions/")
	res, ok := s.src.Captured(owner)
	if !ok {
		return ""
	}
	typ := odataType(res.Body)
	return typ[strings.LastIndexByte(typ, '.')+1:]
}

// held is the privileges role holds: those its captured role resource assigns, else the family's predefined ones.
func (s *Sim) held(role string) []string {
	res, ok := s.src.Captured(s.roles + "/" + role)
	var r struct {
		Assigned []string `json:"AssignedPrivileges"`
		Oem      []string `json:"OemPrivileges"`
	}
	if !ok || res.Status/100 != 2 || strictly(res.Body, &r) != nil {
		return predefined[role]
	}
	return append(r.Assigned, r.Oem...)
}

// guarded are the services whose writes need one privilege where the map says nothing of them, the one the DMTF's
// base map names: the settings they hold govern every account and session.
var guarded = map[string]string{accountService: "ConfigureUsers", servicePath: "ConfigureManager"}

// may says whether role may make the write r, as the captured privilege map says. Where the map says nothing of it,
// or names no privilege a session must hold, the write needs the privilege guarded names for its service, and
// elsewhere the family's default decides: the roles known to hold a write privilege. ConfigureSelf grants a session
// its own account only, which no resource here is; ConfigureUsers manages any account.
func (s *Sim) may(role string, r *Request) bool {
	byDefault := func() bool {
		if need, ok := guarded[r.Path]; ok {
			return slices.Contains(s.held(role), need)
		}
		return writers[role]
	}
	if s.priv == nil {
		return byDefault()
	}
	entity := s.entity(r.Path)
	sets, ok := s.priv.needs(entity, r.Method, r.Path)
	if !ok || slices.ContainsFunc(sets, func(set []string) bool { return slices.Contains(set, "NoAuth") }) {
		return byDefault()
	}
	held := s.held(role)
	if entity == "ManagerAccount" && slices.Contains(held, "ConfigureUsers") {
		return true
	}
	return slices.ContainsFunc(sets, func(set []string) bool {
		return len(set) > 0 && !slices.Contains(set, "ConfigureSelf") &&
			!slices.ContainsFunc(set, func(p string) bool { return !slices.Contains(held, p) })
	})
}
