// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"io"
	"maps"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/platform/profile"
)

// Image is what a digest names: the versions its image sets, by firmware key, or the refusal it is refused with.
type Image struct {
	Sets   map[string]string
	Refuse string
}

// UpdateRefusal is one form an update is refused in: an immediate answer, or a Task that ends in an exception.
type UpdateRefusal struct {
	Now  *profile.Refusal
	Task *TaskEnd
}

// TaskEnd is an exception a Task ends in, in a phase, holding messages by their ids.
type TaskEnd struct {
	Phase    string
	Messages []string
}

// Update is what lets a controller take a firmware image pushed to the update service, as a body or a multipart form.
// It hashes the image as it streams, keeps none of it, and finds what its digest names: an expectation of the ledger
// first, then the catalogue. A named image sets versions, by the pending slots Slots gives, or is refused. An image no
// digest names is refused by the Mismatch form where digests are stated at all, and taken with no version set where
// none is. Every update makes a Task in the collection at Collection, of type Type.
type Update struct {
	Ledger     *Ledger
	MaxImage   int64 // the most bytes of an image
	Collection string
	Type       string
	Catalogue  map[[32]byte]Image
	// Refusals are the forms an update is refused in, by name. Mismatch, Busy and TooLarge name those for an image no
	// digest names, an update begun while another runs, and an image over MaxImage; where one is not given or names
	// none, the family's unsupported, unsupported and malformed answers stand in.
	Refusals map[string]UpdateRefusal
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
	// Slots are the writes of the pending slots that setting sets, by firmware key, takes on this controller: those of the
	// slots it flashes.
	Slots func(sets map[string]string) []machine.WriteSlot
	// Phases, where given, has an update that sets versions run in phases on the node clock, its image flashed in place of
	// written to its pending slots, and Rule says how long and what a flash leaves where the firmware's rule says it.
	Phases *Phases
	Rule   func(component, firmware string) FlashRule
	// Follows, where given, says whether the platform's firmware steps let the machine, as snap holds it, take an image
	// that writes the slots writes; Blocked names the refusal an update they do not allow is refused by. It judges only
	// an image that sets versions, after the rules of the image itself.
	Follows func(snap machine.Instant, writes []machine.WriteSlot) bool
	Blocked string
}

// maxTaskMessages is the most messages a Task ends in an exception holding.
const maxTaskMessages = 8

// updateUnfilled are the messages with places that an update's refusal may name, though it has no arguments: roosts do.
var updateUnfilled = []string{"ResourceNotFound", "ResourceAlreadyExists", "PropertyMissing", "PropertyNotWritable",
	"PropertyValueNotInList", "PropertyValueTypeError", "PropertyValueFormatError", "PropertyValueConflict",
	"ActionNotSupported", "QueryParameterValueFormatError", "QueryParameterOutOfRange", unfilled}

// valid says whether the update can be run: every form it names is stated and answerable.
func (u *Update) valid() bool {
	if u.Ledger == nil || u.Slots == nil || u.MaxImage <= 0 || u.Collection == "" || u.Type == "" ||
		u.Phases != nil && (u.Rule == nil || !u.Phases.valid()) {
		return false
	}
	if u.Fetch != nil && !u.Fetch.valid() {
		return false
	}
	for _, name := range []string{u.Mismatch, u.Busy, u.TooLarge, u.FetchFailed, u.Targets} {
		if _, stated := u.Refusals[name]; name != "" && !stated {
			return false
		}
	}
	if _, stated := u.Refusals[u.Blocked]; u.Follows != nil && !stated {
		return false
	}
	if ph := u.Phases; ph != nil && (ph.LockReset || ph.LockWrites) && u.Refusals[u.Busy].Now == nil {
		return false
	}
	for _, r := range u.Refusals {
		switch {
		case (r.Now == nil) == (r.Task == nil):
			return false
		case r.Now != nil && !answerable(*r.Now):
			return false
		case r.Now != nil && !fills(r.Now.Message, "") && !slices.Contains(updateUnfilled, r.Now.Message):
			return false
		case r.Task != nil && (r.Task.Phase == "" || len(r.Task.Messages) > maxTaskMessages):
			return false
		}
	}
	return true
}

