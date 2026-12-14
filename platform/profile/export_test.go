// SPDX-License-Identifier: BSD-3-Clause

package profile

// SetDecoded sets the nodes one load decodes from the directories it is given, until the function it returns
// restores it.
func SetDecoded(nodes int) func() {
	was := maxDecoded
	maxDecoded = nodes
	return func() { maxDecoded = was }
}

// SetFile sets the bytes of one family file, until the function it returns restores it.
func SetFile(n int) func() {
	was := maxFile
	maxFile = n
	return func() { maxFile = was }
}
