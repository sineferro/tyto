// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"slices"
	"time"

	"github.com/sineferro/roost/platform"
)

// Option is a setting of New.
type Option func(*settings)

type settings struct {
	route     func(path string) Relayer
	relays    []Relayer // every one that route may name; none where that is not known
	reads     *Reads
	sessions  *Sessions
	ipmi      *IPMISettings
	binding   *Binding
	pins      Pins
	pinWrites bool
	writes    *Writes
	reports   *Reports
	boot      time.Duration
	id        string
	own       []string
	part      string
	first     func() bool
	rebooted  func(by string)
	acCycle   func(computer string)
	asOwn     func(do func())
	tagSeed   []byte
	clockOf   string
	managers  []string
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

// WithPart names the part that the controller is: while it is out of the machine, the controller has no power. captured says
// whether the part that is in is the one that was captured, and not another that took its place.
func WithPart(part string, captured func() bool) Option {
	return func(s *settings) { s.part, s.first = part, captured }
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

// WithItself has fn run each act that the controller does by itself, and not for a request, before it returns: a node's holds off
// its operator meanwhile. do takes the writer turn. Without it, do is run as it is.
func WithItself(fn func(do func())) Option { return func(s *settings) { s.asOwn = fn } }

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

// WithIPMI has a controller that keeps sessions serve IPMI over LAN too, as is says.
func WithIPMI(is IPMISettings) Option { return func(s *settings) { s.ipmi = &is } }

// WithGuard has guard run what the controller runs of itself, off any request: each of its goroutines, and each function its
// clock runs. guard runs f once and takes a panic in it, by when f holds no lock of the controller's. Without it, such a
// panic ends the process.
func WithGuard(guard func(f func())) Option { return func(s *settings) { s.guard = guard } }

// WithManagers names the resources of the managers, whose DateTime shows the controller's clock where the controller answers for
// the resource: a manager that the capture does not hold as its own is passed over.
func WithManagers(paths ...string) Option { return func(s *settings) { s.managers = paths } }

// WithWrites has the controller judge writes and land those it accepts: a modelled controller.
func WithWrites(w Writes) Option { return func(s *settings) { s.writes = &w } }

// WithReports has the controller hold r, the metric report entries it refreshes, in its snapshot.
func WithReports(r *Reports) Option { return func(s *settings) { s.reports = r } }

// WithQueries has the controller answer a read's query, and page its collections, by r.
func WithQueries(r Reads) Option {
	return func(s *settings) { s.reads = &r }
}

// WithBinding has the controller write the properties b binds from the machine as of each request's view, and
// tag by b a body they or the pins changed. A binding with no At binds nothing, and one with no ETag tags nothing.
func WithBinding(b Binding) Option { return func(s *settings) { s.binding = &b } }