// updating is what a controller holds of its updates beyond the ledger: whether one runs, and its Tasks.
type updating struct {
	mu sync.Mutex
	// flying are the updates past their transfer, by run, and flights how many of them are not yet applied: until
	// they are the controller is busy.
	flying  map[int]*flight
	flights int
	epoch   int // counts the lives a reset ended, so that an update begun in one is not finished in the next
	// claimed is the run whose update holds the controller, or 0 for none, and claimedIn the life it began in: one a
	// reset overtook holds nothing.
	claimed, claimedIn int
	tasks              []task
	// stops end the fetches under way, by the order they began in.
	stops    map[int]context.CancelFunc
	nextStop int
}

func newUpdating() *updating { return &updating{} }

// claim says whether the controller was free to begin the update of run, and holds it for run if it was.
func (u *updating) claim(run int) (epoch int, ok bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.claimed != 0 && u.claimedIn == u.epoch || u.flights > 0 || u.stalled() {
		return 0, false
	}
	u.claimed, u.claimedIn = run, u.epoch
	return u.epoch, true
}

// flashing says whether an update holds the controller in its verify or its apply.
func (u *updating) flashing() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.flights > 0
}

// writesLocked says whether the update's lock refuses a write while an update verifies or applies: reset says whether it is the
// controller's Manager reset.
func (s *Sim) writesLocked(reset bool) bool {
	if s.updates == nil || s.writeRules.Update.Phases == nil {
		return false
	}
	ph := s.writeRules.Update.Phases
	return (reset && ph.LockReset || !reset && ph.LockWrites) && s.updates.flashing()
}

// lockedOut is the answer to a write that writesLocked refuses. It reports false where the write goes on.
func (s *Sim) lockedOut(reset bool, now time.Time) (Answer, bool) {
	if !s.writesLocked(reset) {
		return Answer{}, false
	}
	return s.reply(*s.writeRules.Update.Refusals[s.writeRules.Update.Busy].Now, now, ""), true
}

// release lets go of the claim run holds, if it holds one.
func (u *updating) release(run int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.letGo(run)
}

// letGo is release with the controller held.
func (u *updating) letGo(run int) {
	if u.claimed == run {
		u.claimed = 0
	}
}

// lose ends every Task and every update under way: a reset takes the controller's memory of them, and of every stall. It
// abandons the updates nothing of which had reached the machine; those applying or awaiting their activation are the
// machine's, and go on to their end, one a stall held moving on at once as far as its images have come.
func (s *Sim) lose() {
	u := s.updates
	if u == nil {
		return
	}
	s.abandon(s.lost(u))
}

// lost is lose with the controller held, which gives the updates it abandons. A panic lets go of the controller: a
// crash restart goes on past one, and a stall-clear then wakes this controller.
func (s *Sim) lost(u *updating) []*flight {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.epoch++
	u.tasks = nil
	for _, stop := range u.stops {
		stop()
	}
	out := u.unlanded()
	for _, run := range slices.Sorted(maps.Keys(u.flying)) {
		if f := u.flying[run]; f.held != "" {
			f.held = ""
			f.cfg.Ledger.move(f.run, func(run *Run) { run.Stalled = false })
			moved()
			s.step(u, f)
		}
	}
	return out
}

// Crashed ends the updates the controller held as its reset does: a crash takes its memory of them, and a stall no
// longer holds them. The controller that replaces it takes none of them on.
func (s *Sim) Crashed() {
	s.crashed.Store(true)
	s.lose()
}

// unlanded takes from the controller each update nothing of which has reached the machine, and gives them: one in its
// transfer or its verify, or held in its apply before its flash. The controller is held.
func (u *updating) unlanded() []*flight {
	var out []*flight
	for id, f := range u.flying {
		if f.phase == PhaseTransfer || f.phase == PhaseVerify || f.held == PhaseApply {
			unlanding()
			f.stop()
			delete(u.flying, id)
			if f.phase != PhaseTransfer {
				u.flights--
			}
			out = append(out, f)
		}
	}
	return out
}

