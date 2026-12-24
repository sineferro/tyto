// SPDX-License-Identifier: BSD-3-Clause

package ipmi

// SensorID names a sensor of the managed system's controller.
type SensorID struct{ LUN, Number uint8 }
