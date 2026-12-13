// SPDX-License-Identifier: BSD-3-Clause

// Package build makes the Redfish tree a machine describes: each resource's body by its DMTF schema, collections,
// each controller's encoding and ETag, and the answer forms its BMC writes, headers, errors and queries alike. It
// holds no machine's values: they come from the machine.
package build

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/roost"
)

// Tree is a machine's resources as its BMC holds them: each body as its controller writes it, and the failures it
// answers.
type Tree struct {
	m       *roost.Expanded
	Files   map[string][]byte
	res     map[string]*roost.Served
	Failing []Failure
}

// Failure is a path answered with an error, in an error form.
type Failure struct {
	Path   string
	Status int
	Kind   string
	Body   []byte
}

// New builds the tree of an expanded machine.
func New(x *roost.Expanded) (*Tree, error) {
	t := &Tree{m: x, Files: map[string][]byte{}, res: map[string]*roost.Served{}}
	for _, r := range x.Serve() {
		t.Files[r.Path], t.res[r.Path] = r.Body, &r
	}
	for _, f := range x.Failures {
		b := []byte(f.Body)
		if f.Error != nil {
			var err error
			if b, err = t.errorObject(f.Error, ""); err != nil {
				return nil, err
			}
		}
		t.Failing = append(t.Failing, Failure{Path: f.Path, Status: f.Status, Kind: f.Kind, Body: b})
	}
	// The answers the BMC makes as it is asked are made once here, so a machine that names no message is refused now.
	for _, a := range []*roost.Answer{x.Answers.Unauthorized, x.Answers.Top} {
		if a != nil && a.Error != nil {
			if _, err := t.errorObject(a.Error, ""); err != nil {
				return nil, err
			}
		}
	}
	return t, nil
}

// PlatformID is the platform id a capture of the tree records.
func (t *Tree) PlatformID() string { return t.m.PlatformID }

// Ref is a reference to a resource.
func Ref(p string) roost.Object { return roost.Object{{Name: "@odata.id", Value: p}} }

// Shut is the tree with the host off: the dark controllers' resources gone, each that another controller's body links
// answering in the host-off error form with body, and the host-off edits made to what still answers.
func (t *Tree) Shut(body []byte) error {
	h := t.m.HostOff
	if h == nil {
		return errors.New("build: the machine has no host-off form")
	}
	linked := map[string]bool{}
	for p, b := range t.Files {
		if r := t.res[p]; slices.Contains(h.Dark, r.Style) || r.Obj == nil {
			continue
		}
		links, err := redfish.Links(b)
		if err != nil {
			return err
		}
		for _, l := range links {
			linked[l.Raw] = true
		}
	}
	for _, p := range slices.Sorted(maps.Keys(t.Files)) {
		if !slices.Contains(h.Dark, t.res[p].Style) {
			continue
		}
		delete(t.Files, p)
		delete(t.res, p)
		if linked[p] {
			t.Failing = append(t.Failing, Failure{Path: p, Status: h.Status, Kind: h.Form, Body: body})
		}
	}
	for _, e := range t.m.Edits {
		r := t.res[e.Path]
		if r == nil || r.Obj == nil {
			return errors.New("build: a host-off edit of a resource that does not answer with JSON")
		}
		obj, err := set(r.Obj, e.Pointer, e.Value)
		if err != nil {
			return err
		}
		r.Obj = obj.(roost.Object)
		t.Files[e.Path] = roost.Encode(r.Obj, t.m.Styles[r.Style])
	}
	return nil
}

// set is v with the value at pointer replaced, the rest shared.
func set(v any, pointer string, to any) (any, error) {
	if pointer == "" {
		return to, nil
	}
	if pointer[0] != '/' {
		return nil, errors.New("build: a host-off edit at a pointer that is not one")
	}
	step, rest, deeper := strings.Cut(pointer[1:], "/")
	step = redfish.Unescape(step)
	if deeper {
		rest = "/" + rest
	}
	switch v := v.(type) {
	case roost.Object:
		for i, m := range v {
			if m.Name == step {
				inner, err := set(m.Value, rest, to)
				out := slices.Clone(v)
				out[i].Value = inner
				return out, err
			}
		}
	case []any:
		var i int
		if _, err := fmt.Sscan(step, &i); err == nil && i >= 0 && i < len(v) && fmt.Sprint(i) == step {
			inner, err := set(v[i], rest, to)
			out := slices.Clone(v)
			out[i] = inner
			return out, err
		}
	}
	return nil, errors.New("build: a host-off edit at a pointer the body does not have")
}

// describedBy is the Link a body's schema is described by, or the service's metadata for a body of no type.
func describedBy(body []byte) string {
	var v struct {
		Type string `json:"@odata.type"`
	}
	_ = json.Unmarshal(body, &v) // a body with no type is described by the service's metadata
	name := strings.TrimPrefix(v.Type, "#")
	if i := strings.LastIndex(name, "."); i > 0 {
		name = name[:i]
	}
	if name == "" {
		return "</redfish/v1/$metadata>; rel=describedby"
	}
	return "<https://redfish.dmtf.org/schemas/v1/" + name + ".json>; rel=describedby"
}
