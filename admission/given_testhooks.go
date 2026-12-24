// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package admission

import (
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/ingest/importer"
)

// Given are the parts of a resolution that a test holds already: a capture imported, the families it is served on, which
// are tyto's own where there are none, and the platform it is modelled on.
type Given struct {
	Store    *importer.Store
	Report   importer.Report
	Table    profile.Table
	Platform *platform.Platform
	Pin      bool
}

// Assembled is the resolution of g, its profile selected and its relays listed as Resolve does.
func Assembled(g Given) (*Resolved, error) {
	if len(g.Table.Defaults) == 0 {
		var err error
		if g.Table, err = profile.Families(); err != nil {
			return nil, refuse(KindRoost, "families", err)
		}
	}
	return assemble(g.Table, g.Store, g.Report, g.Platform, "", g.Pin)
}