// hold has stop called if a reset ends the life epoch, at once if it already has, and gives what lets go of it.
func (u *updating) hold(epoch int, stop context.CancelFunc) (release func()) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.epoch != epoch {
		stop()
		return func() {}
	}
	if u.stops == nil {
		u.stops = map[int]context.CancelFunc{}
	}
	u.nextStop++
	id := u.nextStop
	u.stops[id] = stop
	return func() {
		u.mu.Lock()
		defer u.mu.Unlock()
		delete(u.stops, id)
	}
}

// finishedTask makes a Task of an update that began at start on the node's clock and ends now, and holds it.
func (s *Sim) finishedTask(exception bool, messages []string, start time.Time) task {
	u := s.updates
	u.mu.Lock()
	defer u.mu.Unlock()
	t := task{id: s.writeRules.Update.Ledger.task(s.id), percent: 100, exception: exception, messages: slices.Clone(messages),
		start: s.clock.tell(start), end: s.clock.tell(s.clk.Now())}
	u.add(t)
	return t
}

// isPush and isFormURI say whether path is the update service's push URI and its multipart push URI.
func (s *Sim) isPush(path string) bool    { return path != "" && path == s.uploads.push }
func (s *Sim) isFormURI(path string) bool { return path != "" && path == s.uploads.form }

// fetches says whether path is the update service's SimpleUpdate action, which this controller takes by fetching the
// image it names: one a relay owns is the relayed controller's to answer.
func (s *Sim) fetches(path string) bool {
	return s.updates != nil && s.writeRules.Update.Fetch != nil &&
		path != "" && path == s.uploads.simple && s.relayOf(path) == nil
}

// Streams says whether the body of a request is one the controller reads as it arrives, and the most bytes it holds:
// an image pushed to a controller that takes updates, and the form that carries one. A path a relay owns is not
// streamed; the relayed controller reads the body the view buffered.
func (s *Sim) Streams(method, path string) (int64, bool) {
	if s.updates == nil || method != http.MethodPost || s.relayOf(path) != nil {
		return 0, false
	}
	switch {
	case s.isPush(path):
		return s.writeRules.Update.MaxImage, true
	case s.isFormURI(path):
		return s.writeRules.Update.MaxImage + envelope, true
	case s.fetches(path):
		return maxSimple, true
	}
	return 0, false
}

// image answers a push of an image: a body or a form. The image is read before the controller takes its turn at writes,
// so a controller that is reading one answers its other requests, and a second update is refused while it does.
func (s *Sim) image(ctx context.Context, r *Request, snap machine.Instant) Answer {
	u := s.writeRules.Update
	target := "push"
	if s.isFormURI(r.Path) {
		target = "multipart"
	}
	now := snap.Now()
	id := u.Ledger.begin(s.id, target, now)
	body, n := r.Stream, r.Length
	if body == nil {
		body, n = bytes.NewReader(r.Body), int64(len(r.Body))
	}
	limit, _ := s.Streams(http.MethodPost, r.Path)
	switch {
	case r.Unread || n > limit:
		a, task := s.updateRefusal(u.TooLarge, s.writeRules.Forms.Malformed.V, PhaseTransfer, now)
		return s.endRefused(id, a, PhaseTransfer, task)
	case n == 0:
		return s.endRefused(id, s.reply(s.writeRules.Forms.Malformed.V, now, ""), PhaseTransfer, nil)
	}
	epoch, free := s.updates.claim(id)
	if !free {
		return s.busy(id, r, now)
	}
	defer s.updates.release(id)
	var (
		sum     [32]byte
		targets []string
		err     error
	)
	if s.isFormURI(r.Path) {
		sum, targets, err = formImage(body, firstValue(r.Header, "Content-Type"), u.MaxImage)
	} else {
		sum, err = pushed(body, u.MaxImage)
	}
	switch {
	case errors.Is(err, errTransfer):
		return s.endAbandoned(id)
	case errors.Is(err, errTooLarge):
		a, task := s.updateRefusal(u.TooLarge, s.writeRules.Forms.Malformed.V, PhaseTransfer, now)
		return s.endRefused(id, a, PhaseTransfer, task)
	case err != nil:
		return s.endRefused(id, s.reply(s.writeRules.Forms.Malformed.V, now, ""), PhaseTransfer, nil)
	}
	named, ok := s.targeted(targets)
	if !ok {
		return s.untargeted(id, now)
	}
	return s.judgedInTurn(ctx, r, id, epoch, sum, named, now)
}

