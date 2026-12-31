// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"strings"

	"github.com/sineferro/libhootl/encoding/jsondoc"
	"github.com/sineferro/libhootl/redfish/dmtf"
)

// odataType is the @odata.type body, a captured resource, names, without its "#"; "" for none.
func odataType(body []byte) string {
	var typ string
	if jsondoc.Get(body, "/@odata.type", &typ) != nil {
		return ""
	}
	return strings.TrimPrefix(typ, "#")
}

// takes says whether a client may write the property.
func (r WriteRule) takes() bool {
	return !r.ReadOnly && (r.Class == WriteStored || r.Class == WriteBound)
}

// keeps says whether the store holds a value of the property. What an action sets is the controller's to keep, though the DMTF
// has a client only read it.
func (r WriteRule) keeps() bool {
	return r.Class == WriteActed || r.Class == WriteStored && !r.ReadOnly
}

// over is r for the property at pointer of a resource of the type typ, an odataType. A property that the family names as one
// that a client may write takes the write. Any other is read-only where the DMTF marks it, or an object holding it, so.
func (r WriteRule) over(typ, pointer string) WriteRule {
	if !r.ReadOnly && (r.Whole || !r.takes()) {
		r.ReadOnly, _ = dmtf.ReadOnly(typ, pointer)
	}
	return r
}
