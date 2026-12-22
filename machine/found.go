// SPDX-License-Identifier: BSD-3-Clause

package machine

// Found is what a part's own reader found in its flash, as a controller that holds the chip tells it: the version the
// image there gives, or with Valid unset no image the part would run, and then no version. It lands in the active slot as
// any change of image does; an image that is not valid leaves the slot the version it had, read as failed. Rewritten says
// the flash holds other bytes than when its reader last looked: what it kept of the host's settings is gone, whatever it
// now holds.
type Found struct {
	Component, Firmware, Version string
	Valid, Rewritten             bool
}

func (Found) act() {}
