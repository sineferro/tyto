// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/binary"
	"encoding/json/jsontext"
	"errors"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/ipmi"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/wire"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/internal/nodeclock"
	"github.com/sineferro/tyto/internal/rfbody"
	"github.com/sineferro/tyto/machine"
)

// Request is one protocol request as a view hands it over: the path and query undecoded, the body read in full.
// Three hands fill it, in the order of its fields: the view sets those down to Lost, the node that serves the view sets
// Stale, and the controller keeps what is unexported.
//
// Write is the body of a PATCH, PUT, POST or DELETE as the view parsed it; nil for any other method, and for a
// body that is not one JSON object within the view's bounds. Unread marks a request whose declared body was over
// the view's cap: its body was never read, and the view closes the connection once it is answered.
type Request struct {
	Method, Path, RawQuery string
	Header                 []wire.Header
	Body                   []byte
	Write                  *Write
	Unread                 bool
	Fault                  string // the protocol fault the view applies to it, which the log marks; "" for none
	// Stream is the body of a request the controller reads itself, exactly Length bytes: Body, Write and Unread are
	// then not set, but by a view that had read the body before it knew how it would be taken. A body left unread closes
	// the connection once the request is answered.
	Stream io.Reader
	Length int64
	// Abort ends the reads of Stream at once, as a client that went away would, so that nothing waits on a slow one.
	Abort func()
	// Lost is how many times the surface had lost the sessions it held as it handed the request over, as EndSessions
	// counts them; 0 for a surface that never does.
	Lost int

	// Stale gives what a stale surface froze, or nil while it is not stale: a read answers on it in place of the machine.
	// It is asked as the read takes its view, after any wait, and set for reads alone: a write is judged on the machine
	// as it stands.
	Stale func() *Frozen

	frozen *Frozen // what Stale gave as the read last took its view
	by     string  // the id of the account it was authenticated as
}

// Frozen is the views a surface froze as it went stale, at At: the exposing controller's own, and that of each relayed
// controller that keeps a view of its own, by id. A relayed controller that keeps none answers on the truth beneath
// the exposing controller's. Each view is a Remembering one, where a read is to show what its controller held too.
type Frozen struct {
	At      time.Time
	Own     machine.Instant
	Relayed map[string]machine.Instant
}

// Frozen is what r answers on in place of the machine, as Stale gave it when r last took its view; nil for none.
func (r *Request) Frozen() *Frozen { return r.frozen }

// view is the machine as a read of r is answered on.
func (s *Sim) view(r *Request) machine.Instant {
	r.frozen = nil
	if r.Stale != nil {
		r.frozen = r.Stale()
	}
	if r.frozen != nil {
		return r.frozen.Own
	}
	return s.m.View()
}

// Answer is what the controller says, before any protocol framing.
type Answer struct {
	Status int
	Header []wire.Header
	Body   []byte
	Parts  [][]byte // a body built in parts, written after Body
	// Feed is a body that goes on: each part sent on it is written as it comes, after Body and Parts and with no length,
	// until it is closed, the client goes or the life of the answer's controller ends.
	Feed <-chan []byte
	Done func() // when set, called once the answer is written or dropped
	// Waited, when set, is called by a listener as it begins to write the answer. It has hurry called when a move or a
	// restore begins to wait for the answer to be written, at once where one does already.
	Waited func(hurry func())
	Pinned bool   // an operator's pin changed it, or it set one
	Coding string // the content coding the view sends the body in, gzip or deflate; empty for none
	// Unanswered is no answer at all: the controller is down, and the view drops the connection.
	Unanswered bool
	// Standin is this controller's not-ready answer in place of a relayed one that is down, booting or shut: nothing
	// placed on the relayed controller, such as a fault, answers through it.
	Standin bool
}

// Resource is one captured answer, served as it was recorded.
type Resource struct {
	Status int
	Header []wire.Header
	Body   []byte
	// Coding is the content coding the body came in, gzip or deflate, which an answer of it is sent in; empty for none.
	Coding string
	// Defect is a body the capture holds on purpose that strict JSON refuses: it is answered as captured and read as
	// JSON by nothing, as one that is no JSON is.
	Defect bool
}

// Recorded holds what one controller answered in the capture.
type Recorded interface {
	// Captured is the answer captured at path, a resource or a failure.
	Captured(path string) (Resource, bool)
	// Query is the answer captured at path with exactly the query string query.
	Query(path, query string) (Resource, bool)
	// Example is a captured not-found answer in form f, whose head, and body for a form with no path in it,
	// stand for any path's.
	Example(f profile.Form) (Resource, bool)
	// Head is the head the controller answers with where the capture holds no answer of its own.
	Head() []wire.Header
}

