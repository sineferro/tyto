// SPDX-License-Identifier: BSD-3-Clause

// Package layers holds the tests of what the linter cannot say of the module's layers: that a node reads each key of a family,
// and that only its own package names the program that runs a host. What a layer may import is in .golangci.yml. It has no code
// of its own.
package layers
