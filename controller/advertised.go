// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"slices"
	"strings"

	"github.com/sineferro/roost/redfish"
	"github.com/sineferro/roost/redfish/rfbody"
	"github.com/sineferro/roost/wire"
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
	if span, err := rfbody.Locate(res.Body, at+param+"@Redfish.AllowableValues"); err == nil {
		stated = true
		out = append(out, valuesIn(res.Body[span.Start:span.End])...)
	}
	var link string
	if span, err := rfbody.Locate(res.Body, at+"@Redfish.ActionInfo"); err == nil &&
		jsonv2.Unmarshal(res.Body[span.Start:span.End], &link) == nil && link != "" {
		if vals, listed := infoValues(src, link, param); listed {
			stated = true
			out = append(out, vals...)
		}
	}
	slices.Sort(out)
	return slices.Compact(out), stated
}

// TakesImages says whether path, as src holds the update service, is where it takes an image or the address of one, which no
// other code of the controller is asked about.
func TakesImages(src Recorded, path string) bool {
	u := uploadsOf(src)
	return path != "" && (path == u.push || path == u.form || path == u.simple)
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

// Allows says whether the Allow of the headers h lists method; headers with no Allow list none.
func Allows(h []wire.Header, method string) bool {
	for _, x := range h {
		if strings.EqualFold(x.Name, "Allow") {
			for m := range strings.SplitSeq(x.Value, ",") {
				if strings.TrimSpace(m) == method {
					return true
				}
			}
		}
	}
	return false
}

// advertised says whether the resource owning the action at path advertises it at path.
func (s *Sim) advertised(path string) bool {
	owner, act, _ := strings.Cut(path, "/Actions/")
	tokens := []string{"Actions"}
	if oem, ok := strings.CutPrefix(act, "Oem/"); ok {
		tokens, act = append(tokens, "Oem"), oem
	}
	res, _ := s.src.Captured(owner)
	span, err := rfbody.Locate(res.Body, redfish.Pointer(append(tokens, "#"+act, "target")...))
	var target string
	return err == nil && json.Unmarshal(res.Body[span.Start:span.End], &target) == nil && target == path
}
