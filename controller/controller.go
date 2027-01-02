// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"context"
	"crypto/tls"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/libhootl/redfish"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller/update"
	"github.com/sineferro/tyto/machine"
)

// Sim is a simulated controller.
type Sim struct {
	src       Recorded // the capture as Opaque holds it
	captured  Recorded // the capture with its defects' bytes, for the answer to a GET of one
	errs      profile.Errors
	m         machine.Machine
	route     func(path string) Relayer
	relays    []Relayer // every one that route may name; none where that is not known
	reads     *Reads
	binding   *Binding
	tagSeed   []byte        // the key a seeded tag is drawn under in the controller's first life
	lives     atomic.Uint64 // the reboots since, each a life of its own tags
	checks    checks
	table     *table         // nil for a controller that answers any client, as one reached only through a relay does
	sessions  string         // the session collection the capture names
	uploads   uploadURIs     // the update service's upload targets
	updates   *update.Runner // what it holds of its updates; nil where it takes none
	carried   *update.Runner // where it takes none, the updates of a controller it replaced that it follows to their end
	crashed   atomic.Bool    // a crash ended it, so that nothing it timed may act
	priv      *privileges    // what the captured privilege map says writes need; nil where it holds none
	accts     string         // the account collection the account service names; "" where it names none below itself
	acctTags  accountTags
	roles     string // the role collection
	pins      Pins
	pinWrites bool // a PATCH is pinned, not refused
	ipmi      IPMI // wmu guards what it says so of
	clock     *wallClock
	shows     shownClock   // where a client sets the clock, none for none
	running   []shownClock // each place that shows it, that of shows too
	ntpAt     Place
	writer    turn // held by the one write under way

	writeRules *Writes
	reports    *Reports
	apart      *apart
	acCycle    func(computer string)
	asOwn      func(do func())
	boot       time.Duration
	id         string          // the controller's platform id on the machine; "" for one that does not boot on it
	own        []string        // the parts that hold the controller's own image, which it answers nothing while one is dark
	part       string          // the part that it is, "" where the hardware has none
	first      func() bool     // that part is the one captured; nil where there is none
	out        statekey.Key    // which the machine holds while that is out; "" for none
	rebooted   func(by string) // is called as each reboot ends, whether or not the machine took a reset of it
	guard      func(f func())  // runs each of its goroutines
	clk        clock.Clock     // the node's clock, which all that it measures runs on, and its own clock refers to
	book       *logbook        // the logs it grows and the events it sends; nil for none

	wmu       sync.Mutex // guards the fields below
	locked    bool
	downUntil time.Time // the end of the boot that follows a reset, until when the controller answers nothing
	holding   bool      // down with no end, until Hold's release
	cycling   bool      // down for an AC cycle it handed on, until the cycle is over
	cycle     string    // the computer of the AC cycle a request hands on once it gives its turn
	store     []StoredValue
	served    *ServiceCertificate // the certificate and key its service presents in place of the node's own; nil for none
	unmod     []UnmodelledWrite
	unlisted  int
	// presented is served as a handshake takes it, read with no lock held, so that a handshake waits on no write.
	presented atomic.Pointer[tls.Certificate]

	made made // what another of its kind starts with
}

