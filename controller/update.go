// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"bytes"
	"cmp"
	"context"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller/update"
	"github.com/sineferro/tyto/machine"
)

// updateUnfilled are the messages with places that an update's refusal may name with no arguments: roosts do.
var updateUnfilled = []string{"ResourceNotFound", "ResourceAlreadyExists", "PropertyMissing", "PropertyNotWritable",
	"PropertyValueNotInList", "PropertyValueTypeError", "PropertyValueFormatError", "PropertyValueConflict",
	"ActionNotSupported", "QueryParameterValueFormatError", "QueryParameterOutOfRange", unfilled}

// answersUpdates says whether u can be run, and each refusal it states at once is one a controller answers.
func answersUpdates(u *update.Config) bool {
	for _, r := range u.Refusals {
		if r.Now == nil {
			continue
		}
		filled := len(r.Args) == places(message(r.Now.Message).Text) ||
			len(r.Args) == 0 && slices.Contains(updateUnfilled, r.Now.Message)
		if !answerable(*r.Now) || !filled {
			return false
		}
	}
	return u.Valid()
}

// newUpdates has the controller run its updates as cfg says, which may be nil for one that only follows another's.
func (s *Sim) newUpdates(cfg *update.Config) *update.Runner {
	return update.New(update.Controller{ID: s.id, Machine: s.m, Clock: s.clk, Tell: s.clock.tell, Guard: s.guard,
		Itself: s.itself, Reset: s.resetBy, Refusal: s.refusalID, Stops: s.stopsUpdate}, cfg)
}

// carryUpdates has the controller go on with the updates of from, the one it replaces. A controller that takes no updates
// follows them to their end too.
func (s *Sim) carryUpdates(from *Sim) {
	old := cmp.Or(from.updates, from.carried)
	if old == nil {
		return
	}
	if s.updates == nil && s.carried == nil {
		s.carried = s.newUpdates(nil) // kept, so that a controller that replaces this one in turn finds them
	}
	cmp.Or(s.updates, s.carried).Carry(old)
}

// Crashed ends the updates the controller held as its reset does. The controller that replaces it takes none of them on.
func (s *Sim) Crashed() {
	s.crashed.Store(true)
	if u := cmp.Or(s.updates, s.carried); u != nil {
		u.Crash()
	}
}

// NextUpdate is the next instant after now at which an update of the controller's goes on.
func (s *Sim) NextUpdate(now time.Time) (time.Time, bool) {
	if u := cmp.Or(s.updates, s.carried); u != nil {
		return u.Next(now)
	}
	return time.Time{}, false
}

// FollowUpdates has the controller's updates go on as far as the machine now stands, with the resets that it makes by itself for
// them. It must not be called from within a request.
func (s *Sim) FollowUpdates() {
	if u := cmp.Or(s.updates, s.carried); u != nil {
		u.Follow()
	}
}

// writesLocked says whether the update's lock refuses a write while an update verifies or applies: reset says whether it is the
// controller's Manager reset.
func (s *Sim) writesLocked(reset bool) bool {
	if s.updates == nil || s.writeRules.Update.Phases == nil {
		return false
	}
	ph := s.writeRules.Update.Phases
	return (reset && ph.LockReset || !reset && ph.LockWrites) && s.updates.Flashing()
}

