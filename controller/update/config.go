// SPDX-License-Identifier: BSD-3-Clause

package update

import (
	"encoding/hex"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/machine"
)

// Config is what lets a controller take a firmware image pushed to the update service, as a body or a multipart form.
// It hashes the image as it streams, keeps none of it, and finds what its digest names: an expectation of the ledger
// first, then the catalogue, whose digest may be of an image's first bytes alone. A named image sets versions, by the
// pending slots Slots gives, or is refused. An image no digest names is refused by the Mismatch form where digests are
// stated at all, and taken with no version set where none is. Every update makes a Task in the collection at
// Collection, of type Type.
type Config struct {
	Ledger     *Ledger
	MaxImage   int64 // the most bytes of an image
	Collection string
	Type       string
	// Payload is what the Tasks say of the requests that made them, a word of the platform's, and Monitors where their
	// monitors are.
	Payload   string
	Monitors  Monitors
	Catalogue map[[32]byte]Image
	// Says is what is known of the messages that the Tasks show, by their ids.
	Says map[string]Said
	// Refusals are the forms an update is refused in, by name. Mismatch, Busy and TooLarge name those for an image no
	// digest names, an update begun while another runs, and an image over MaxImage; where one is not given or names
	// none, the family's unsupported, unsupported and malformed answers stand in.
	Refusals map[string]Refusal
	Mismatch string
	Busy     string
	TooLarge string
	// Fetch, where given, lets a SimpleUpdate name an image to fetch, which is then judged as one pushed is; without it
	// the action is unsupported. FetchFailed names the refusal for a fetch that failed, for any reason, where it is not
	// given or names none a Task that ends in a failed transfer stands in.
	Fetch       *Fetch
	FetchFailed string
	// Targets, where given, names the refusal for an update whose Targets name a resource that shows no slot the
	// controller flashes, and has an update write only the slots its Targets name, every slot where they name none.
	// Where it is not given Targets are read under their bounds and ignored.
	Targets string
	// Stands are the slots that a target stands for, by its path, in place of one that its resource shows.
	Stands map[string][]Slot
	// Flashes says whether the controller flashes a slot; nil where it flashes every one that it shows.
	Flashes func(Slot) bool
	// Slots are the writes of the pending slots that setting sets, by firmware key, takes on this controller: those of the
	// slots it flashes.
	Slots func(sets map[string]string) []machine.WriteSlot
	// Requires is what must hold for an update to be taken, in order, judged before any of its image is read and again once it
	// has come.
	Requires []Requirement
	// Installs is the computer that an image for one of its parts installs, none where the controller installs none.
	Installs Installs
	// Phases, where given, has an update that sets versions run in phases on the node clock, its image flashed in place of
	// written to its pending slots. An image that installs a computer has its update run from the apply on without them. Rule,
	// which either needs, says how long a flash takes and what it leaves where the firmware's rule says it.
	Phases *Phases
	Rule   func(component, firmware string) FlashRule
	// Follows, where given, says whether the platform's firmware steps let the machine, as snap holds it, take an image
	// that writes the slots writes; Blocked names the refusal an update they do not allow is refused by. It judges only
	// an image that sets versions, after the rules of the image itself.
	Follows func(snap machine.Instant, writes []machine.WriteSlot) bool
	Blocked string
}

// Requirement is what must hold for an update to be taken, and the name of the refusal for one while it does not.
type Requirement struct {
	That    platform.Guard
	Refusal string
}

// Installs is a computer, the part of it whose firmware an image that installs it sets, and how long the install takes.
type Installs struct {
	Computer, Part string
	For            time.Duration
}

// by says whether an image that sets writes installs the computer.
func (i Installs) by(writes []machine.WriteSlot) bool {
	return slices.ContainsFunc(writes, func(w machine.WriteSlot) bool { return w.Component == i.Part })
}

// Said is what a message says: its text, "" where that is not known, and its arguments, nil where they are not.
type Said struct {
	Text string
	Args []string
}

// Image is what a digest names: the versions its image sets, by firmware key, or the refusal it is refused with.
type Image struct {
	Sets   map[string]string
	Refuse string
	// Size is how many of the image's first bytes the digest is of, with anything after them; 0 where it is of the whole.
	Size int64
}