// Opaque is src with each defect it holds bodiless, so that a read of one finds no JSON there, as in a body that is not
// JSON. A controller reads its capture through it, and only its answer to a GET of the defect takes the bytes captured.
func Opaque(src Recorded) Recorded { return opaque{src} }

type opaque struct{ Recorded }

func (o opaque) Captured(path string) (Resource, bool) {
	r, ok := o.Recorded.Captured(path)
	if r.Defect {
		r.Body = nil
	}
	return r, ok
}

// Relayer answers for another controller's tree, on the exposing controller's view of the machine, while it is open.
type Relayer interface {
	Open(snap machine.Instant) bool
	Relay(ctx context.Context, r *Request, snap machine.Instant) Answer
	// Failure is the relayed controller's error at status for path, as the relay passes it on.
	Failure(path string, status int, snap machine.Instant) Answer
	// NotReady is the body the exposing controller answers a path the relay owns with while it is shut; empty for
	// the exposing controller's own general error.
	NotReady() []byte
	// Queries are how deep an expand inlines the relayed controller's resources.
	Queries() profile.Queries
	// Owner is the relayed controller, whose clock its resources show wherever they are inlined; nil where there is none.
	Owner() *Sim
}

// Account is one account that may log in.
type Account struct {
	UserName, Password, RoleID string
}

// Sessions are what a controller that authenticates its clients is built with.
type Sessions struct {
	Seed     []byte // session ids and tokens derive from it; empty draws one from the system
	Accounts []Account
	// Profile is the family's session limits and the forms its refusals take. Its Timeout is the idle timeout, which a
	// capture's own SessionTimeout takes the place of in the profile the node gives.
	Profile profile.Sessions
	// UnauthorizedPath is the path the Unauthorized body names; an answer to another path names that path there.
	UnauthorizedPath string
	// IPMI says that the controller serves IPMI over LAN too, at this level of its node or at another that the node may be
	// moved to, so that it holds each account's password as IPMI needs it, and gives each account an IPMI user id.
	IPMI bool
	// LAN is the place that says whether IPMI over LAN is enabled, which the capture must hold as a boolean; none where
	// nothing turns it off.
	LAN Place
	// SplitUsers says that the users of IPMI are a table of their own, which starts as Accounts are. It counts only with IPMI.
	SplitUsers bool
	// Levels are the highest level over IPMI of an account of each role. A role not named has no access.
	Levels map[string]ipmi.Privilege
	// Channel is how the IPMI channel may be used until it is set.
	Channel ipmitable.ChannelAccess
	// SOL is how serial over LAN is served until that is set, nil where it is not.
	SOL *ipmitable.SOLSettings
	// Chassis is what IPMI's device and chassis commands are of, zero where the controller serves no IPMI at this level.
	Chassis Chassis
	// Sensors are the sensors of IPMI that have a reading, each of an id of its own.
	Sensors []Sensor
	// Devices are the FRU inventory devices of IPMI, each of an id of its own.
	Devices []Device
	// LANParameters are the parameters of IPMI's LAN configuration that a set may state, each of a number of its own.
	LANParameters []LANParameter
	// Suites are the ids of the cipher suites that IPMI offers, in their order.
	Suites []uint8
	// OEM are the OEM and group-extension commands of IPMI, whose fields read a version as Revision does.
	OEM      []OEMCommand
	Revision profile.Revision
	// Locks has a login over IPMI count for the lockout of its account: a failed one toward it, and a right one clears the count.
	Locks bool
	// BadPasswords has the LAN configuration tell the policy of that lockout.
	BadPasswords bool
	// SEL is the system event log of IPMI, zero for none.
	SEL SEL
}

