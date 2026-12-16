// SPDX-License-Identifier: BSD-3-Clause

package platform

// SetLimits sets the read limits until the function it returns restores them.
func SetLimits(file, total, files, width, nodes int) func() {
	f, t, n, w, d := maxFile, maxTotal, maxFiles, maxWidth, maxNodes
	maxFile, maxTotal, maxFiles, maxWidth, maxNodes = file, total, files, width, nodes
	return func() { maxFile, maxTotal, maxFiles, maxWidth, maxNodes = f, t, n, w, d }
}

// SetFileNodes sets the most nodes of one file until the function it returns restores it.
func SetFileNodes(n int) func() {
	was := maxFileNodes
	maxFileNodes = n
	return func() { maxFileNodes = was }
}

// SetEntries sets the most entries a tree holds until the function it returns restores it.
func SetEntries(n int) func() {
	was := maxEntries
	maxEntries = n
	return func() { maxEntries = was }
}
