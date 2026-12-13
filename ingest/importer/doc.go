// SPDX-License-Identifier: BSD-3-Clause

// Package importer reads capture directories, and records held in memory, into an immutable store, refusing input
// that carries the UNSANITIZED marker.
//
// The marker check guards against mistakes, not against a local writer, who could remove the marker. Give an input
// by its own path, not through a symlink or a directory another writer may rename while it is read.
package importer