// LogEntry is one request as the controller took it, in arrival order. It never holds a credential.
type LogEntry struct {
	Method, Path, RawQuery string
	Auth                   string // the credential presented: "none", "basic", "token" or "other"
	Status                 int
	At, Done               time.Time // on the node clock
	Fault                  string    // the protocol fault applied to it; "" for none
	Pinned                 bool      // an operator's pin changed the answer, or the request set one
}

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
	table     *table      // nil for a controller that answers any client, as one reached only through a relay does
	users     *table      // the users of IPMI: table, or a table of their own, which has no session and no request
	sessions  string      // the session collection the capture names
	uploads   uploadURIs  // the update service's upload targets
	updates   *updating   // what it holds of its updates; nil where it takes none
	carried   *updating   // where it takes none, the updates of a controller it replaced that it follows to their end
	crashed   atomic.Bool // set by a crash: a Crashed that panicked may leave an update held, which no clear may wake
	priv      *privileges // what the captured privilege map says writes need; nil where it holds none
	accts     string      // the account collection the account service names; "" where it names none below itself
	roles     string      // the role collection
	pins      Pins
	pinWrites bool // a PATCH is pinned, not refused
	ipmiLog   ipmiLog
	channel   *channel // nil where Sessions.IPMI is not set
	serial    *serial  // nil where Sessions.SOL is
	sensors   *sensors // nil for none
	devices   []Device
	oem       []OEMCommand
	revision  profile.Revision // of a field of oem
	clock     *wallClock
	shows     shownClock   // where a client sets the clock, none for none
	running   []shownClock // each place that shows it, that of shows too
	ntpAt     Place
	writer    turn // held by the one write under way

	writeRules *Writes
	reports    *Reports
	apart      *apart
	wmu        sync.Mutex // guards the fields below
	locked     bool
	downUntil  time.Time // the end of the boot that follows a reset, until when the controller answers nothing
	lan        lanSwitch
	chassis    chassis
	options    bootOptions
	params     lanParameters
	holding    bool   // down with no end, until Hold's release
	cycling    bool   // down for an AC cycle it handed on, until the cycle is over
	cycle      string // the computer of the AC cycle a request hands on once it gives its turn
	acCycle    func(computer string)
	boot       time.Duration
	id         string          // the controller's platform id on the machine; "" for one that does not boot on it
	own        []string        // the parts that hold the controller's own image, which it answers nothing while one is dark
	rebooted   func(by string) // is called as each reboot ends, whether or not the machine took a reset of it
	guard      func(f func())  // runs each of its goroutines
	clk        clock.Clock     // the node's clock, which all that it measures runs on, and its own clock refers to
	store      []Kept
	served     *Served // the certificate and key its service presents in place of the node's own; nil for none
	unmod      []Unmodelled
	unlisted   int
	book       *logbook // the logs it grows and the events it sends; nil for none
	// presented is served as a handshake takes it, read with no lock held, so that a handshake waits on no write.
	presented atomic.Pointer[tls.Certificate]
}

// Option is a setting of New.
type Option func(*settings)

type settings struct {
	route     func(path string) Relayer
	relays    []Relayer // every one that route may name; none where that is not known
	reads     *Reads
	sessions  *Sessions
	binding   *Binding
	pins      Pins
	pinWrites bool
	writes    *Writes
	reports   *Reports
	boot      time.Duration
	id        string
	own       []string
	rebooted  func(by string)
	acCycle   func(computer string)
	tagSeed   []byte
	clockOf   string
	guard     func(f func())
}

// WithBootTime makes the controller the machine's controller id: after each reset it boots for boot, answering nothing
// meanwhile, and resets its own target on the machine. Its machine commands come from id.
func WithBootTime(id string, boot time.Duration) Option {
	return func(s *settings) { s.id, s.boot = id, boot }
}

// WithClockOf has the controller's clock be that of computer's RTC: the node's clock plus the offset the machine holds for it,
// and the controller's own offset from that. Without it the clock is the node's, and the controller's own offset from it.
func WithClockOf(computer string) Option { return func(s *settings) { s.clockOf = computer } }

// WithImage names the parts that hold the controller's own image: while a flash has left one dark, the controller answers
// nothing, until the part is replaced.
func WithImage(parts ...string) Option {
	return func(s *settings) { s.own = slices.Clone(parts) }
}

// The acts a reboot is by, as WithRebooted names them: a manager reset by a client, a reset or factory default by the
// operator, one with AC, each by the word a load ladder clears by, and a restart of the controller that recovered from
// its load by itself or had the part that holds its image replaced.
const (
	byManagerReset    = platform.ClearManager
	ByControllerReset = platform.ClearController
	ByAC              = platform.ClearAC
	ByRecovery        = "recovered"
)

// WithRebooted has the controller call fn as each of its reboots ends, with the act it was by. A controller whose own
// image is dark boots no more than it gives the machine a reset, and calls fn all the same.
func WithRebooted(fn func(by string)) Option { return func(s *settings) { s.rebooted = fn } }

// WithACCycle has the controller hand an AC cycle a write asks for, which takes its own power, to fn: once the write is
// answered and has given its turn, the controller down from its answer until fn returns. fn may run on the goroutine of
// another write that took the turn next. Without it, such a write is refused as one the machine did not carry out.
func WithACCycle(fn func(computer string)) Option { return func(s *settings) { s.acCycle = fn } }