// Refusal is one form an update is refused in: an immediate answer, or a Task that ends in an exception.
type Refusal struct {
	Now  *profile.Refusal
	Args []string // fill the places of the message of Now; none leaves them as they are
	Task *TaskEnd
}

// TransferFailed is the exception that a fetch that failed ends a Task in where FetchFailed names no form for it.
var TransferFailed = TaskEnd{Phase: PhaseTransfer, Messages: []string{platform.TransferFailed}}

// TaskEnd is an exception a Task ends in, in a phase, holding messages by their ids.
type TaskEnd struct {
	Phase    string
	Messages []string
}

// Phases are the phases an update that sets versions runs in, on the node clock. The transfer is the request, and takes
// no time of its own; the update is verified for Verify.For, then each firmware it sets is flashed, for its rule's time
// or Apply.For, and it waits to be activated by the reset that realises its images. Each phase adds its messages, by id,
// to the update's Task.
type Phases struct {
	Transfer, Activate []string
	Verify, Apply      PhaseTime
	// ActivateState is the TaskState of the Task as it waits to be activated, "" for Running.
	ActivateState string
	// LockReset and LockWrites refuse, in the Busy form, the controller's Manager reset and every other write but the
	// update's own while an update verifies or applies.
	LockReset, LockWrites bool
	// TaskAtApply has the Task completed once the images are applied, not by the reset that activates them.
	TaskAtApply bool
	// TaskAtTransfer has the Task completed once the image has arrived and is not refused, and show nothing after.
	TaskAtTransfer bool
}

// PhaseTime is a phase that takes For, and the messages it shows.
type PhaseTime struct {
	For      time.Duration
	Messages []string
}

// FlashRule is what the rule of one firmware says of flashing it: the time it takes, where it is not the update's own, the
// version its part reads once an interrupted flash has left it in recovery, where the rule says it does, and the reset that the
// controller makes by itself to activate it, of its computer or its own, with no class where it leaves that to others.
type FlashRule struct {
	Apply    time.Duration
	Recovery string
	Reset    machine.Reset
}

const (
	// maxTaskMessages is the most messages a Task ends in an exception holding.
	maxTaskMessages = 8
	maxPhase        = time.Hour
)

// Valid says whether updates can be run by c: every form it names is stated. That a Now is one the controller can answer is the
// controller's to judge.
func (c *Config) Valid() bool {
	if c.Ledger == nil || c.Slots == nil || c.MaxImage <= 0 || c.Collection == "" || c.Type == "" ||
		(c.Phases != nil || c.Installs != Installs{}) && c.Rule == nil || c.Phases != nil && !c.Phases.valid() {
		return false
	}
	if c.Fetch != nil && !c.Fetch.valid() {
		return false
	}
	for _, name := range []string{c.Mismatch, c.Busy, c.TooLarge, c.FetchFailed, c.Targets} {
		if _, stated := c.Refusals[name]; name != "" && !stated {
			return false
		}
	}
	for _, q := range c.Requires {
		if _, stated := c.Refusals[q.Refusal]; !stated {
			return false
		}
	}
	if _, stated := c.Refusals[c.Blocked]; c.Follows != nil && !stated {
		return false
	}
	if ph := c.Phases; ph != nil && (ph.LockReset || ph.LockWrites) && c.Refusals[c.Busy].Now == nil {
		return false
	}
	for _, r := range c.Refusals {
		switch {
		case (r.Now == nil) == (r.Task == nil):
			return false
		case r.Task != nil && (r.Task.Phase == "" || len(r.Task.Messages) > maxTaskMessages):
			return false
		}
	}
	return true
}

// phases are those that updates run in, which say nothing where none are given.
func (c *Config) phases() Phases {
	if c.Phases == nil {
		return Phases{}
	}
	return *c.Phases
}

func (p *Phases) valid() bool {
	return p.Verify.For >= 0 && p.Verify.For <= maxPhase && p.Apply.For >= 0 && p.Apply.For <= maxPhase &&
		len(slices.Concat(p.Transfer, p.Verify.Messages, p.Apply.Messages, p.Activate)) <= maxTaskMessages
}

