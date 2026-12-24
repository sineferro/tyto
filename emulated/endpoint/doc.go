// SPDX-License-Identifier: BSD-3-Clause

// Package endpoint plays a PLDM firmware device with one component behind a controller's I2C bus: the target that takes the
// controller's block writes, the answers in MCTP control, PLDM base and firmware update, the image it pulls, which it counts
// and hashes and never keeps, and the frames it writes back as a controller of the bus. It reads the part it stands for
// from the machine and asks the machine to write an image; it changes nothing else. Every input is bounded, what it drops is
// counted by class and logged once, and errors are fixed words that quote none of the bytes.
package endpoint