// WithRelays has the controller relay each request to the relay route names for its path, which answers it; a nil
// answer is a path of the controller's own. all, where given, is every relay that route may name, so that a body which none
// of their controllers, nor this one, could show its clock in is not read for the places that do.
func WithRelays(route func(path string) Relayer, all ...Relayer) Option {
	return func(s *settings) { s.route, s.relays = route, all }
}

// Pins are an operator's pins on what a controller answers, which bypass what it holds.
type Pins interface {
	// Over is body, the resource captured at path, with each pin on it applied, and the pointers of those applied.
	Over(path string, body []byte) ([]byte, []string)
	// Write pins each property, in the order given, in the resource captured at path: all of them, or none when it
	// reports false.
	Write(path string, set []Property) bool
}

// WithPins has the controller answer its reads through p and, where writes is set, store each PATCH of a captured
// resource in p in place of refusing it.
func WithPins(p Pins, writes bool) Option {
	return func(s *settings) { s.pins, s.pinWrites = p, writes }
}

// WithTagSeed has the controller draw the fresh tags a seeded ETag rule gives from seed, and after each reboot from a
// seed of that life taken from it; with none, its first life draws from an empty seed.
func WithTagSeed(seed []byte) Option { return func(s *settings) { s.tagSeed = slices.Clone(seed) } }

// WithSessions has the controller authenticate its clients and keep their sessions and a log of their requests.
func WithSessions(ss Sessions) Option { return func(s *settings) { s.sessions = &ss } }

// WithGuard has guard run what the controller runs of itself, off any request: each of its goroutines, and each function its
// clock runs. guard runs f once and takes a panic in it, by when f holds no lock of the controller's. Without it, such a
// panic ends the process.
func WithGuard(guard func(f func())) Option { return func(s *settings) { s.guard = guard } }

// New returns a controller answering from src, in the error forms errs, whose sessions and boot run on clk, the
// node's clock, which m shares, as does the controller's own clock until it is set. It refuses no clock, sessions whose cap or
// timeout is not positive, and writes with a form it cannot answer.
func New(src Recorded, errs profile.Errors, m machine.Machine, clk clock.Clock, opts ...Option) (*Sim, error) {
	if clk == nil {
		return nil, errClock
	}
	set := settings{guard: func(f func()) { f() }}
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
		reports: set.reports, priv: readPrivileges(src), boot: set.boot, id: set.id, own: set.own, rebooted: set.rebooted,
		guard: set.guard, clk: nodeclock.Guarded(clk, set.guard),
		clock: &wallClock{m: m, of: set.clockOf}, acCycle: set.acCycle}
	s.reports.goBy(s.clock)
	if set.binding != nil {
		s.apart = newApart(m, set.binding.Apart)
	}
	s.accts, s.roles = readLinks(src)
	s.sessions = SessionCollection(src)
	s.uploads = uploadsOf(src)
	if set.writes != nil && set.writes.Update != nil {
		s.updates = newUpdating()
	}
	if set.sessions != nil {
		t, err := newTable(*set.sessions, src, clk.Now)
		if err != nil {
			return nil, err
		}
		t.kept = s.storeNow
		s.table, s.users = t, t.usersOf(*set.sessions)
		if s.lan, err = lanOf(set.sessions.LAN, src); err != nil {
			return nil, err
		}
		if s.users.ipmi {
			access := set.sessions.Channel
			s.channel = &channel{m: m, stated: access, active: access, kept: access}
			if s.writeRules != nil {
				s.channel.computers = slices.Sorted(maps.Values(s.writeRules.Systems))
			}
			if sol := set.sessions.SOL; sol != nil {
				s.serial = &serial{stated: *sol, now: *sol}
			}
		}
	}
	b, err := s.newLogbook(set.writes)
	if err != nil {
		return nil, err
	}
	s.book = b
	if set.sessions != nil {
		if s.chassis, err = s.newChassis(set.sessions.Chassis); err != nil {
			return nil, err
		}
		if err := s.newBootOptions(); err != nil {
			return nil, err
		}
		if s.sensors, err = newSensors(m, set.sessions.Sensors); err != nil {
			return nil, err
		}
		s.devices = set.sessions.Devices
		s.params.locks, s.params.tells = set.sessions.Locks, set.sessions.BadPasswords
		s.params.suites = set.sessions.Suites
		if err := s.newLANParameters(set.sessions.LANParameters); err != nil {
			return nil, err
		}
		if err := s.newOEM(set.sessions.OEM, set.sessions.Revision); err != nil {
			return nil, err
		}
		if err := s.newSEL(set.sessions.SEL); err != nil {
			return nil, err
		}
	}
	s.newRunning()
	s.clock.now.Store(&reading{ref: s.ntpOn(nil, m.View())})
	return s, nil
}

