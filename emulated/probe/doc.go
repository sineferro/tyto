// SPDX-License-Identifier: BSD-3-Clause

// Package probe boots a controller's firmware image in an emulator, with no machine behind it, and reports what the image
// wanted: how far it booted, the units that failed, the GPIO lines it did not find, the pins it drove and the I2C addresses
// nothing answered. It also writes an emulation file as far as that tells. A report names what the console printed in those
// places only, each name cut to printable ASCII and bounded in length and number; nothing else of the console is in it.
package probe