// New returns a controller answering from src, in the error forms errs, whose sessions and boot run on clk, the
// node's clock, which m shares, as does the controller's own clock until it is set. It refuses no clock, sessions whose cap or
// timeout is not positive, and writes with a form it cannot answer.
func New(src Recorded, errs profile.Errors, m machine.Machine, clk clock.Clock, opts ...Option) (*Sim, error) {
	if clk == nil {
		return nil, errClock
	}
	set := settings{guard: func(f func()) { f() }, asOwn: func(do func()) { do() }}
	for _, o := range opts {
		o(&set)
	}
	if set.writes != nil && !set.writes.complete() {
		return nil, ErrWrites
	}
	if set.writes != nil && set.id == "" {
		return nil, errWriteID
	}
	captured := src
	src = Opaque(src)
	s := &Sim{src: src, captured: captured, errs: errs, m: m, route: set.route, relays: set.relays, reads: set.reads,
		binding: set.binding, tagSeed: set.tagSeed, pins: set.pins, pinWrites: set.pinWrites, writeRules: set.writes,
		reports: set.reports, priv: readPrivileges(src), boot: set.boot, id: set.id, own: set.own, part: set.part,
		first:    set.first,
		rebooted: set.rebooted, guard: set.guard, clk: clock.Guarded(clk, set.guard),
		clock: &wallClock{m: m, of: set.clockOf}, acCycle: set.acCycle, asOwn: set.asOwn}
	if s.part != "" {
		s.out = statekey.Faulted(s.part, statekey.FaultAbsent)
	}
	s.ipmi.log.clk = s.clk
	s.reports.goBy(s.clock, s.out)
	if set.binding != nil {
		s.apart = newApart(m, set.binding.Apart)
	}
	s.accts, s.roles = readLinks(src)
	s.acctTags = accountTagsOf(src, s.accts)
	s.sessions = SessionCollection(src)
	s.uploads = uploadsOf(src)
	if set.writes != nil && set.writes.Update != nil {
		s.updates = s.newUpdates(set.writes.Update)
	}
	served := set.ipmi != nil && set.sessions != nil
	if set.sessions != nil {
		t, err := newTable(*set.sessions, set.ipmi, src, clk.Now)
		if err != nil {
			return nil, err
		}
		if t.rules.ByName && set.writes != nil && s.accts != "" &&
			slices.ContainsFunc(t.accounts, func(a *account) bool { return !t.names(a.name) }) {
			return nil, ErrAccountName
		}
		t.kept = s.storeNow
		s.table, s.ipmi.users = t, t
	}
	if served {
		if err := s.newIPMIUsers(*set.ipmi, set.sessions.Accounts); err != nil {
			return nil, err
		}
	}
	b, err := s.newLogbook(set.writes)
	if err != nil {
		return nil, err
	}
	s.book = b
	if served {
		if err := s.newIPMICommands(*set.ipmi); err != nil {
			return nil, err
		}
	}
	s.newRunning(set.managers)
	s.clock.now.Store(&reading{ref: s.ntpOn(nil, m.View())})
	s.made = s.start()
	return s, nil
}

// Do answers one request on a view of the machine of its own. A controller that keeps sessions answers only the open
// paths without credentials, logs every request, and answers the session table itself; anything else it answers, or
// relays to the relay that owns the path. While that relay is shut, the path answers 503 in its not-ready form.
// Writes are taken one at a time in the order they arrive, each from its turn to its answer, so they take effect in
// the order the log lists them. A write whose context ends while it waits is left unanswered and never takes its
// turn. A controller whose machine has no AC answers nothing and logs nothing. One down after resetting itself
// answers no read and logs nothing; one that judges writes answers a write in the family's not-ready form, touching
// nothing. A HEAD is answered as a GET is, the body included, whose length the view states and which it leaves out; the
// log lists it as a HEAD.
func (s *Sim) Do(ctx context.Context, r *Request) Answer {
	if s.Down() {
		return s.booting(r)
	}
	// An image takes its turn once it is read, which may be long, and so does what else is streamed here. A SimpleUpdate
	// handed over with no stream is an ordinary write.
	_, own := s.Streams(r.Method, r.Path)
	if !own && r.Body != nil && r.Stream != nil {
		read := *r // a relayed controller is handed what the view read, as it is over HTTPS
		read.Stream, read.Length = nil, 0
		r = &read
	}
	if writes[r.Method] && (!own || r.Stream == nil && s.fetches(r.Path)) {
		if !s.writer.take(ctx, writeWaits) {
			return Answer{Unanswered: true}
		}
		defer s.handOn()
		defer s.writer.give()
		// A reset may have taken the controller down while the write waited its turn.
		if s.Down() {
			return s.booting(r)
		}
	}
	as := asGet(r)
	view := s.view(as)
	if s.table == nil {
		if a, refused := s.gate(as, view.Machine); refused {
			return a
		}
		return s.dispatch(ctx, as, view)
	}
	c := presented(r.Header)
	e := s.table.arrive(r, c.kind)
	var a Answer
	defer func() { s.table.finish(e, a.Status, a.Pinned) }() // a request that panics is logged as one with no answer
	a = s.authorised(ctx, as, c, view)
	return a
}

// asGet is r, or for a HEAD a copy of it that asks for a GET: the view still needs the method it was sent with, to leave the
// body out.
func asGet(r *Request) *Request {
	if r.Method != http.MethodHead {
		return r
	}
	get := *r
	get.Method = http.MethodGet
	return &get
}