// Do answers one request on a view of the machine of its own. A controller that keeps sessions answers only the open
// paths without credentials, logs every request, and answers the session table itself; anything else it answers, or
// relays to the relay that owns the path. While that relay is shut, the path answers 503 in its not-ready form.
// Writes are taken one at a time in the order they arrive, each from its turn to its answer, so they take effect in
// the order the log lists them. A write whose context ends while it waits is left unanswered and never takes its
// turn. A controller whose machine has no AC answers nothing and logs nothing. One down after resetting itself
// answers no read and logs nothing; one that judges writes answers a write in the family's not-ready form, touching
// nothing.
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
	snap := s.view(r)
	if s.table == nil {
		if a, refused := s.gate(r, snap); refused {
			return a
		}
		return s.dispatch(ctx, r, snap)
	}
	c := presented(r.Header)
	e := s.table.arrive(r, c.kind)
	a := s.authorised(ctx, r, c, snap)
	s.table.finish(e, a.Status, a.Pinned)
	return a
}

// booting is the answer to r while the controller is down: none without AC, while held or while an AC cycle it handed on
// is under way, and as it boots otherwise.
func (s *Sim) booting(r *Request) Answer {
	s.wmu.Lock()
	held := s.holding || s.cycling
	s.wmu.Unlock()
	if snap := s.m.View(); s.writeRules == nil || !writes[r.Method] || held || unpowered(snap) || s.bricked(snap) {
		return Answer{Unanswered: true}
	}
	return s.reply(s.writeRules.Forms.NotReady.V, s.clk.Now(), "")
}

func (s *Sim) authorised(ctx context.Context, r *Request, c credentials, snap machine.Instant) Answer {
	if r.Method == http.MethodGet && open[r.Path] {
		if c.kind == "none" || !s.known(c) {
			// Without credentials an open path is read alone: a query must not reach what credentials guard.
			alone := *r
			alone.RawQuery = ""
			r = &alone
		}
		return s.dispatch(ctx, r, snap)
	}
	a, ok, p := s.serveSessions(r, c)
	if ok {
		return a
	}
	r.by = p.id
	if a, refused := s.gate(r, snap); refused {
		return a
	}
	if a, ok := s.serveAccounts(r, p, snap.Now()); ok {
		return a
	}
	return s.dispatch(ctx, r, snap)
}

func (s *Sim) known(c credentials) bool {
	s.table.mu.Lock()
	defer s.table.mu.Unlock()
	_, ok := s.table.authenticate(c)
	return ok
}

func (s *Sim) dispatch(ctx context.Context, r *Request, snap machine.Instant) Answer {
	if a, ok := s.unreadQuery(ctx, r); ok {
		return a
	}
	rl := s.relayOf(r.Path)
	switch {
	case rl == nil:
		return s.Answer(ctx, r, snap)
	case rl.Open(snap):
		return rl.Relay(ctx, r, snap)
	}
	return s.notReady(rl, snap)
}

// Relays says whether the controller would relay r rather than answer it itself: it is up, a relay owns r's path, and
// where it keeps sessions, r's credentials are known to it, as it checks them before it relays.
func (s *Sim) Relays(r *Request) bool {
	return !s.Down() && s.relayOf(r.Path) != nil && (s.table == nil || s.recognised(presented(r.Header)))
}

// recognised is known without its effects, for a question asked before the request is answered: the answer then
// authenticates once.
func (s *Sim) recognised(c credentials) bool {
	s.table.mu.Lock()
	defer s.table.mu.Unlock()
	return s.table.recognises(c)
}

// relayOf is the relay that answers path, or nil where the controller answers it itself.
func (s *Sim) relayOf(path string) Relayer {
	if s.route == nil {
		return nil
	}
	return s.route(path)
}

// Shut is the answer to path while the relay that owns it is shut, as of snap.
func (s *Sim) Shut(path string, snap machine.Instant) Answer {
	return s.notReady(s.relayOf(path), snap)
}

// notReady is the answer to a path rl owns while it is shut: 503 on this controller's own head, in the relay's
// not-ready form, or this controller's general error where the relay gives none.
func (s *Sim) notReady(rl Relayer, snap machine.Instant) Answer {
	var body []byte
	if rl != nil {
		body = rl.NotReady()
	}
	if len(body) == 0 {
		body = errorBody(s.errs, "GeneralError")
	}
	return Answer{Status: http.StatusServiceUnavailable, Header: s.dated(typed(s.src.Head(), profile.Redfish), snap.Now()),
		Body: slices.Clone(body), Standin: rl != nil}
}