// lockedOut is the answer to a write that writesLocked refuses. It reports false where the write goes on.
func (s *Sim) lockedOut(reset bool, now time.Time) (Answer, bool) {
	if !s.writesLocked(reset) {
		return Answer{}, false
	}
	busy := s.writeRules.Update.Refusals[s.writeRules.Update.Busy]
	return s.reply(*busy.Now, now, "", busy.Args...), true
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
		return s.writeRules.Update.MaxImage + update.Envelope, true
	case s.fetches(path):
		return update.MaxSimple, true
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
	id := s.updates.Begin(target, now)
	s.updates.Show(id, update.PayloadOf(r.Method, r.Path, r.Header, ""))
	body, n := r.Stream, r.Length
	if body == nil {
		body, n = bytes.NewReader(r.Body), int64(len(r.Body))
	}
	limit, _ := s.Streams(http.MethodPost, r.Path)
	switch {
	case r.Unread || n > limit:
		a, task := s.updateRefusal(id, u.TooLarge, s.writeRules.Forms.Malformed.V, now)
		return s.endRefused(id, a, update.PhaseTransfer, task)
	case n == 0:
		return s.endRefused(id, s.reply(s.writeRules.Forms.Malformed.V, now, ""), update.PhaseTransfer, nil)
	}
	if a, refused := s.unmet(id, r, now); refused {
		return a
	}
	epoch, free := s.updates.Claim(id)
	if !free {
		return s.busy(id, r, now)
	}
	defer s.updates.Release(id)
	var (
		sum     update.Digest
		targets []string
		err     error
	)
	if s.isFormURI(r.Path) {
		kind, _ := wire.Get(r.Header, "Content-Type")
		sum, targets, err = update.FormImage(body, kind, u.MaxImage, u.Sizes())
	} else {
		sum, err = update.Pushed(body, u.MaxImage, u.Sizes())
	}
	switch {
	case errors.Is(err, update.ErrTransfer):
		return s.endAbandoned(id)
	case errors.Is(err, update.ErrTooLarge):
		a, task := s.updateRefusal(id, u.TooLarge, s.writeRules.Forms.Malformed.V, now)
		return s.endRefused(id, a, update.PhaseTransfer, task)
	case err != nil:
		return s.endRefused(id, s.reply(s.writeRules.Forms.Malformed.V, now, ""), update.PhaseTransfer, nil)
	}
	named, ok := s.targeted(targets)
	if !ok {
		return s.untargeted(id, now)
	}
	return s.judgedInTurn(ctx, r, id, epoch, sum, named, now)
}

// targeted are the firmware an update's targets name, where the update service honours them, and whether every target
// names firmware the controller flashes: one that the service has stand for some, or else whose resource the binding shows
// the version of a slot of. None where the service does not honour targets, or they name none, so that the update writes
// every slot its image sets. A target that is empty names nothing, and a path without its leading slash is the one with it,
// as some clients send it.
func (s *Sim) targeted(targets []string) (map[update.Slot]bool, bool) {
	if s.writeRules.Update.Targets == "" {
		return nil, true
	}
	var named map[update.Slot]bool
	for _, t := range targets {
		if t == "" {
			continue
		}
		path := "/" + strings.TrimPrefix(t, "/")
		slots, stated := s.writeRules.Update.Stands[path]
		if !stated {
			sl, ok := s.slotAt(path)
			if !ok {
				return nil, false
			}
			slots = []update.Slot{sl}
		}
		if named == nil {
			named = map[update.Slot]bool{}
		}
		for _, sl := range slots {
			named[sl] = true
		}
	}
	return named, true
}

// slotAt is the firmware whose version the resource at path shows, by the binding; only the controller that flashes a
// slot binds it. A choice, whose keys are spelled as a slot's, is none.
func (s *Sim) slotAt(path string) (update.Slot, bool) {
	if s.binding == nil || s.binding.At == nil {
		return update.Slot{}, false
	}
	for _, b := range s.binding.At(path) {
		sl := update.Slot{Component: b.Key.Owner(), Firmware: b.Key.Name()}
		if flashes := s.writeRules.Update.Flashes; b.Key.Class() == statekey.SlotKey && (flashes == nil || flashes(sl)) {
			return sl, true
		}
	}
	return update.Slot{}, false
}

// untargeted is the answer to an update whose targets name firmware the controller does not flash, refused before its
// image is judged.
func (s *Sim) untargeted(id int, now time.Time) Answer {
	a, task := s.updateRefusal(id, s.writeRules.Update.Targets, s.writeRules.Forms.Unsupported.V, now)
	return s.endRefused(id, a, update.PhaseTransfer, task)
}

// endRefused ends the run id as refused in phase, with the answer a, and set to say more of it where it is given.
func (s *Sim) endRefused(id int, a Answer, phase string, set func(*update.Run)) Answer {
	s.updates.End(id, func(run *update.Run) {
		run.State, run.Phase = update.RunRefused, phase
		if set != nil {
			set(run)
		}
	})
	return a
}

// endAbandoned ends the run id as abandoned, which is answered with nothing: the client went, or the controller's life ended.
func (s *Sim) endAbandoned(id int) Answer {
	s.updates.End(id, func(run *update.Run) { run.State = update.RunAbandoned })
	return Answer{Unanswered: true}
}

// lacks is the name of the refusal for the first thing that the service requires for an update and that does not hold. It
// reports false where all of it does.
func (s *Sim) lacks() (refusal string, lacking bool) {
	view := s.m.View()
	for _, q := range s.writeRules.Update.Requires {
		if !machine.Met(view.Value, q.That) {
			return q.Refusal, true
		}
	}
	return "", false
}

