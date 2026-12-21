// SPDX-License-Identifier: BSD-3-Clause

package capability

import (
	"maps"
	"slices"
)

// BuilderNames are the capabilities that have a builder, sorted.
func BuilderNames() []string { return slices.Sorted(maps.Keys(builders)) }

// DropBuilder removes the builder of name until the function it returns restores it.
func DropBuilder(name string) func() {
	b := builders[name]
	delete(builders, name)
	return func() { builders[name] = b }
}

// The defaults of an update service.
const (
	DefaultMaxImage       = defaultMaxImage
	DefaultFetchLimit     = defaultFetchLimit
	DefaultTaskCollection = defaultTaskCollection
	DefaultTaskType       = defaultTaskType
)