// Answer answers one request as of snap. A read gets what was captured, as the pins make it. A write has no binding
// behind it in a replay: a path captured as a failure answers it with that failure, and a captured resource refuses
// it, or in pin mode stores a PATCH of it as pins. Answer is the controller's answer alone: it skips the down check,
// the sessions and their gate, and the writer turn Do takes, so a write it answers does not wait for an operator's
// Reset or Restore of this controller and may land in the middle of one. Only a caller that already holds the
// requester's own turn and credentials, as a relay answering for its owner does, may use it.
func (s *Sim) Answer(ctx context.Context, r *Request, snap machine.Instant) Answer {
	if s.updates != nil {
		switch {
		case r.Method == http.MethodPost && (s.isPush(r.Path) || s.isFormURI(r.Path)):
			return s.image(ctx, r, snap)
		case r.Method == http.MethodPost && s.fetches(r.Path) && (r.Stream != nil || r.Unread):
			return s.simple(ctx, r, snap)
		case r.Method == http.MethodGet:
			if a, ok := s.taskAnswer(r, snap); ok {
				return a
			}
		}
	}
	if s.writeRules != nil && writes[r.Method] {
		reset := s.writeRules.Manager != "" && r.Path == s.writeRules.Manager+"/Actions/Manager.Reset"
		if a, refused := s.lockedOut(reset, snap.Now()); refused {
			return a
		}
		if a, taken := s.write(r, snap); taken {
			return a
		}
	}
	if a, ok := s.eventRead(r, snap); ok {
		return a
	}
	snap = s.timing(snap)
	gone := s.unlisting(r.Path, snap) == profile.Dropped // not found while its reading cannot be read
	res, ok := s.src.Captured(r.Path)
	if res.Defect && r.Method == http.MethodGet {
		res, ok = s.captured.Captured(r.Path)
	}
	grown := false // a grown log answers it in place of the capture
	if r.Method == http.MethodGet {
		if g, held, mine := s.grownAt(r.Path, snap); mine && (!held || g.Status != 0) {
			res, ok, grown = g, held, true
			if c, captured := s.src.Captured(r.Path); captured && held {
				res = s.tagged(r.Path, Resource{Status: g.Status, Header: c.Header, Body: c.Body}, c.Body, g.Body, snap)
			}
		}
	}
	var pinned []string           // the pointers of the pins applied to res
	kept, changed := false, false // whether the store changed res, and whether anything did
	if grown {
		kept, changed = true, true
	} else if ok && !gone && r.Method == http.MethodGet && res.Status/100 == 2 {
		res, pinned, kept, changed = s.asServed(r.Path, res, snap)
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
		c, pinned, _, _ := s.asServed(r.Path, c, snap)
		a = answerOf(c)
		a.Pinned = len(pinned) > 0
	case !ok:
		a = s.notFound(r.Path)
	case r.Method == http.MethodGet && res.Status/100 == 2 && s.reads != nil:
		var relayed bool
		if a, relayed = s.read(ctx, r, res, pinned, kept, changed, snap); relayed {
			return a
		}
	case r.Method == http.MethodGet || res.Status/100 != 2:
		a = answerOf(res)
		a.Pinned = len(pinned) > 0
	case r.Method == http.MethodPatch && s.pinWrites && s.pin(r):
		a = Answer{Status: http.StatusNoContent, Header: typed(s.src.Head(), profile.Empty), Pinned: true}
	default:
		a = s.notAllowed(r.Method, res)
	}
	a.Header = Dated(firstDate(a.Header), s.Time(snap))
	return a
}

// pin stores a PATCH of a captured resource as pins, one for each property it sets, and reports whether it did.
func (s *Sim) pin(r *Request) bool {
	values, ok := patched(r.Body)
	return ok && s.pins.Write(r.Path, values)
}

// patched is each property a PATCH body sets, raw, by its JSON pointer, in body order: a member whose value is an
// object sets the properties within it, and any other value is the property's. The body must be one object nested
// within the bound, no name given twice, that sets a property and no OData annotation, which describes a resource
// and is never one of its properties.
func patched(body []byte) ([]Property, bool) {
	if !rfbody.Object(body) {
		return nil, false
	}
	dec := jsontext.NewDecoder(bytes.NewReader(body))
	if _, err := dec.ReadToken(); err != nil {
		return nil, false
	}
	var out []Property
	for dec.StackDepth() > 0 {
		if dec.PeekKind() == '}' {
			if _, err := dec.ReadToken(); err != nil {
				return nil, false
			}
			continue
		}
		name, err := dec.ReadToken()
		if err != nil || strings.HasPrefix(name.String(), "@odata.") {
			return nil, false
		}
		if dec.PeekKind() == '{' {
			if _, err := dec.ReadToken(); err != nil {
				return nil, false
			}
			continue
		}
		v, err := dec.ReadValue()
		if err != nil {
			return nil, false
		}
		out = append(out, Property{Pointer: string(dec.StackPointer()), Value: slices.Clone(v)})
	}
	return out, len(out) > 0
}

