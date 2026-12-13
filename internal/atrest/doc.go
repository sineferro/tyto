// SPDX-License-Identifier: BSD-3-Clause

// Package atrest opens output directories and reads operator-named files with at-rest protections.
//
// Open makes a new directory private to its owner where git ignores it, refusing a path a work tree would track, and
// WriteFile never overwrites. ReadRegular and ReadFile read only regular files under a byte bound, never wait on a FIFO
// and return errors that do not name the file. Lock takes a directory lock that never waits on a live holder.
package atrest
