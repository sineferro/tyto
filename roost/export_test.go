// SPDX-License-Identifier: BSD-3-Clause

package roost

// SetPlatformBytes sets the bytes a check reads of every platform tree in all, until the function it returns
// restores it.
func SetPlatformBytes(n int) func() {
	was := maxPlatformBytes
	maxPlatformBytes = n
	return func() { maxPlatformBytes = was }
}

// SetMaxVariants sets the variants a check takes of every machine of a roost in all, until the function it returns
// restores it.
func SetMaxVariants(n int) func() {
	was := maxVariants
	maxVariants = n
	return func() { maxVariants = was }
}

// ResourcePathOK is the check of a path a machine holds.
var ResourcePathOK = resourcePathOK

// SetGoldenLimits sets the bytes of one golden, the goldens of a roost and the bytes of them all, until the function it
// returns restores them.
func SetGoldenLimits(file, count, total int) func() {
	f, c, n := maxGolden, maxGoldens, maxGoldenTotal
	maxGolden, maxGoldens, maxGoldenTotal = file, count, total
	return func() { maxGolden, maxGoldens, maxGoldenTotal = f, c, n }
}

// SetRoostNodes sets the budget of nodes each kind of a roost's files shares, until the function it returns restores it.
func SetRoostNodes(n int) func() {
	was := maxRoostNodes
	maxRoostNodes = n
	return func() { maxRoostNodes = was }
}