// slotName names one firmware of one component.
type slotName struct{ component, firmware string }

// targeted are the firmware an update's targets name, where the update service honours them, and whether every target
// names firmware the controller flashes: one whose resource the binding shows the version of a slot of. None where the
// service does not honour targets, or they name none, so that the update writes every slot its image sets. A target
// that is empty names nothing.
func (s *Sim) targeted(targets []string) (map[slotName]bool, bool) {
	if s.writeRules.Update.Targets == "" {
		return nil, true
	}
	var named map[slotName]bool
	for _, t := range targets {
		if t == "" {
			continue
		}
		sl, ok := s.slotAt(t)
		if !ok {
			return nil, false
		}
		if named == nil {
			named = map[slotName]bool{}
		}
		named[sl] = true
	}
	return named, true
}

// slotAt is the firmware whose version the resource at path shows, by the binding; only the controller that flashes a
// slot binds it.
func (s *Sim) slotAt(path string) (slotName, bool) {
	if s.binding == nil || s.binding.At == nil {
		return slotName{}, false
	}
	for _, b := range s.binding.At(path) {
		if b.Key.Class() == machine.SlotKey {
			return slotName{b.Key.Owner(), b.Key.Name()}, true
		}
	}
	return slotName{}, false
}

// untargeted is the answer to an update whose targets name firmware the controller does not flash, refused before its
// image is judged.
func (s *Sim) untargeted(id int, now time.Time) Answer {
	a, task := s.updateRefusal(s.writeRules.Update.Targets, s.writeRules.Forms.Unsupported.V, PhaseTransfer, now)
	return s.endRefused(id, a, PhaseTransfer, task)
}

// end ends the run id as set says, once the controller has let go of any claim the run holds, so that one who sees it
// ended may begin another update at once.
func (s *Sim) end(id int, now time.Time, set func(*Run)) {
	s.updates.release(id)
	s.writeRules.Update.Ledger.end(id, now, set)
}

// endRefused ends the run id as refused in phase, with the answer a, and set to say more of it where it is given.
func (s *Sim) endRefused(id int, a Answer, phase string, set func(*Run)) Answer {
	s.end(id, s.clk.Now(), func(run *Run) {
		run.State, run.Phase = RunRefused, phase
		if set != nil {
			set(run)
		}
	})
	return a
}

// endAbandoned ends the run id as abandoned, which is answered with nothing: the client went, or the controller's life ended.
func (s *Sim) endAbandoned(id int) Answer {
	s.end(id, s.clk.Now(), func(run *Run) { run.State = RunAbandoned })
	return Answer{Unanswered: true}
}

// busy is the answer to an update begun while another holds the controller.
func (s *Sim) busy(id int, r *Request, now time.Time) Answer {
	a, task := s.updateRefusal(s.writeRules.Update.Busy, s.writeRules.Forms.Unsupported.V, PhaseTransfer, now, action(r.Path))
	return s.endRefused(id, a, PhaseTransfer, task)
}

// judgedInTurn judges the image of digest sum in its turn at writes, once it has been read: an update that a reset or the
// controller's being down overtook while it was is abandoned, and sets nothing. It is refused where
// its account is gone by then, or has a role that may not make it.
func (s *Sim) judgedInTurn(ctx context.Context, r *Request, id, epoch int, sum [32]byte, named map[slotName]bool,
	now time.Time) Answer {
	digest := hex.EncodeToString(sum[:])
	if !s.writer.take(ctx, writeWaits) {
		return s.endAbandoned(id)
	}
	defer s.writer.give()
	if s.Down() || s.updates.lives() != epoch {
		s.end(id, s.clk.Now(), func(run *Run) { run.State, run.SHA256 = RunAbandoned, digest })
		return Answer{Unanswered: true}
	}
	if !s.mayStill(r) {
		return s.endRefused(id, s.form(s.table.rules.Forbidden, r.Path, s.clk.Now()), PhaseTransfer, nil)
	}
	return s.judged(id, digest, sum, named, now, action(r.Path))
}

// mayStill says whether the account that r was authenticated as may make it with the role it has now.
func (s *Sim) mayStill(r *Request) bool {
	if s.table == nil {
		return true
	}
	s.table.mu.Lock()
	defer s.table.mu.Unlock()
	a := s.table.byID(r.by)
	return a != nil && s.may(a.role, r)
}