// booting is the answer to r while the controller is down: none without AC, while held or while an AC cycle it handed on
// is under way, and as it boots otherwise.
func (s *Sim) booting(r *Request) Answer {
	s.wmu.Lock()
	held := s.holding || s.cycling
	s.wmu.Unlock()
	if snap := s.m.View(); s.writeRules == nil || !writes[r.Method] || held || unpowered(snap, s.out) || s.bricked(snap) {
		return Answer{Unanswered: true}
	}
	return s.reply(s.writeRules.Forms.NotReady.V, s.clk.Now(), "")
}

func (s *Sim) authorised(ctx context.Context, r *Request, c credentials, view View) Answer {
	if r.Method == http.MethodGet && redfish.NeedsNoLogin(r.Path) {
		if c.kind == "none" || !s.known(c) {
			// Without credentials an open path is read alone: a query must not reach what credentials guard.
			alone := *r
			alone.RawQuery = ""
			r = &alone
		}
		return s.dispatch(ctx, r, view)
	}
	a, ok, p := s.serveSessions(r, c)
	if ok {
		return s.queriedLive(ctx, r, a, view)
	}
	r.by = p.id
	if a, refused := s.gate(r, view.Machine); refused {
		return a
	}
	if a, ok := s.serveAccounts(r, p, view.Machine.Now()); ok {
		return s.queriedLive(ctx, r, a, view)
	}
	return s.dispatch(ctx, r, view)
}

func (s *Sim) known(c credentials) bool {
	s.table.mu.Lock()
	defer s.table.mu.Unlock()
	_, ok := s.table.authenticate(c)
	return ok
}

func (s *Sim) dispatch(ctx context.Context, r *Request, view View) Answer {
	if a, ok := s.unreadQuery(ctx, r); ok {
		return a
	}
	rl := s.relayOf(r.Path)
	switch {
	case rl == nil:
		return s.Answer(ctx, r, view)
	case rl.Open(view.Machine):
		return rl.Relay(ctx, r, view)
	}
	return s.notReady(rl, view.Machine)
}