// Sizes are those the catalogue gives digests of the first bytes of images for, each once and the least first.
func (c *Config) Sizes() []int64 {
	var out []int64
	for _, img := range c.Catalogue {
		if img.Size > 0 {
			out = append(out, img.Size)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// catalogued is what the catalogue says of the image of digest sum, and whether it names it: by its whole, else by the most of
// its first bytes.
func (c *Config) catalogued(sum Digest) (Image, bool) {
	if img, found := c.Catalogue[sum.Whole]; found && img.Size == 0 {
		return img, true
	}
	for _, f := range slices.Backward(sum.firsts) {
		if img, found := c.Catalogue[f.sum]; found && img.Size == f.size {
			return img, true
		}
	}
	return Image{}, false
}

// TaskPath is the path of Task id.
func (c *Config) TaskPath(id int) string { return c.Collection + "/" + strconv.Itoa(id) }

// Monitors are the paths of the Tasks' monitors, as what each has before the id of its Task and after it; the zero is none.
type Monitors struct{ Before, After string }

// Path is the path of the monitor of Task id, "" where Tasks have none.
func (m Monitors) Path(id int) string {
	if m.Before == "" {
		return ""
	}
	return m.Before + strconv.Itoa(id) + m.After
}

// Hold says whether path is of a monitor, there or not.
func (m Monitors) Hold(path string) bool {
	return m.Before != "" && strings.HasPrefix(path, m.Before) && strings.HasSuffix(path, m.After)
}

// Slot names one firmware of one component.
type Slot struct{ Component, Firmware string }

// Judgement is what the rules of the images make of one: the writes of the slots it sets, or the refusal it is refused by.
type Judgement struct {
	SHA256 string // of the whole image, as sent
	Writes []machine.WriteSlot
	Named  bool // a digest stated names it
	// By is the rule that refused it, "" where none did, and Refusal the name of the form, "" for one that nothing names.
	By, Refusal string
}

// Judge judges the image whose digest is sum, of which only the slots of named are written, or all where that is nil. The
// refusals of the protocol came before an image was read, and those of the machine come after.
func (r *Runner) Judge(sum Digest, named map[Slot]bool) Judgement {
	c := r.cfg
	j := Judgement{SHA256: hex.EncodeToString(sum.Whole[:])}
	e, held, expecting := c.Ledger.expectation(j.SHA256)
	img, found := Image{Sets: e.Sets, Refuse: e.Refuse}, held
	if !held {
		img, found = c.catalogued(sum)
	}
	j.Named = found
	if found && img.Refuse == "" {
		j.Writes = c.Slots(img.Sets)
		if named != nil {
			j.Writes = slices.DeleteFunc(j.Writes, func(w machine.WriteSlot) bool {
				return !named[Slot{w.Component, w.Firmware}]
			})
		}
	}
	states := func(form string) bool { _, ok := c.Refusals[form]; return ok }
	refused := func(by, name string) Judgement {
		j.By, j.Refusal = by, name
		return j
	}
	if name := c.Ledger.armedForm(r.c.ID, componentsOf(j.Writes), states, r.c.Clock.Now()); name != "" {
		return refused(ByAct, name)
	}
	switch {
	case found && img.Refuse != "" && states(img.Refuse):
		return refused(ByImage, img.Refuse)
	case found && len(j.Writes) == 0, !found && (expecting || len(c.Catalogue) > 0):
		return refused(ByImage, c.Mismatch)
	case len(j.Writes) > 0 && c.Follows != nil && !c.Follows(r.c.Machine.View(), j.Writes):
		return refused(ByStep, c.Blocked)
	}
	return j
}

// componentsOf are the components writes set a slot of.
func componentsOf(writes []machine.WriteSlot) []string {
	var out []string
	for _, w := range writes {
		out = append(out, w.Component)
	}
	return out
}

// versions is the versions writes set, by component and firmware; none where they are none.
func versions(writes []machine.WriteSlot) map[string]string {
	if len(writes) == 0 {
		return nil
	}
	out := make(map[string]string, len(writes))
	for _, w := range writes {
		out[w.Component+"."+w.Firmware] = w.Version
	}
	return out
}
