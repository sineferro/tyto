// SPDX-License-Identifier: BSD-3-Clause

package ipmi

// SensorID names a sensor of the managed system's controller.
type SensorID struct{ LUN, Number uint8 }

// SensorReading is what a sensor reads.
type SensorReading struct {
	Raw uint8
	// States are the states asserted, by their bits. Of a sensor with thresholds they are its comparison status.
	States uint16
	Valid  bool // else the sensor has no reading now, and the rest is zero
}

// SensorReadings are the readings of one instant. Nothing in one changes.
type SensorReadings map[SensorID]SensorReading
