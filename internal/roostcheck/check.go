// SPDX-License-Identifier: BSD-3-Clause

package roostcheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/sineferro/libhootl/net/rmcp"
	"github.com/sineferro/roost/format/roostdir"
	"github.com/sineferro/roost/format/scenariofile"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/program/exit"
	"github.com/sineferro/roost/start/admission"
	"github.com/sineferro/roost/start/importer"
	"github.com/sineferro/roost/start/quantity"
	"github.com/sineferro/tyto/node"
	"github.com/sineferro/tyto/node/blueprint"
	"github.com/sineferro/tyto/operator"
)

// checkCaptureBytes is the bytes a check may read of the roost's sanitized captures, all of them together. It is twice
// the bound serve reads one capture within, so a capture at that bound still leaves as much for the rest of the roost:
// it stops a roost whose starts read without end, not one whose captures sit far below that bound.
var checkCaptureBytes = 2 * importer.DefaultLimits().Bytes

// CheckRoost checks the roost at dir as roostdir.Checked does, and then holds each start the roost declares to the
// start a node makes of it: resolved as serve resolves it, and checked as a node starts. Each capture a set lists
// beside its primary is held so too, at the bundle it starts on, so that what a check takes a node can model whichever
// capture of a set it serves. It holds each emulation recipe and each IPMI command of a scenario to what tyto can do.
// The roost is opened once, and its sanitized captures are read one at a time, all of them within one budget of bytes.
// A start whose sanitized capture the checkout does not hold is not refused: roost's notice of it is in the report, and the
// rest of the check goes on. The report is the lines to print for what the check found that is no refusal.
// Between two starts it ends with the error of ctx, where that has ended.
func CheckRoost(ctx context.Context, dir string) (report []string, err error) {
	r, err := roostdir.Open(dir)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	_, report, err = Check(ctx, r)
	return report, err
}

// Check is CheckRoost of a roost that is open, for a caller that goes on with what the check read, which it returns too.
func Check(ctx context.Context, r *roostdir.Roost) (ch *roostdir.Checked, report []string, err error) {
	var remarks []string
	room := checkCaptureBytes
	ch, err = r.Checked()
	if err != nil {
		return nil, nil, err
	}
	if err := able(ch); err != nil {
		return nil, nil, err
	}
	unshown := map[string][]string{} // by tree, the places that alarms set and that none of its captures so far has
	for _, s := range append(ch.Starts(), ch.Entries()...) {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		req := admission.For(s)
		req.Room = &room
		res, err := admission.Resolve(r, req)
		if err == nil {
			lacks := quantity.Unshown(&res.Platform().Hardware, quantity.Of(res.Store().Lent()))
			if all, seen := unshown[s.Tree]; seen {
				lacks = slices.DeleteFunc(all, func(at string) bool { return !slices.Contains(lacks, at) })
			}
			unshown[s.Tree] = lacks
			var got []blueprint.Remark
			got, err = node.Remarks(res)
			for _, g := range got {
				file := "families/" + g.Family
				switch {
				case g.Controller != "":
					file = "platforms/" + s.Tree + "/controllers/" + res.Platform().Sets[g.Controller].ID
				case g.Family == "":
					file = "platforms/" + s.Tree + "/hardware"
				}
				line := file + ".yaml " + g.Text
				if g.Captured {
					line += ", from " + placeOf(s)
				}
				if !slices.Contains(remarks, line) {
					remarks = append(remarks, line)
				}
			}
		}
		var ref *admission.Refusal
		if errors.As(err, &ref) && ref.Kind == admission.KindCapture && ref.Where != "" && errors.Is(err, importer.ErrAbsent) {
			unshown[s.Tree] = nil
			continue // roost's check tells of it
		}
		if err != nil {
			return nil, nil, refusedStartOf(s, err)
		}
	}
	for _, tree := range slices.Sorted(maps.Keys(unshown)) {
		for _, at := range unshown[tree] {
			if line := "platforms/" + tree + "/hardware.yaml: " + at + quantity.Unseen; !slices.Contains(ch.Notices(), line) {
				remarks = append(remarks, line)
			}
		}
	}
	acts := operator.Acts()
	if err := ch.EachAct(func(a scenariofile.StepAct) error {
		if err := takenAct(acts, a); err != nil {
			ref := admission.Refuse(kindScenario, err)
			ref.Where = fmt.Sprintf("%s step %d", a.File, a.Step)
			if a.Scheduled {
				ref.Where = fmt.Sprintf("%s schedule %d", a.File, a.Step)
			}
			return Refused(ref)
		}
		return nil
	}); err != nil {
		return nil, nil, err
	}
	return ch, slices.Concat(ch.Notices(), remarks), nil
}