// unmet is the answer to an update while something that the service requires does not hold. It reports false where all of it
// does.
func (s *Sim) unmet(id int, r *Request, now time.Time) (Answer, bool) {
	refusal, lacking := s.lacks()
	if !lacking {
		return Answer{}, false
	}
	a, task := s.updateRefusal(id, refusal, s.writeRules.Forms.Unsupported.V, now, action(r.Path))
	return s.endRefused(id, a, update.PhaseTransfer, task), true
}

// stopsUpdate says whether a lockdown, or what the service requires, refuses by now an update that was answered before its image
// came, and the messages that its Task is to say it by.
func (s *Sim) stopsUpdate() (messages []string, stopped bool) {
	form := s.writeRules.Forms.Lockdown.V
	if !s.lockedDown() {
		refusal, lacking := s.lacks()
		if !lacking {
			return nil, false
		}
		r, stated := s.writeRules.Update.Refusals[refusal]
		switch {
		case r.Task != nil:
			return r.Task.Messages, true
		case stated:
			form = *r.Now
		default:
			form = s.writeRules.Forms.Unsupported.V
		}
	}
	if id := s.messageID(form); id != "" {
		messages = []string{id}
	}
	return messages, true
}

// busy is the answer to an update begun while another holds the controller.
func (s *Sim) busy(id int, r *Request, now time.Time) Answer {
	a, task := s.updateRefusal(id, s.writeRules.Update.Busy, s.writeRules.Forms.Unsupported.V, now, action(r.Path))
	return s.endRefused(id, a, update.PhaseTransfer, task)
}

