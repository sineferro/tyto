// SPDX-License-Identifier: BSD-3-Clause

package ipmitable

// What ipmi.LANProgress may be set to. A commit ends no setting.
const (
	LANComplete  byte = 0
	LANSetting   byte = 1
	LANCommitted byte = 2
)

// LANParameter is the data of a parameter, and whether a Set may change it.
type LANParameter struct {
	Data     []byte
	Settable bool
}

// LANParameters are parameters by their numbers.
type LANParameters map[uint8]LANParameter
