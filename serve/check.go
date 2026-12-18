// SPDX-License-Identifier: BSD-3-Clause

package serve

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/node"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/roost"
)

// checkCaptureBytes is the bytes a check may read of the roost's sanitized captures, all of them together. It is twice
// the bound serve reads one capture within, so a capture at that bound still leaves as much for the rest of the roost:
// it stops a roost whose starts read without end, not one whose captures sit far below that bound.
var checkCaptureBytes = 2 * importer.DefaultLimits().Bytes

// CheckRoost checks the roost at dir as roost.Checked does, and then holds each start the roost declares to the start a
// node makes of it: resolved as serve resolves it, and checked as a node starts. Each capture a set lists beside its
// primary is held so too, at the bundle it starts on, so that what a check takes a node can model whichever capture of
// a set it serves. The roost is opened once, and its sanitized captures are read one at a time, all of them within one
// budget of bytes. A start whose
// sanitized capture the checkout does not hold is not refused: its set's file is listed in the report, and the rest of the
// check goes on. The report is the lines to print for what the check found that is no refusal.
func CheckRoost(dir string) (report []string, err error) {
	var absent, remarks []string
	r, err := roost.Open(dir)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	r.LimitCaptures(checkCaptureBytes)
	ch, err := r.Checked()
	if err != nil {
		return nil, err
	}
	check := func(s roost.Launch) error {
		res, err := admission.Resolve(r, admission.For(s))
		if err == nil {
			var got []string
			got, err = node.Remarks(res)
			for _, g := range got {
				g = inSet(res, s.Tree, g)
				if !slices.Contains(remarks, g) {
					remarks = append(remarks, g)
				}
			}
		}
		var ref *admission.Refusal
		if errors.As(err, &ref) && ref.Kind == admission.KindCapture && ref.Where != "" && errors.Is(err, importer.ErrAbsent) {
			if !slices.Contains(absent, ref.Where) {
				absent = append(absent, ref.Where)
			}
			return nil
		}
		if err != nil {
			return refusedStartOf(s, err)
		}
		return nil
	}
	for _, s := range append(ch.Starts(), ch.Entries()...) {
		if err := check(s); err != nil {
			return nil, err
		}
	}
	acts := operator.Acts()
	if err := ch.EachAct(func(a roost.StepAct) error {
		if !takenAct(acts, a) {
			ref := admission.Refuse(admission.KindScenario, nil)
			ref.Where = fmt.Sprintf("%s step %d", a.File, a.Step)
			if a.Scheduled {
				ref.Where = fmt.Sprintf("%s schedule %d", a.File, a.Step)
			}
			return &refusedStart{ref: ref, text: describe(ref, "")}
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

// inSet is the remark of a controller's set, led by the file of the set it is of, so that each set that makes the same
// mistake is told of once.
func inSet(res *admission.Resolved, tree, remark string) string {
	for c, set := range res.Platform().Sets {
		if strings.HasPrefix(remark, "controller "+c+" ") {
			return "platforms/" + tree + "/controllers/" + set.ID + ".yaml: " + remark
		}
	}
	return remark
}

// takenAct says whether the operator API has the act of the step, takes its body (or, where a value is only known at a
// run, the names of its members) and documents the status the step expects of it. A body past its bound is taken by none.
func takenAct(acts []operator.Act, a roost.StepAct) bool {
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
func refusedStartOf(s roost.Launch, err error) error {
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
