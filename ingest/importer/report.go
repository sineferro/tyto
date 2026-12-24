// SPDX-License-Identifier: BSD-3-Clause

package importer

import (
	"time"

	"github.com/sineferro/roost/format/capdir"
	"github.com/sineferro/roost/redfish"
)

// WarningKind is what a warning reports.
type WarningKind int

const (
	LabelDisagrees WarningKind = iota + 1 // the operator's label names another platform than the bodies
	NoKey                                 // the bodies give no platform key
	Incomplete                            // the capture stopped before it was complete
)

// Warning is one import warning. Label is set only when the label has a token's shape; Stop is a capture directory's
// stop, one of the format's words, empty when it records none.
type Warning struct {
	Kind  WarningKind
	Label string
	Key   Key
	Stop  capdir.Stop
}

// String is the warning in fixed words, naming only the label and the key's parts.
func (w Warning) String() string {
	switch w.Kind {
	case NoKey:
		return "importer: the bodies give no platform key"
	case Incomplete:
		if w.Stop == "" {
			return "importer: the capture records no stop, so may not be complete"
		}
		return "importer: the capture stopped before it was complete, at stop " + string(w.Stop)
	case LabelDisagrees:
		label := "the label, which is not shown,"
		if w.Label != "" {
			label = "the label " + w.Label
		}
		return "importer: " + label + " names another platform than the bodies, which give model " + w.Key.Model +
			", board " + w.Key.Board + ", image family " + w.Key.Line + ", channel " + w.Key.Channel +
			" and version " + w.Key.Version
	}
	return ""
}

// Report is what an import found that is not the store.
type Report struct {
	Warnings []Warning
	Unknown  int         // 2xx answers kept, resources and queries, that name no answering controller
	Stop     capdir.Stop // a capture directory's stop as capture.json records it; empty for other inputs
	Taken    time.Time   // when a capture directory's run began; zero for other inputs
	Read     int64       // the bytes an import read of a capture directory, a refused one too; zero for other inputs
	States   []string    // the named states a capture directory records; none for other inputs
	Unit     string      // the unit label a capture directory records; empty for other inputs
	Moved    bool        // whether a capture directory records the host's power as changed over the run
	// Crawl is the limits a capture directory's run records, which bounded what it holds; none for other inputs.
	Crawl *capdir.Limits
	// Undeclared are the declarations the broken bodies no declaration covers would need, by At, where
	// Options.Undeclared keeps them.
	Undeclared []Undeclared
}

// Undeclared is a declaration a capture's broken bodies would need: the path, or for an answer broken alone the path
// and query, the one fault, and how many answers it covers.
type Undeclared struct {
	At      string
	Breaks  redfish.Fault
	Answers int
}
