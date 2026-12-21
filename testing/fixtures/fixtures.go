// SPDX-License-Identifier: BSD-3-Clause

// Package fixtures builds synthetic captures, every value invented, for the tests of everything that reads them.
//
// Build turns a vendored DMTF mockup into any Form: a raw dump, a capture directory, the further text forms and a
// local trace. The capture directory and the trace are what tyto capture and tyto record write when they read that
// BMC, which bmc.go answers for, run in the process on a clock of their own; the other forms are written directly.
// Plant, in plant.go, places the identity values that a sanitizer or a replica must rewrite, and Manifest lists where
// they went.
package fixtures

import (
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/platform/answerer"
)

// Form is what Build writes.
type Form int

const (
	CaptureDir       Form = iota + 1 // one capture directory
	CaptureDirPasses                 // one capture directory with the probes and the second pass capture would record
	IPMIDumps                        // a directory of ipmitool's text dumps
	// LocalTrace is a directory of a capture directory, a local-mode trace of a client reading the same tree in
	// the capture's window, and the exporter's /metrics file taken beside them.
	LocalTrace
	// CrawlDir is a capture directory of the crawl alone, written as the sanitizer leaves one: no marker, no probes,
	// and no run of the capture tool.
	CrawlDir
)

// Build writes a synthetic capture of the mockup directory to out, which must not exist yet. A
// capture directory is made as atrest.Open makes one. The
// seed chooses its header values and timings; now dates it; plant, unless nil, places fake
// identifiers, which the manifest lists.
func Build(mockup, out string, form Form, seed uint64, now time.Time, plant *Plant) (Manifest, error) {
	if form < CaptureDir || form > CrawlDir {
		return nil, fmt.Errorf("fixtures: unknown form %d", form)
	}
	if plant != nil && len(plant.Exchanges) > 0 && form != LocalTrace {
		return nil, errors.New("fixtures: only the local trace form takes exchanges")
	}
	b, pl, name, err := prepared(mockup, seed, now, plant)
	if err != nil {
		return nil, err
	}
	switch form {
	case IPMIDumps:
		return buildIPMI(b, pl, out)
	case LocalTrace:
		return buildTrace(b, pl, out, name)
	}
	return b.emit(pl, out, form, name)
}

// Records is what the capture tool reads of the mockup, as records, in its order: the service root, then what its crawl
// fetches: the seeds, the resources reached through a followed link and the failures.
func Records(mockup string, seed uint64, now time.Time, plant *Plant) ([]answerer.Record, Manifest, error) {
	b, pl, _, err := prepared(mockup, seed, now, plant)
	if err != nil {
		return nil, nil, err
	}
	recs := b.crawlRecords()
	m, err := pl.manifest(recordStrings(recs), false)
	return recs, m, err
}

// prepared is the builder of the mockup answering as its BMC does, with the plant applied, and the name the capture
// of it takes.
func prepared(mockup string, seed uint64, now time.Time, plant *Plant) (*builder, *plan, string, error) {
	if plant == nil {
		plant = &Plant{}
	}
	pl, err := newPlan(plant)
	if err != nil {
		return nil, nil, "", err
	}
	root, err := openInput(mockup)
	if err != nil {
		return nil, nil, "", err
	}
	defer root.Close()
	files, err := readMockup(root)
	if err != nil {
		return nil, nil, "", err
	}
	b := &builder{seed: seed, now: now.UTC().Truncate(time.Second), files: files, capture: newCapture(),
		pass2Changes: redfish.DefaultPass2Changes}
	if plant.Pass2Changes > 0 {
		b.pass2Changes = plant.Pass2Changes
	}
	if err := pl.apply(b); err != nil {
		return nil, nil, "", err
	}
	if err := b.answer(); err != nil {
		return nil, nil, "", err
	}
	if err := pl.checkUnheld(b.own, "the builder's own text"); err != nil {
		return nil, nil, "", err
	}
	return b, pl, "fixture-" + filepath.Base(root.Name()), nil
}

// newCapture records the caps a capture's crawl keeps to as the capture tool's defaults, as a capture run of the machine
// records them: a recapture held to them follows the log entries the capture holds.
func newCapture() capdir.Capture {
	l := capture.DefaultLimits()
	return capdir.Capture{Target: bmcName, Limits: capdir.Limits{MaxMembers: new(redfish.DefaultMaxMembers),
		LogPages: l.LogPages, LogEntries: l.LogEntries}}
}
