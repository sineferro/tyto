// SPDX-License-Identifier: BSD-3-Clause

package profile

import (
	"time"
)

// Refusal is a fixed answer a controller gives to a query it does not serve.
type Refusal struct {
	Status  int    `yaml:"status,omitempty"`
	Form    Form   `yaml:"form,omitempty"`      // the body's: the not-found page, none, or a Redfish error object
	Message string `yaml:"messageId,omitempty"` // a Redfish body's message id, without its registry prefix
	// Location is a redirect's scheme: the target it names is the request's host, path in its slash form, and query.
	Location string `yaml:"location,omitempty"`
}

// Support is how a controller takes one query parameter.
type Support int

const (
	Refused Support = iota + 1 // answered with the rule's refusal
	Served                     // honoured
	Ignored                    // answered as if it were not there
)

// Rule is how a controller answers one query parameter.
type Rule struct {
	Support Support `yaml:"support,omitempty"`
	Most    int     `yaml:"most,omitempty"`    // for a parameter that takes a count, the largest one served; zero bounds nothing
	Paths   bool    `yaml:"paths,omitempty"`   // $select names properties within properties, a/b, as well as top-level ones
	Refusal Refusal `yaml:"refusal,omitempty"` // the answer when the parameter is refused, or on a target it does not apply to
}

// Expansion is how a controller answers $expand on one type of resource.
type Expansion struct {
	Levels  int     `yaml:"levels,omitempty"`  // the deepest $levels expanded; zero expands nothing
	Refusal Refusal `yaml:"refusal,omitempty"` // the answer to an expand it does not serve
	// Checked serves the expand only where every expand of the type the capture holds of this controller is
	// rebuilt from its bodies, and every body it inlines is captured.
	Checked bool `yaml:"checked,omitempty"`
}

// Queries are how one controller answers query parameters. Resource types are named as a body's @odata.type
// names them, without the namespace's version: "PortCollection", "Processor".
type Queries struct {
	// a non-zero status answers every query so, for a level that reads none
	All Value[Refusal] `yaml:"all,omitempty" sourced:"every query,omitzero"`
	// how long the All answer takes, on the node clock
	AllAfter Value[time.Duration] `yaml:"allAfter,omitempty" sourced:"every query answered after,omitzero"`
	// by resource type; "" for every type not named
	Expand map[string]Value[Expansion] `yaml:"expand,omitempty" sourced:"expand levels of {key},empty=any other type"`
	// members per page, by collection type; a type not named is not paged
	PerPage map[string]Value[int] `yaml:"perPage,omitempty" sourced:"page size of {key}"`
	Select  Value[Rule]           `yaml:"select,omitempty" sourced:"select"`
	TopSkip Value[Rule]           `yaml:"topSkip,omitempty" sourced:"top and skip"`
	Only    Value[Rule]           `yaml:"only,omitempty" sourced:"only"`
	// a $ parameter the family does not take
	Unknown Value[Refusal] `yaml:"unknown,omitempty" sourced:"unknown parameter,omitzero"`
	// a parameter whose value cannot be read
	Malformed Value[Refusal] `yaml:"malformed,omitempty" sourced:"malformed parameter,omitzero"`
	// a count past its rule's Most
	Range Value[Refusal] `yaml:"range,omitempty" sourced:"count out of range,omitzero"`
	// Combination answers parameters the family takes only alone: $expand with $select, or only with anything.
	Combination Value[Refusal] `yaml:"combination,omitempty" sourced:"combination of parameters,omitzero"`
}

// String is the support as a family file names it.
func (s Support) String() string {
	switch s {
	case Refused:
		return "refused"
	case Served:
		return "served"
	case Ignored:
		return "ignored"
	}
	return "none"
}
