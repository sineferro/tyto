// SPDX-License-Identifier: BSD-3-Clause

// Package emutest holds what the tests of an emulated controller share: a small firmware image and an emulation file that
// runs it.
package emutest

// Image is a firmware image of 3 KiB with no blank byte in it.
func Image() []byte {
	b := make([]byte, 3<<10)
	for i := range b {
		b[i] = byte(i%250 + 1)
	}
	return b
}

// Recipe is an emulation file of a controller at the level L1 that lists the image of the SHA-256 listed: two flashes, the
// first with the environment in its middle, and two network ports, the environment taking the address of each.
func Recipe(listed string) string {
	return "apiVersion: roost/v1\nkind: Emulation\nrecipes:\n  - levels: [L1]\n    images: [{sha256: " + listed + "}]\n" +
		"    machine: {type: ast2600-evb}\n    storage:\n" +
		"      - {as: flash, size: 32KiB, pieces: [{at: 4KiB}, {at: 0, length: 1KiB}]}\n" +
		"      - {as: flash, index: 2, size: 8KiB}\n" +
		"    environment:\n      at: 16KiB\n      size: 4KiB\n" +
		"      set: {bootcmd: \"run x\", ethaddr: {mac: eth0}, eth1addr: {mac: eth1}}\n" +
		"    network: [{port: eth0, serves: true}, {port: eth1}]\n    ready: {within: 3m}\n"
}