// Answer answers one request as of view. A read gets what was captured, as the pins make it. A write has no binding
// behind it in a replay: a path captured as a failure answers it with that failure, and a captured resource refuses
// it, or in pin mode stores a PATCH of it as pins. Answer is the controller's answer alone: it skips the down check,
// the sessions and their gate, and the writer turn Do takes, so a write it answers does not wait for an operator's
// Reset or Restore of this controller and may land in the middle of one. Only a caller that already holds the
// requester's own turn and credentials, as a relay answering for its owner does, may use it. It takes a HEAD as Do does.
func (s *Sim) Answer(ctx context.Context, r *Request, view View) Answer {
	r = asGet(r)
	if s.updates != nil {
		switch {
		case r.Method == http.MethodPost && (s.isPush(r.Path) || s.isFormURI(r.Path)):
			return s.image(ctx, r, view.Machine)
		case r.Method == http.MethodPost && s.fetches(r.Path) && (r.Stream != nil || r.Unread):
			return s.simple(ctx, r, view.Machine)
		case r.Method == http.MethodGet:
			if a, ok := s.monitorAnswer(r, view); ok { // ahead of the Tasks, as it may be below its own
				return a
			}
			if a, ok := s.taskAnswer(r, view); ok {
				return s.queried(ctx, r, a, view)
			}
		}
	}
	if s.writeRules != nil && writes[r.Method] {
		reset := s.writeRules.Manager != "" && r.Path == s.writeRules.Manager+"/Actions/Manager.Reset"
		if a, refused := s.lockedOut(reset, view.Machine.Now()); refused {
			return a
		}
		if a, taken := s.write(r, view.Machine); taken {
			return a
		}
	}
	if a, ok := s.eventRead(r, view); ok {
		return s.queried(ctx, r, a, view)
	}
	view = s.timing(view)
	gone := s.unlisting(r.Path, view.Machine) == profile.Dropped // not found while its reading cannot be read
	res, ok := s.src.Captured(r.Path)
	if res.Defect && r.Method == http.MethodGet {
		res, ok = s.captured.Captured(r.Path)
	}
	grown := false // a grown log answers it in place of the capture
	if r.Method == http.MethodGet {
		if g, held, mine := s.grownAt(r.Path, view); mine && (!held || g.Status != 0) {
			res, ok, grown = g, held, true
			if c, captured := s.src.Captured(r.Path); captured && held {
				res = s.tagged(r.Path, Resource{Status: g.Status, Header: c.Header, Body: c.Body}, c.Body, g.Body, view)
			}
		}
	}
	var pinned []string           // the pointers of the pins applied to res
	kept, changed := false, false // whether the store changed res, and whether anything did
	if grown {
		kept, changed = true, true
	} else if ok && !gone && r.Method == http.MethodGet && res.Status/100 == 2 {
		res, pinned, kept, changed = s.asServed(r.Path, res, view)
	}
	var a Answer
	switch {
	case r.Method != http.MethodGet && !writes[r.Method]:
		a = Answer{Status: http.StatusMethodNotAllowed}
	case gone:
		a = s.notFound(r.Path)
	case !ok && r.Method != http.MethodGet && s.acts(r.Path):
		a = s.notAllowed(r.Method, Resource{})
	case !ok && r.Method == http.MethodGet && r.RawQuery != "" && s.reads != nil && !InSessions(r.Path, s.sessions):
		c, held := s.src.Query(r.Path, r.RawQuery)
		if !held {
			a = s.notFound(r.Path)
			break
		}
		c, pinned, _, _ := s.asServed(r.Path, c, view)
		a = answerOf(c)
		a.Pinned = len(pinned) > 0
	case !ok:
		a = s.notFound(r.Path)
	case r.Method == http.MethodGet && res.Status/100 == 2 && s.reads != nil:
		var relayed bool
		if a, relayed = s.read(ctx, r, res, pinned, kept, changed, view); relayed {
			return a
		}
		if grown && len(a.Body) > s.reads.Bounds.Bytes { // many entries, each whole
			s.reads.Bounded()
			done := a.Done
			a = s.queryRefusal(expansion(s.reads.Queries, redfish.ResourceTypeOf(res.Body)).Refusal, r, a)
			a.Done = done
		}
	case r.Method == http.MethodGet || res.Status/100 != 2:
		a = answerOf(res)
		a.Pinned = len(pinned) > 0
	case r.Method == http.MethodPatch && s.pinWrites && s.pin(r):
		a = Answer{Status: http.StatusNoContent, Pinned: true,
			Header: borrowed(typed(s.src.Head(), profile.Empty), http.StatusNoContent)}
	default:
		a = s.notAllowed(r.Method, res)
	}
	a.Header = Dated(a.Header, s.Time(view))
	return a
}

// pin stores a PATCH of a captured resource as pins, one for each property it sets, and reports whether it did.
func (s *Sim) pin(r *Request) bool {
	values, ok := patched(r.Body)
	return ok && s.pins.Write(r.Path, values)
}

// writes are the methods a replay refuses as writes; any other but a read is not allowed, and carries no body.
var writes = map[string]bool{http.MethodPatch: true, http.MethodPut: true, http.MethodPost: true, http.MethodDelete: true}

// acts says whether path is an action of a resource the capture holds, its own or an OEM one, which a write
// reaches as that resource.
func (s *Sim) acts(path string) bool {
	owner, action, ok := strings.Cut(path, "/Actions/")
	action = strings.TrimPrefix(action, "Oem/")
	if !ok || action == "" || strings.Contains(action, "/") {
		return false
	}
	res, ok := s.src.Captured(owner)
	return ok && res.Status/100 == 2
}

// Dated is head with its Date at, in RFC 7231 form, where the head has its first one; at the end where it has none. An answer
// carries one, whatever its capture does.
func Dated(head []wire.Header, at time.Time) []wire.Header {
	date := at.UTC().Format(http.TimeFormat)
	out := make([]wire.Header, 0, len(head)+1)
	found := false
	for _, h := range head {
		if strings.EqualFold(h.Name, "Date") {
			if found {
				continue
			}
			h, found = wire.Header{Name: h.Name, Value: date}, true
		}
		out = append(out, h)
	}
	if !found {
		out = append(out, wire.Header{Name: "Date", Value: date})
	}
	return out
}

// Clock is the time on the controller's clock.
func (s *Sim) Clock() time.Time { return s.clock.tell(s.clk.Now()) }