// firstDate is head with any Date after its first left out, so an answer carries one.
func firstDate(head []wire.Header) []wire.Header {
	seen := false
	return slices.DeleteFunc(slices.Clone(head), func(h wire.Header) bool {
		if !strings.EqualFold(h.Name, "Date") {
			return false
		}
		dup := seen
		seen = true
		return dup
	})
}

// writes are the methods a replay refuses as writes; any other but GET is not allowed, and carries no body.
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

// notFound is the 404 of a path the capture holds none of: in the form the family gives an unknown member of the
// collection the path's parent is, by the collection's captured type, else in its not-found form. A member is named
// in either slash form.
func (s *Sim) notFound(path string) Answer {
	form := s.errs.NotFound.V
	member := strings.TrimSuffix(path, "/")
	if i := strings.LastIndexByte(member, '/'); len(s.errs.Members) > 0 && i > 0 && i < len(member)-1 {
		if res, ok := s.src.Captured(member[:i]); ok && res.Status/100 == 2 {
			if f := s.errs.Members[rfbody.TypeNamespace(res.Body)].V; f != 0 {
				form = f
			}
		}
	}
	return s.absent(form, path)
}

// missing is notFound dated at now on the reference.
func (s *Sim) missing(path string, now time.Time) Answer {
	a := s.notFound(path)
	a.Header = s.dated(a.Header, now)
	return a
}

// absent is the 404 of a path the capture holds none of, in form.
func (s *Sim) absent(form profile.Form, path string) Answer {
	a := Answer{Status: http.StatusNotFound, Header: s.errorHeadOf(form)}
	switch form {
	case profile.Page:
		a.Body = []byte(s.errs.Page.V)
	case profile.Redfish:
		parent, name := segments(path)
		a.Body = errorBody(s.errs, "ResourceNotFound", parent, name)
	}
	if ex, ok := s.src.Example(form); ok && form != profile.Redfish {
		a.Body, a.Coding = ex.Body, ex.Coding
	}
	return a
}

// tagKey is the key the controller draws a seeded tag under in the life it is in.
func (s *Sim) tagKey() []byte {
	n := s.lives.Load()
	if n == 0 {
		return s.tagSeed
	}
	h := hmac.New(sha256.New, s.tagSeed)
	h.Write(binary.BigEndian.AppendUint64([]byte("life"), n))
	return h.Sum(nil)
}

// inBody reports whether the family says that a body at path repeats the tag its head gives, and in the head's form.
func (s *Sim) inBody(path string) bool {
	return s.binding != nil && s.binding.ETag != nil && s.binding.ETag(path).InBody != 0
}

// errorHeadOf is the head of an error answer in form f: the capture's own answer not found in that form, else the
// family's head for the form, else the controller's own head with the type a body of the form is sent with.
func (s *Sim) errorHeadOf(f profile.Form) []wire.Header {
	if ex, ok := s.src.Example(f); ok {
		return slices.Clone(ex.Header)
	}
	if h, ok := s.errs.Heads[f]; ok {
		out := make([]wire.Header, len(h.V))
		for i, x := range h.V {
			out[i] = wire.Header{Name: x[0], Value: x[1]}
		}
		return out
	}
	return typed(s.src.Head(), f)
}

// segments are the last two segments of path: the collection and the member it names.
func segments(path string) (parent, name string) {
	path = strings.Trim(path, "/")
	i := strings.LastIndexByte(path, '/')
	name = path[i+1:]
	if i > 0 {
		rest := path[:i]
		parent = rest[strings.LastIndexByte(rest, '/')+1:]
	}
	return parent, name
}

func (s *Sim) notAllowed(method string, res Resource) Answer {
	msg := s.errs.NotAllowed.V
	if method == http.MethodDelete {
		msg = "ResourceCannotBeDeleted"
	}
	h := s.errorHead()
	for _, a := range res.Header {
		if strings.EqualFold(a.Name, "Allow") {
			h = append(h, wire.Header{Name: a.Name, Value: a.Value})
		}
	}
	return Answer{Status: http.StatusMethodNotAllowed, Header: h, Body: errorBody(s.errs, msg)}
}