// able refuses the first recipe, whatever the level it is for, and the first command over IPMI of a scenario that asks what
// tyto cannot do. No start of a check emulates a controller, so none would come to a recipe.
func able(ch *roostdir.Checked) error {
	refused := func(file string, err error) error {
		if err == nil {
			return nil
		}
		ref := admission.Refuse(blueprint.KindUnable, err)
		ref.Where = file
		return Refused(ref)
	}
	if err := ch.EachRecipe(func(file, controller, at string, r *platform.Recipe) error {
		return refused(file, node.Emulates(answerer.ID(controller), at, r))
	}); err != nil {
		return err
	}
	return ch.EachIPMI(func(file, at string, s *scenariofile.IPMI) error {
		if suite, ok := s.Cipher(); !ok || !rmcp.Serves(suite) {
			return refused(file, &suiteError{at + "/suite"})
		}
		return nil
	})
}

// Why the operator API does not take a step or an entry of a schedule. A body past its bound is one no release takes.
var (
	errNoAct    = errors.New("it has no such act; a later release may")
	errBody     = errors.New("the act refuses the body; a later release may take it")
	errStatus   = errors.New("the act never answers the status expected; a later release may")
	errSchedule = errors.New("the schedule refuses the act, the wait or the body; a later release may take it")
	errPast     = errors.New("the body is past the bound of one")
)

// kindScenario is an operator step or scheduled entry of a scenario that names an act the operator API lacks, a body it
// refuses, or a status it does not answer; the cause says which.
var kindScenario = admission.NewKind("scenario", "the operator API does not take it", exit.Policy)

// takenAct is nil where the operator API has the act of the step, takes its body (or, where a value is only known at a
// run, the names of its members) and documents the status the step expects of it.
func takenAct(acts []operator.Act, a scenariofile.StepAct) error {
	find := func(name string) int {
		return slices.IndexFunc(acts, func(x operator.Act) bool { return x.Name == name })
	}
	refused := errBody
	if a.Scheduled {
		refused = errSchedule
		var entry struct{ Act string }
		if json.Unmarshal(a.Body, &entry) == nil && find(entry.Act) < 0 {
			return errNoAct
		}
	}
	i := find(a.Act)
	switch {
	case i < 0:
		return errNoAct
	case a.Past:
		return errPast
	}
	check := func() error { return operator.CheckNames(a.Act, a.Names) }
	if a.Settled {
		check = func() error { return operator.Check(a.Act, a.Body) }
	}
	switch {
	case check() != nil:
		return refused
	case a.Status != 0 && !slices.Contains(acts[i].Statuses, a.Status):
		return errStatus
	}
	return nil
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
	return &refusedStart{ref: ref, text: ref.Describe(placeOf(s), modelled)}
}

// placeOf is where the roost says that s starts, "" for neither a machine nor a sanitized capture.
func placeOf(s roostdir.Launch) string {
	switch {
	case s.Machine != "":
		return "machines/" + s.Machine + ".yaml"
	case s.Sanitized != "":
		return "platforms/" + s.Tree + "/bundles/" + s.Bundle + ".yaml with the capture " + s.Sanitized
	}
	return ""
}
