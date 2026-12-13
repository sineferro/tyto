// SPDX-License-Identifier: BSD-3-Clause

// Package recorded is a capture as a node's controllers answer from it: the store the importer built, each record owned
// by one controller, and the sources, readers and pins the controllers read it through.
package recorded

import (
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/redfish"
)

// Store is a capture's records as the importer holds them.
type Store interface {
	Resources() []importer.Resource
	Resource(path string) (importer.Resource, bool)
	Failures() []importer.Resource
	Failure(path string) (importer.Resource, bool)
	Alias(path string) (string, bool)
	Query(path, query string) (importer.Resource, bool)
	Probes() []importer.Probe
	Queries() []importer.Resource
	Defects() map[string]redfish.Fault
}
