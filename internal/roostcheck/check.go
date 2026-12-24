// SPDX-License-Identifier: BSD-3-Clause

package roostcheck

import (
	"errors"
	"fmt"
	"slices"

	"github.com/sineferro/roost/format/roostdir"
	"github.com/sineferro/roost/format/scenariofile"
	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/node"
	"github.com/sineferro/tyto/node/blueprint"
	"github.com/sineferro/tyto/operator"
)

// checkCaptureBytes is the bytes a check may read of the roost's sanitized captures, all of them together. It is twice
// the bound serve reads one capture within, so a capture at that bound still leaves as much for the rest of the roost:
// it stops a roost whose starts read without end, not one whose captures sit far below that bound.
var checkCaptureBytes = 2 * importer.DefaultLimits().Bytes

// CheckRoost checks the roost at dir as roostdir.Checked does, and then holds each start the roost declares to the start a
// node makes of it: resolved as serve resolves it, and checked as a node starts. Each capture a set lists beside its
// primary is held so too, at the bundle it starts on, so that what a check takes a node can model whichever capture of
// a set it serves. The roost is opened once, and its sanitized captures are read one at a time, all of them within one
// budget of bytes. A start whose sanitized capture the checkout does not hold is not refused: its set's file is listed in
// the report, and the rest of the check goes on. The report is the lines to print for what the check found that is no refusal.
func CheckRoost(dir string) (report []string, err error) {
	var absent, remarks []string
	r, err := roostdir.Open(dir)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	room := checkCaptureBytes
	ch, err := r.Checked()
	if err != nil {
		return nil, err
	}
	for _, s := range append(ch.Starts(), ch.Entries()...) {
		req := admission.For(s)
		req.Room = &room
		res, err := admission.Resolve(r, req)
		if err == nil {
			var got []blueprint.Remark
			got, err = node.Remarks(res)
			for _, g := range got {
				line := "platforms/" + s.Tree + "/controllers/" + res.Platform().Sets[g.Controller].ID + ".yaml " + g.Text
				if !slices.Contains(remarks, line) {
					remarks = append(remarks, line)
				}
			}
		}
		var ref *admission.Refusal
		if errors.As(err, &ref) && ref.Kind == admission.KindCapture && ref.Where != "" && errors.Is(err, importer.ErrAbsent) {
			if !slices.Contains(absent, ref.Where) {
				absent = append(absent, ref.Where)
			}
			continue
		}
		if err != nil {
			return nil, refusedStartOf(s, err)
		}
	}
	acts := operator.Acts()
	if err := ch.EachAct(func(a scenariofile.StepAct) error {
		if !takenAct(acts, a) {
			ref := admission.Refuse(admission.KindScenario, nil)
			ref.Where = fmt.Sprintf("%s step %d", a.File, a.Step)
			if a.Scheduled {
				ref.Where = fmt.Sprintf("%s schedule %d", a.File, a.Step)
			}
			return Refused(ref)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	for _, set := range absent {
		report = append(report, set+" names a capture this checkout does not hold")
	}
	return append(append(report, ch.Notices()...), remarks...), nil
}

// takenAct says whether the operator API has the act of the step, takes its body (or, where a value is only known at a
// run, the names of its members) and documents the status the step expects of it. A body past its bound is taken by none.
func takenAct(acts []operator.Act, a scenariofile.StepAct) bool {
	i := slices.IndexFunc(acts, func(x operator.Act) bool { return x.Name == a.Act })
	if i < 0 || a.Past {
		return false
	}
	check := func() error { return operator.CheckNames(a.Act, a.Names) }
	if a.Settled {
		check = func() error { return operator.Check(a.Act, a.Body) }
	}
	return check() == nil && (a.Status == 0 || slices.Contains(acts[i].Statuses, a.Status))
}

// ErrInternal is a node's start that failed for no refusal of the machine: the tool's own failure, which ends the
// check.
var ErrInternal = errors.New("serve: a node's start failed for no reason of the roost")

// refusedStartOf is the refusal of start s for err, and ErrInternal for a failure that is no refusal.
func refusedStartOf(s roostdir.Launch, err error) error {
	var ref *admission.Refusal
	if !errors.As(err, &ref) {
		return ErrInternal
	}
	where := ""
	switch {
	case s.Machine != "":
		where = "machines/" + s.Machine + ".yaml"
	case s.Sanitized != "":
		where = "platforms/" + s.Tree + "/bundles/" + s.Bundle + ".yaml with the capture " + s.Sanitized
	}
	return &refusedStart{ref: ref, text: describe(ref, where)}
}