// simple answers a SimpleUpdate: it reads the body, fetches the image it names, and then judges it as it would one
// pushed. The fetch is made outside the controller's turn at writes, as an image is read, under the claim on the
// controller, and is abandoned at once if the controller resets or ctx ends, which a move of the node does.
func (s *Sim) simple(ctx context.Context, r *Request, snap machine.Instant) Answer {
	u := s.writeRules.Update
	now := snap.Now()
	id := u.Ledger.begin(s.id, "simple-update", now)
	malformed := func() Answer {
		return s.endRefused(id, s.reply(s.writeRules.Forms.Malformed.V, now, ""), PhaseTransfer, nil)
	}
	if r.Unread || r.Length > maxSimple {
		return malformed()
	}
	body, err := io.ReadAll(io.LimitReader(r.Stream, maxSimple))
	if err != nil {
		return s.endAbandoned(id)
	}
	uri, targets, bad := simpleRequest(body, s.fetchProtocols())
	if bad != nil {
		a := s.reply(*s.verdict(bad.verdict), now, "")
		if bad.prop != "" {
			a = s.reply(*s.verdict(bad.verdict), now, bad.prop, bad.arg, bad.prop)
		}
		return s.endRefused(id, a, PhaseTransfer, nil)
	}
	named, ok := s.targeted(targets)
	if !ok {
		return s.untargeted(id, now)
	}
	epoch, free := s.updates.claim(id)
	if !free {
		return s.busy(id, r, now)
	}
	defer s.updates.release(id)
	fetching, stop := context.WithCancel(ctx)
	defer stop()
	defer s.updates.hold(epoch, stop)()
	sum, err := u.Fetch.get(fetching, uri, u.MaxImage)
	switch {
	case fetching.Err() != nil:
		return s.endAbandoned(id)
	case err != nil:
		a, task := s.fetchFailed(s.clk.Now())
		return s.endRefused(id, a, PhaseTransfer, task)
	}
	return s.judgedInTurn(ctx, r, id, epoch, sum, named, s.clk.Now())
}

// fetchProtocols are the protocols a SimpleUpdate may name: those the fetch reads, and of them only those the action
// advertises, inline or in its ActionInfo, where it advertises any.
func (s *Sim) fetchProtocols() []string {
	ps := s.writeRules.Update.Fetch.Protocols
	adv, stated := Advertised(s.src, updateService, "UpdateService.SimpleUpdate", "TransferProtocol")
	if !stated {
		return ps
	}
	return slices.DeleteFunc(slices.Clone(ps), func(p string) bool { return !slices.Contains(adv, p) })
}

// lives is how many lives of the controller a reset has ended.
func (u *updating) lives() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.epoch
}