// errorHead is the head of a Redfish error this controller answers.
func (s *Sim) errorHead() []wire.Header { return s.errorHeadOf(profile.Redfish) }

// typed is head with the Content-Type a body of form f is sent with, in its place: the head's own for an error
// object, an HTML page's, or none for no body.
func typed(head []wire.Header, f profile.Form) []wire.Header {
	out := make([]wire.Header, 0, len(head)+1)
	set := false
	for _, h := range head {
		if !strings.EqualFold(h.Name, "Content-Type") {
			out = append(out, h)
			continue
		}
		switch f {
		case profile.Page:
			out = append(out, wire.Header{Name: h.Name, Value: "text/html"})
		case profile.Redfish:
			out = append(out, h)
		}
		set = true
	}
	if !set && f != profile.Empty {
		ct := "application/json"
		if f == profile.Page {
			ct = "text/html"
		}
		out = append(out, wire.Header{Name: "Content-Type", Value: ct})
	}
	return out
}

// Dated is head with its Date at, in RFC 7231 form, where the head has one; at the end where it has none.
func Dated(head []wire.Header, at time.Time) []wire.Header {
	date := at.UTC().Format(http.TimeFormat)
	out := slices.Clone(head)
	found := false
	for i, h := range out {
		if strings.EqualFold(h.Name, "Date") {
			out[i] = wire.Header{Name: h.Name, Value: date}
			found = true
		}
	}
	if !found {
		out = append(out, wire.Header{Name: "Date", Value: date})
	}
	return out
}

// Taken logs r, marked with its fault, as answered with status by a fault in this controller's place, 0 for a request
// the client got no answer to. Nothing else of the controller sees it.
func (s *Sim) Taken(r *Request, status int) {
	if s.table == nil {
		return
	}
	s.table.finish(s.table.arrive(r, presented(r.Header).kind), status, false)
}

// Failure is the error answer at status to path, in the error form of the controller that answers path: this one's,
// or for a path a relay owns, that relayed controller's, which answers it only while the relay is open: else the
// answer is the Standin a read gets.
func (s *Sim) Failure(path string, status int) Answer {
	snap := s.m.View()
	if rl := s.relayOf(path); rl != nil {
		if !rl.Open(snap) {
			return s.notReady(rl, snap)
		}
		return rl.Failure(path, status, snap)
	}
	return s.unavailable(status, snap.Now())
}

// Unavailable is the controller's own error at status, whatever path it is asked for, as it refuses a request it is too
// loaded to take: never a relay's form.
func (s *Sim) Unavailable(status int) Answer { return s.unavailable(status, s.m.View().Now()) }

func (s *Sim) unavailable(status int, now time.Time) Answer {
	return Answer{Status: status, Header: s.dated(s.errorHead(), now), Body: errorBody(s.errs, "GeneralError")}
}

// Clock is the time on the controller's clock.
func (s *Sim) Clock() time.Time { return s.clock.tell(s.clk.Now()) }

// Expire ends the session r's token names, as its idle timeout would, when a token alone is what r presents.
func (s *Sim) Expire(r *Request) {
	c := presented(r.Header)
	if s.table == nil || c.tokens != 1 || c.authorizations != 0 || len(c.token) > maxCredential {
		return
	}
	s.table.mu.Lock()
	defer s.table.mu.Unlock()
	if sess, ok := s.table.byKey[sha256.Sum256([]byte(c.token))]; ok {
		s.table.remove(sess)
	}
}

// Sessions is how many sessions the table holds live now, those past their timeout expired first.
func (s *Sim) Sessions() int {
	if s.table == nil {
		return 0
	}
	s.table.mu.Lock()
	defer s.table.mu.Unlock()
	s.table.expire(s.table.now())
	return len(s.table.live)
}

// Log is the log of the requests over Redfish, oldest first: those answered, in the order they arrived.
func (s *Sim) Log() []LogEntry {
	if s.table == nil {
		return nil
	}
	return s.table.entries()
}

// Dropped is how many entries the request log gave way to newer ones, so holds no longer.
func (s *Sim) Dropped() int {
	if s.table == nil {
		return 0
	}
	s.table.mu.Lock()
	defer s.table.mu.Unlock()
	return s.table.dropped
}

var errNoSessions = errors.New("controller: keeps no sessions")

// SetTimeout overrides this unit's session idle timeout, for sessions live and to come.
func (s *Sim) SetTimeout(d time.Duration) error {
	if s.table == nil {
		return errNoSessions
	}
	return s.table.setTimeout(d)
}
