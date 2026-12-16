// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	jsonv2 "encoding/json/v2"
	"slices"

	"github.com/sineferro/tyto/internal/redfish"
)

// The bounds on what an action advertises: the bytes of an ActionInfo read, and the values one list holds.
const (
	maxActionInfo = 1 << 20
	maxAdvertised = 256
)

// Advertised are the values the action of the resource at owner, as src holds it, advertises for its parameter param, and
// whether it advertises any list: the inline AllowableValues annotation, and the AllowableValues the ActionInfo it links
// to lists for the parameter. Where both are given, a value either lists is advertised. A link to an ActionInfo the
// capture does not hold, or one that gives the parameter no list, advertises no list.
func Advertised(src Recorded, owner, action, param string) ([]string, bool) {
	res, ok := src.Captured(owner)
	if !ok || len(res.Body) > maxActionInfo {
		return nil, false
	}
	var out []string
	stated := false
	at := "/Actions/#" + action + "/"
	if span, err := redfish.Locate(res.Body, at+param+"@Redfish.AllowableValues"); err == nil {
		stated = true
		out = append(out, valuesIn(res.Body[span.Start:span.End])...)
	}
	var link string
	if span, err := redfish.Locate(res.Body, at+"@Redfish.ActionInfo"); err == nil &&
		jsonv2.Unmarshal(res.Body[span.Start:span.End], &link) == nil && link != "" {
		if vals, listed := infoValues(src, link, param); listed {
			stated = true
			out = append(out, vals...)
		}
	}
	slices.Sort(out)
	return slices.Compact(out), stated
}

// valuesIn are the values a list holds, none for one that is no list of text or holds past the bound, as for an
// ActionInfo's.
func valuesIn(list []byte) []string {
	var vals []string
	if jsonv2.Unmarshal(list, &vals) != nil || len(vals) > maxAdvertised {
		return nil
	}
	return vals
}

// infoValues are the values the ActionInfo at path, as src holds it, lists for param, and whether it lists any.
func infoValues(src Recorded, path, param string) ([]string, bool) {
	res, ok := src.Captured(path)
	if !ok || res.Status/100 != 2 || len(res.Body) > maxActionInfo {
		return nil, false
	}
	var info struct {
		Parameters []struct {
			Name            string
			AllowableValues []string
		}
	}
	if jsonv2.Unmarshal(res.Body, &info) != nil || len(info.Parameters) > maxAdvertised {
		return nil, false
	}
	for _, p := range info.Parameters {
		if p.Name == param && len(p.AllowableValues) > maxAdvertised {
			return nil, true
		}
		if p.Name == param {
			return p.AllowableValues, p.AllowableValues != nil
		}
	}
	return nil, false
}