// judged is the answer to an update whose image has the digest sum, and settles its run: what the digest names, the
// versions it sets of the firmware named, or of all where none is, or the refusal it is refused by.
func (s *Sim) judged(id int, digest string, sum [32]byte, named map[slotName]bool, now time.Time, act string) Answer {
	u := s.writeRules.Update
	e, held, expecting := u.Ledger.expectation(digest)
	img, found := Image{Sets: e.Sets, Refuse: e.Refuse}, held
	if !held {
		img, found = u.Catalogue[sum]
	}
	stated := expecting || len(u.Catalogue) > 0
	settle := func(set func(*Run)) {
		s.end(id, s.clk.Now(), func(run *Run) {
			run.SHA256 = digest
			set(run)
		})
	}
	var writes []machine.WriteSlot
	if found && img.Refuse == "" {
		writes = u.Slots(img.Sets)
		if named != nil {
			writes = slices.DeleteFunc(writes, func(w machine.WriteSlot) bool {
				return !named[slotName{w.Component, w.Firmware}]
			})
		}
	}
	refuse := func(name, by string) Answer {
		if r := u.Refusals[name]; u.Phases != nil && r.Task != nil {
			return s.refusedInPhases(id, digest, by, *r.Task, writes, now)
		}
		a, task := s.updateRefusal(name, s.writeRules.Forms.Unsupported.V, PhaseVerify, now, act)
		settle(func(run *Run) {
			run.State, run.Phase, run.By = RunRefused, PhaseVerify, by
			if task != nil {
				task(run)
			}
		})
		return a
	}
	// The rules that judge an image refuse here, an armed one first; the protocol's refusals came before it was read,
	// and the machine's come after.
	if name := u.Ledger.armedForm(s.id, componentsOf(writes), func(form string) bool { _, ok := u.Refusals[form]; return ok },
		s.clk.Now()); name != "" {
		return refuse(name, ByAct)
	}
	switch {
	case found && img.Refuse != "":
		if _, stated := u.Refusals[img.Refuse]; !stated {
			return refuse(u.Mismatch, ByImage)
		}
		return refuse(img.Refuse, ByImage)
	case found && len(writes) == 0, !found && stated:
		return refuse(u.Mismatch, ByImage)
	}
	if len(writes) > 0 && u.Follows != nil && !u.Follows(s.m.View(), writes) {
		return refuse(u.Blocked, ByStep)
	}
	if u.Phases != nil && len(writes) > 0 {
		return s.phased(id, digest, writes, now)
	}
	for _, w := range writes {
		res := s.m.Do(machine.Command{From: machine.Source{Kind: machine.Controller, ID: s.id}, Act: w})
		if res.Outcome != machine.Applied {
			a := s.reply(s.writeRules.Forms.Machine.V, now, "")
			settle(func(run *Run) { run.State, run.Phase = RunRefused, PhaseApply })
			return a
		}
	}
	t := s.finishedTask(false, nil, now)
	settle(func(run *Run) {
		run.State, run.Phase, run.Sets, run.Unmapped = RunCompleted, PhaseDone, slotVersions(writes), !found
		run.Task = taskPath(u.Collection, t.id)
	})
	return s.accepted(t, now)
}

// componentsOf are the components writes set a slot of.
func componentsOf(writes []machine.WriteSlot) []string {
	var out []string
	for _, w := range writes {
		out = append(out, w.Component)
	}
	return out
}

// slotVersions is the versions writes set, by component and firmware; none where they are none.
func slotVersions(writes []machine.WriteSlot) map[string]string {
	if len(writes) == 0 {
		return nil
	}
	out := make(map[string]string, len(writes))
	for _, w := range writes {
		out[w.Component+"."+w.Firmware] = w.Version
	}
	return out
}

// updateRefusal is the answer to an update refused by the form name, or by the family's own where it names none, with
// args: an immediate answer, or a Task that ends in an exception in the phase the roost states. It gives what to set
// on the run of a Task made.
func (s *Sim) updateRefusal(name string, family profile.Refusal, phase string, now time.Time, args ...string) (Answer,
	func(*Run)) {
	u := s.writeRules.Update
	r, stated := u.Refusals[name]
	switch {
	case !stated:
		return s.reply(family, now, "", args...), nil
	case r.Now != nil:
		return s.reply(*r.Now, now, ""), nil
	}
	return s.endedTask(*r.Task, now)
}

// endedTask is the answer to an update whose Task ends in an exception as end says, and what to set on its run.
func (s *Sim) endedTask(end TaskEnd, now time.Time) (Answer, func(*Run)) {
	u := s.writeRules.Update
	t := s.finishedTask(true, end.Messages, now)
	return s.accepted(t, now), func(run *Run) {
		run.Phase, run.Task = end.Phase, taskPath(u.Collection, t.id)
	}
}

// transferFailed is the exception a fetch that failed ends a Task in where the roost names no form for it.
var transferFailed = TaskEnd{Phase: PhaseTransfer, Messages: []string{"Update.1.0.TransferFailed"}}

// fetchFailed is the answer to an update whose image could not be fetched, which never says why.
func (s *Sim) fetchFailed(now time.Time) (Answer, func(*Run)) {
	if _, stated := s.writeRules.Update.Refusals[s.writeRules.Update.FetchFailed]; stated {
		return s.updateRefusal(s.writeRules.Update.FetchFailed, profile.Refusal{}, PhaseTransfer, now)
	}
	return s.endedTask(transferFailed, now)
}

func firstValue(h []wire.Header, name string) string {
	v, _ := wire.Get(h, name)
	return v
}
