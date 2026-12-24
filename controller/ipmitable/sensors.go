// SPDX-License-Identifier: BSD-3-Clause

package ipmitable

import "github.com/sineferro/tyto/internal/ipmi"

// SensorReading is what a sensor reads.
type SensorReading struct {
	Raw uint8
	// States are the states asserted, by their bits. Of a sensor with thresholds they are its comparison status.
	States uint16
	Valid  bool // else the sensor has no reading now, and the rest is zero
}

// SensorReadings are the readings of one instant. Nothing in one changes.
type SensorReadings map[ipmi.SensorID]SensorReading
