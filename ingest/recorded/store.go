// SPDX-License-Identifier: BSD-3-Clause

// Package recorded is a capture as a node's controllers answer from it: the store the importer built, each record owned
// by one controller, and the sources, readers and pins the controllers read it through.
package recorded

import (
	"iter"

	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/redfish"
)

// Store is a capture's records as the importer holds them.
type Store interface {
	Resources() []importer.Resource
	Lent() iter.Seq[importer.Resource] // Resources, not copied, for a caller that changes nothing of them
	Resource(path string) (importer.Resource, bool)
	Failures() []importer.Resource
	Failure(path string) (importer.Resource, bool)
	Alias(path string) (string, bool)
	Query(path, query string) (importer.Resource, bool)
	Probes() []importer.Probe
	Queries() []importer.Resource
	Defects() map[string]redfish.Fault
}