// judgedInTurn judges the image of digest sum in its turn at writes, once it has been read: an update that a reset or the
// controller's being down overtook while it was is abandoned, and sets nothing. It is refused where its account is gone by then,
// or has a role that may not make it, and by a lockdown or a requirement as one that comes then is.
func (s *Sim) judgedInTurn(ctx context.Context, r *Request, id, epoch int, sum update.Digest, named map[update.Slot]bool,
	now time.Time) Answer {
	digest := hex.EncodeToString(sum.Whole[:])
	if !s.writer.take(ctx, writeWaits) {
		return s.endAbandoned(id)
	}
	defer s.writer.give()
	if s.Down() || s.updates.Lives() != epoch {
		s.updates.End(id, func(run *update.Run) { run.State, run.SHA256 = update.RunAbandoned, digest })
		return Answer{Unanswered: true}
	}
	if !s.mayStill(r) {
		return s.endRefused(id, s.form(s.table.rules.Forbidden, r.Path, s.clk.Now()), update.PhaseTransfer, nil)
	}
	if s.lockedDown() {
		return s.endRefused(id, s.reply(s.writeRules.Forms.Lockdown.V, s.clk.Now(), ""), update.PhaseTransfer, nil)
	}
	if a, refused := s.unmet(id, r, s.clk.Now()); refused {
		return a
	}
	return s.judged(id, sum, named, now, action(r.Path))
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
// controller, and is abandoned at once if the controller resets or ctx ends, which a move of the node does. A service that
// fetches in the background answers first, and what is wrong with the image then ends the Task.
func (s *Sim) simple(ctx context.Context, r *Request, snap machine.Instant) Answer {
	u := s.writeRules.Update
	now := snap.Now()
	id := s.updates.Begin("simple-update", now)
	malformed := func() Answer {
		return s.endRefused(id, s.reply(s.writeRules.Forms.Malformed.V, now, ""), update.PhaseTransfer, nil)
	}
	if r.Unread || r.Length > update.MaxSimple {
		return malformed()
	}
	body, err := io.ReadAll(io.LimitReader(r.Stream, update.MaxSimple))
	if err != nil {
		return s.endAbandoned(id)
	}
	uri, targets, bad := update.SimpleRequest(body, s.fetchProtocols())
	if bad != nil {
		if bad.Fault == update.NotSimple {
			return malformed()
		}
		form := s.writeRules.Forms.NotInList.V
		if bad.Fault == update.NotAddress {
			form = s.writeRules.Forms.Format.V
		}
		return s.endRefused(id, s.reply(form, now, bad.Property, bad.Value, bad.Property), update.PhaseTransfer, nil)
	}
	s.updates.Show(id, update.PayloadOf(r.Method, r.Path, r.Header, update.SimpleShown(body)))
	named, ok := s.targeted(targets)
	if !ok {
		return s.untargeted(id, now)
	}
	if a, refused := s.unmet(id, r, now); refused {
		return a
	}
	epoch, free := s.updates.Claim(id)
	if !free {
		return s.busy(id, r, now)
	}
	if u.Fetch.Background {
		t, begun := s.updates.Fetch(id, epoch, uri, named, now)
		if !begun {
			return s.endAbandoned(id)
		}
		return s.accepted(t, now)
	}
	defer s.updates.Release(id)
	fetching, stop := context.WithCancel(ctx)
	defer stop()
	defer s.updates.Hold(epoch, stop)()
	sum, err := u.Fetch.Get(fetching, uri, u.MaxImage, u.Sizes())
	switch {
	case fetching.Err() != nil:
		return s.endAbandoned(id)
	case err != nil:
		a, task := s.fetchFailed(id, s.clk.Now())
		return s.endRefused(id, a, update.PhaseTransfer, task)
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

// judged is the answer to an update whose image has the digest sum, and settles its run: the versions the image sets of the
// firmware named, or of all where none is, or the refusal it is refused by.
func (s *Sim) judged(id int, sum update.Digest, named map[update.Slot]bool, now time.Time, act string) Answer {
	u := s.writeRules.Update
	j := s.updates.Judge(sum, named)
	switch {
	case j.By == "":
		t, res := s.updates.Take(id, j, now)
		if res.Outcome != machine.Applied {
			return s.reply(s.refusedBy(res), now, "")
		}
		return s.accepted(t, now)
	case u.Phases != nil && u.Refusals[j.Refusal].Task != nil:
		return s.accepted(s.updates.RefuseInPhases(id, j, now), now)
	}
	a, task := s.updateRefusal(id, j.Refusal, s.writeRules.Forms.Unsupported.V, now, act)
	return s.endRefused(id, a, update.PhaseVerify, func(run *update.Run) {
		run.SHA256, run.By = j.SHA256, j.By
		if task != nil {
			task(run)
		}
	})
}

// updateRefusal is the answer to the update id refused by the form name, or by the family's own where it names none, with
// args: an immediate answer, or a Task that ends in an exception in the phase the roost states. It gives what to set
// on the run of a Task made.
func (s *Sim) updateRefusal(id int, name string, family profile.Refusal, now time.Time,
	args ...string) (Answer, func(*update.Run)) {
	u := s.writeRules.Update
	r, stated := u.Refusals[name]
	switch {
	case !stated:
		return s.reply(family, now, "", args...), nil
	case r.Now != nil:
		return s.reply(*r.Now, now, "", r.Args...), nil
	}
	return s.endedTask(id, *r.Task, now)
}

// endedTask is the answer to the update id, whose Task ends in an exception as end says, and what to set on its run.
func (s *Sim) endedTask(id int, end update.TaskEnd, now time.Time) (Answer, func(*update.Run)) {
	u := s.writeRules.Update
	t := s.updates.FinishedTask(id, true, end.Messages, now)
	return s.accepted(t, now), func(run *update.Run) {
		run.Phase, run.Task = end.Phase, u.TaskPath(t.ID)
	}
}

// fetchFailed is the answer to the update id, whose image could not be fetched, which never says why.
func (s *Sim) fetchFailed(id int, now time.Time) (Answer, func(*update.Run)) {
	if _, stated := s.writeRules.Update.Refusals[s.writeRules.Update.FetchFailed]; stated {
		return s.updateRefusal(id, s.writeRules.Update.FetchFailed, profile.Refusal{}, now)
	}
	return s.endedTask(id, update.TransferFailed, now)
}

func (s *Sim) upload(path string) bool {
	return path != "" && (path == s.uploads.push || path == s.uploads.form || path == s.uploads.simple)
}

// updateService is where a capture holds the update service.
const updateService = "/redfish/v1/UpdateService"

// uploadURIs are the upload targets the update service names: its push URI, its multipart push URI and its SimpleUpdate
// action.
type uploadURIs struct{ push, form, simple string }

func uploadsOf(src Recorded) uploadURIs {
	res, ok := src.Captured(updateService)
	var u struct {
		Push    string `json:"HttpPushUri"`
		Multi   string `json:"MultipartHttpPushUri"`
		Actions struct {
			Simple struct {
				Target string `json:"target"`
			} `json:"#UpdateService.SimpleUpdate"`
		} `json:"Actions"`
	}
	if !ok || strictly(res.Body, &u) != nil {
		return uploadURIs{}
	}
	return uploadURIs{u.Push, u.Multi, u.Actions.Simple.Target}
}
