// SPDX-License-Identifier: BSD-3-Clause

// Package i2c plays the parts of a board that an emulated controller finds on its buses: a temperature sensor, an EEPROM, a
// register file, a real-time clock and PMBus power parts. Each answers the emulator's requests byte by byte, as the part's
// data sheet says, from values that were pushed to it, the clock from the time it asks for: a part never waits on anything of
// its own, because the emulator is held up until it answers.
package i2c
