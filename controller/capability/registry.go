// SPDX-License-Identifier: BSD-3-Clause

package capability

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"github.com/sineferro/tyto/controller"
)

// The most attributes a registry describes, and values an enumeration of it lists, that the settings are judged by.
const (
	maxRegistered = maxMembers * 16
	maxRegValues  = 256
)

// attribute is one setting as a captured attribute registry describes it.
type attribute struct {
	kind     string // its registry type: Enumeration, String, Integer, Boolean or Password
	readOnly bool
	lo, hi   *int64 // an integer's bounds, where given
	values   []string
}

// registry is the attribute registry a capture holds for settings that name it, read from where the registry file of
// that name locates it, and where that is; nil where the capture holds none, or none it can read whole, with where it
// was sought, or "" where the settings name none.
func registry(src controller.Recorded, settings []byte) (map[string]attribute, string) {
	var named struct{ AttributeRegistry string }
	if json.Unmarshal(settings, &named) != nil || named.AttributeRegistry == "" ||
		strings.ContainsAny(named.AttributeRegistry, "/?#") {
		return nil, ""
	}
	var file struct{ Location []location }
	at := "/redfish/v1/Registries/" + named.AttributeRegistry
	if !body(src, at, &file) {
		return nil, at
	}
	if i := slices.IndexFunc(file.Location, func(l location) bool { return l.URI != "" }); i >= 0 {
		at = file.Location[i].URI
	} else {
		return nil, at
	}
	var doc struct {
		RegistryEntries struct {
			Attributes []struct {
				AttributeName, Type    string
				ReadOnly               bool
				LowerBound, UpperBound *int64
				Value                  []struct{ ValueName string }
			}
		}
	}
	if !body(src, at, &doc) || len(doc.RegistryEntries.Attributes) > maxRegistered {
		return nil, at
	}
	out := map[string]attribute{}
	for _, e := range doc.RegistryEntries.Attributes {
		if _, twice := out[e.AttributeName]; twice || e.AttributeName == "" || len(e.Value) > maxRegValues {
			return nil, at
		}
		a := attribute{kind: e.Type, readOnly: e.ReadOnly, lo: e.LowerBound, hi: e.UpperBound}
		for _, v := range e.Value {
			a.values = append(a.values, v.ValueName)
		}
		out[e.AttributeName] = a
	}
	return out, at
}

// location is where a registry file says its registry is served.
type location struct {
	URI string `json:"Uri"`
}

// judge is a value of the attribute as its registry type takes it: an enumeration one of its values, an integer within
// its bounds, and a number or a boolean its own kind or a string that reads as one. Unjudged for a type it does not
// know, and an enumeration that lists no values, which leave the value to the captured kind.
func (a attribute) judge(v json.RawMessage) controller.Verdict {
	var s string
	isString := v[0] == '"' && json.Unmarshal(v, &s) == nil
	switch a.kind {
	case "Enumeration":
		if len(a.values) == 0 {
			return controller.Unjudged
		}
		return in(v, a.values)
	case "String", "Password":
		if !isString {
			return controller.TypeError
		}
		return controller.Passed
	case "Boolean":
		if controller.JSONKind(v) == 'b' || isString && (s == "true" || s == "false") {
			return controller.Passed
		}
		return controller.TypeError
	case "Integer":
		text := string(v)
		if isString {
			text = s
		}
		n, err := strconv.ParseInt(text, 10, 64)
		switch {
		case err != nil:
			return controller.TypeError
		case a.lo != nil && n < *a.lo, a.hi != nil && n > *a.hi:
			return controller.NotInList
		}
		return controller.Passed
	}
	return controller.Unjudged
}
