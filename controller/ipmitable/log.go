// SPDX-License-Identifier: BSD-3-Clause

package ipmitable

import (
	"time"

	"github.com/sineferro/tyto/internal/ipmi/sel"
)

// EventLogInfo is what Get SEL Info tells of a log.
type EventLogInfo struct {
	Entries int // its records
	// Added and Erased are when a record was last added and the log last cleared, zero where it is not known.
	Added, Erased time.Time
	Overflow      bool // the log has dropped an event since it was last cleared, as it was full
}

// EventLog is a system event log as it was at one instant.
type EventLog interface {
	Info() EventLogInfo
	// Entry is the record of an id, with the id of the one after it, or FirstEvent or LastEvent. Next is LastEvent for the
	// last one.
	Entry(id uint16) (r sel.Record, next uint16, ok bool)
}

// The ids that name a record by its place.
const (
	FirstEvent uint16 = 0
	LastEvent  uint16 = 0xffff
)
