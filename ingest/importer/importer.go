// SPDX-License-Identifier: BSD-3-Clause

package importer

import (
	"errors"
	"sync"
	"time"

	"github.com/sineferro/tyto/ingest/answerer"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/platform/profile"
)

// embedded is tyto's baselines, loaded once.
var embedded = sync.OnceValue(func() profile.Table {
	t, err := profile.Families()
	if err != nil {
		panic("importer: the baselines do not load")
	}
	return t
})

// Header is one response header as the input holds it.
type Header = answerer.Header

// Record is one answered request, as the importer takes it in memory.
type Record = answerer.Record

// BodyClass is the class of a failure's body.
type BodyClass string

const (
	FormRedfish BodyClass = "redfish" // a JSON object with a top-level error
	FormHTML    BodyClass = "html"
	FormEmpty   BodyClass = "empty"
	FormText    BodyClass = "text"
	FormOther   BodyClass = "other"
)

// Resource is one answer as captured. What a store hands out is a copy.
type Resource struct {
	Path    string
	Query   string // the exact query string after "?" of a query's answer
	Status  int
	Headers []Header // as the input holds them: merged in records, in wire order and unmerged in a capture directory
	Merged  bool     // a header arrived more than once
	// Escaped indexes, in a capture directory, the Headers whose values were not UTF-8, so are written as capture
	// writes them: each invalid byte as \xNN and a backslash as \\.
	Escaped    []int
	Body       []byte
	Controller answerer.ID
	// Defect is the fault of a body declared to be captured as strict JSON refuses it: it is served as captured, and
	// nothing reads it as JSON. It is empty for every other body.
	Defect    redfish.Fault
	Generated bool           // a BMC answer the BMC made itself for a tree it relays, not relayed
	Truncated bool           // a log entry collection whose Members@odata.count exceeds the members present
	Form      BodyClass      // failures only
	Timing    *capdir.Timing // capture directories only
}

// Probe is one line of a capture directory's probe list, with the answer its request got when it was sent.
type Probe struct {
	ID      capdir.ProbeID
	Target  string
	Outcome capdir.Outcome
	Tag     string // the one If-None-Match the probe sent, or none
	Answer  *Resource
}

// Image is the parts of the BMC image's name that the family's key names, each in its strict token shape.
type Image struct{ Line, Channel, Version string }

// Key is the platform key the bodies report. Each part is shown only in its strict token shape.
type Key struct{ Model, Board, Line, Channel, Version string }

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
	Read     int64       // the bytes an import read of a capture directory; zero for other inputs
	States   []string    // the named states a capture directory records; none for other inputs
	Unit     string      // the unit label a capture directory records; empty for other inputs
	Moved    bool        // whether a capture directory records the host's power as changed over the run
}

// Limits bound an import. A zero field takes its DefaultLimits value; a negative one admits nothing.
type Limits struct {
	Bytes   int64 // every file the import reads, together
	Records int   // records or request lines
	Body    int   // one body
	Headers int   // the headers of one answer
	Header  int   // the bytes of one header's name and value
	// AllHeaders bounds the headers of every answer together, since each takes memory past its bytes.
	AllHeaders int
	Entries    int // the files and directories a walk of a directory visits, those it skips included
	// Held bounds what the answers hold once imported, each charged its path, headers and body and a fixed cost, and
	// the bytes of an input read whole.
	Held int64
}

// Body is the capture tool's --max-body ceiling, so any body a run may keep imports, and no larger one.
var defaults = Limits{Bytes: 4 << 30, Records: 1 << 20, Body: capdir.MaxBody, Headers: 1 << 10, Header: 64 << 10,
	AllHeaders: 1 << 20, Entries: 1 << 21, Held: 1 << 30}

// DefaultLimits are the bounds of an import whose Limits leave a field zero.
func DefaultLimits() Limits { return defaults }

// Options are an import's settings. Family names the family whose rules read the capture, and Families holds it; none
// held, only tyto's baselines stand, and a family none holds reads nothing. Label is the operator's platform
// label. Family and Label, left empty, are read from a capture directory's metadata, which a value given here
// overrides.
type Options struct {
	Family   string
	Families profile.Table
	Label    string
	Limits   Limits
	// Defects are the bodies the input holds on purpose that strict JSON refuses, each by its fault. One declared by a
	// path covers every answer at it, bare or with a query, and one whose path carries a query covers that answer
	// alone. Each answer covered is strict or broken the declared way, and a broken one is kept as captured and
	// marked Resource.Defect; a declaration no answer breaks so is refused.
	Defects map[string]redfish.Fault
}

// The refusals, each in words that quote nothing of the input. A refusal for the marker exits as a policy refusal.
var (
	ErrUnsanitized error = &exit.Error{Kind: exit.Policy,
		Err: errors.New("the input carries the UNSANITIZED marker")}
	ErrVersion   = errors.New("importer: the input's format version is not one this build reads")
	ErrLimit     = errors.New("importer: the input passes a limit")
	ErrMalformed = errors.New("importer: the input is not in its format")
	// ErrAbsent is a capture the roost does not hold, which is not a capture refused.
	ErrAbsent = errors.New("importer: the capture is not held")
	// ErrDefect is a declared defect that does not hold: a path the input lacks, or a body that is not broken in the way
	// declared.
	ErrDefect = errors.New("importer: a declared defect does not hold")
)
