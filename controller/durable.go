// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"bytes"
	"cmp"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/libhootl/net/rmcp"
	"github.com/sineferro/libhootl/redfish"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/machine"
)

// Durable is a controller's state as a snapshot keeps it: its configuration store, its report entries, its lockdown and
// the logs it grows. Its readiness is not kept: a restored controller is ready, unless its machine has no AC.
//
// A restore resumes the state at the controller's now: what is pending (an account's lock and its failure window)
// keeps what was left of it at Saved, and history (a report entry's instant) keeps its instant, even one after now.
type Durable struct {
	// Saved is the instant the state was saved at, on the clock of its instants; zero for state of the restoring
	// controller's own now.
	Saved    time.Time
	Store    []StoredValue
	Reports  []ReportValue
	Lockdown bool
	// Accounts are the controller's accounts: those created, and those configured whose password or lockout the
	// controller holds. The snapshot bears credentials: each password's digest.
	Accounts []SavedAccount
	// NextAccount is the id the next account created takes, so no id is given twice.
	NextAccount int
	// Moved are the quantities of the places held apart that have moved since they were captured, sorted.
	Moved []statekey.Key
	// Logs are the logs the controller grows.
	Logs []SavedLog
	// ClockAhead is how far the controller's clock is ahead of the machine's, under NTP what brings that back to the node's,
	// and Dated are the dates that the machine holds as the controller's clock had them, none while neither has been set.
	ClockAhead time.Duration
	Dated      []Dating
	// Served is the PEM certificate and key the controller's service presents in place of the node's own; nil for
	// none. The snapshot bears the key.
	Served []byte
	// IPMIUsers are the users of IPMI where they are a table of their own, nil where they are the accounts.
	IPMIUsers *IPMIUsers
	// Channel is how the IPMI channel may be used after a reset, nil where that was never set.
	Channel *ipmitable.ChannelAccess
	// SOL is how serial over LAN is served, nil where that was never set.
	SOL *ipmitable.SOLSettings
	// Suites are the levels of the cipher suites of IPMI, nil where they were never set.
	Suites *SuiteLevels
	// Boot is what the controller alone holds of the boot override, nil for nothing.
	Boot *BootKept
	// Sensors are the sensors of IPMI that are past a threshold, which Save leaves out.
	Sensors []SensorStatus
}

// IPMIUsers are the users of IPMI as Accounts and NextAccount are the accounts.
type IPMIUsers struct {
	Users []SavedAccount
	Next  int
}

// SavedAccount is one account as a snapshot keeps it: its password only as a digest, and its lockout.
type SavedAccount struct {
	ID, UserName, RoleID string
	Configured           bool // one of the accounts the controller was configured with
	Enabled              bool
	Digest               []byte
	Failures             int       // consecutive failed logins
	Failed               time.Time // the last of them
	LockedUntil          time.Time // the end of its lock; zero for none
	// User is the account's IPMI user id, 0 from a controller that gives none.
	User uint8
	// Key is the password as IPMI needs it. A snapshot keeps no more of it than HadKey, from which no key is ever made.
	Key    rmcp.Key
	HadKey bool // it holds a key, or lost the one it had
	// Size is the bytes, 16 or 20, that the password was given in over IPMI, 0 where it was not.
	Size   uint8
	Access *uint8 // the bits of its access over IPMI, nil for those an account is made with
	// Level is the highest level of a user made over IPMI where IPMI's users are a table of their own. It has no role.
	Level ipmi.Privilege
	NoSOL bool // it may not activate serial over LAN
}

// StoredValue is one value of the configuration store.
type StoredValue struct {
	Place
	Value json.RawMessage
}

// ReportValue is one report entry as of its last refresh, At on the node's clock, and Shown on the controller's as it then was,
// zero from a snapshot that holds the same of both.
type ReportValue struct {
	ID    string
	Value machine.Value
	At    time.Time
	Shown time.Time
}

// ErrDurable is the error Restore returns for state this controller could not have saved.
var ErrDurable = errors.New("controller: durable state this controller could not hold")

// Save is the controller's durable state as a crash leaves it: without what only its memory holds.
func (s *Sim) Save() Durable { return s.save(false) }

// Snapshot is the controller's durable state whole.
func (s *Sim) Snapshot() Durable { return s.save(true) }

func (s *Sim) save(whole bool) Durable {
	d := Durable{Saved: s.clk.Now()}
	d.Reports = s.reports.Held()
	d.Moved = s.apart.held()
	d.Logs = s.book.kept()
	d.ClockAhead, d.Dated = s.clock.kept(s.m.View(), s.datedKeys())
	d.Channel = s.ipmi.channel.held()
	d.SOL = s.ipmi.serial.held()
	if whole {
		d.Sensors = s.ipmi.sensors.held()
	}
	// The accounts are read first: a request holds the table while it lists an unmodelled write, which takes wmu.
	if s.table != nil {
		d.Accounts, d.NextAccount = s.table.saved()
	}
	if s.split() {
		d.IPMIUsers = &IPMIUsers{}
		d.IPMIUsers.Users, d.IPMIUsers.Next = s.ipmi.users.saved()
	}
	var flags AsideBoot
	var resets string
	if s.BootFlags() {
		snap := s.m.View()
		flags, resets = s.flagWords(Live(snap)), s.ipmi.chassis.resets(snap)
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	d.Lockdown = s.locked
	more, held := s.ipmi.boot.moreOf(flags), s.ipmi.boot.working(resets)
	if !whole {
		more.Verbosity, held = 0, ipmitable.BootOptions{}
	}
	d.Boot = s.ipmi.boot.kept(s.ipmi.chassis.Boot, more, held)
	d.Suites = s.ipmi.params.suiteLevels()
	if s.served != nil {
		d.Served = slices.Clone(s.served.PEM)
	}
	for _, k := range s.store {
		d.Store = append(d.Store, StoredValue{Place: k.Place, Value: slices.Clone(k.Value)})
	}
	return d
}

// Restore replaces the controller's durable state with d, whole, or refuses it and changes nothing. A value is
// taken only as a PATCH would take it, or null where an action alone sets it, and the report entries only as the controller's
// whole set. d holds no update and no Task, so those the controller has end. It must not be called from within a request.
func (s *Sim) Restore(d Durable) error {
	p, err := s.Prepare(d)
	if err != nil {
		return err
	}
	s.Restoring()
	s.Commit(p)
	return nil
}

// Salvage is Restore of the state of a controller that crashed: a stored value that this one could not hold does not cost it the
// rest, but is left out. It gives the places of those. It must not be called from within a request.
func (s *Sim) Salvage(d Durable) (left []Place, err error) {
	if s.writeRules != nil {
		d.Store = slices.DeleteFunc(slices.Clone(d.Store), func(k StoredValue) bool {
			c, _ := s.collected(k.Path)
			if c != nil || s.shows.owns(k.Place) {
				return false // judged with the others of its collection, or not stored at all
			}
			if _, takes := s.storable(k); takes {
				return false
			}
			left = append(left, k.Place)
			return true
		})
	}
	return left, s.Restore(d)
}

// Fit is d, saved by a controller of another level, with only what this controller can take of its moves, of which one of a
// quantity it holds no place apart for has no captured literal to leave, of its boot options, of the levels of its cipher suites,
// of the last ids of its certificates and of serial over LAN. An account made with a name that this controller has no path for
// goes too. What its sensors hold is for Continue to take on, which knows what they read.
func (s *Sim) Fit(d Durable) Durable {
	d.Moved, d.Store = s.apart.fit(d.Moved), s.fitCertificates(d.Store)
	if s.table != nil {
		d.Accounts = slices.DeleteFunc(slices.Clone(d.Accounts),
			func(a SavedAccount) bool { return !a.Configured && !s.table.names(a.UserName) })
	}
	d.Boot = s.fit(d.Boot)
	if s.book.sel() == nil { // and so nothing that sets the clock
		d.ClockAhead = 0
	}
	keys := s.datedKeys()
	d.Dated = slices.DeleteFunc(slices.Clone(d.Dated), func(x Dating) bool { return !slices.Contains(keys, x.Key) })
	d.Sensors = nil
	if s.ipmi.serial == nil {
		d.SOL = nil
	}
	if !s.ipmi.takesLevels(d.Suites) {
		d.Suites = nil
	}
	return d
}

// Prepared is a durable state the controller has checked, and would take. Commit it once: committing makes its parts
// the live state, which then moves on.
type Prepared struct {
	reports  []ReportValue
	store    []StoredValue
	accounts []*account // nil when the controller holds none
	next     int
	users    []*account // nil where IPMI's users are the accounts
	nextUser int
	lockdown bool
	moved    []statekey.Key
	logs     []SavedLog
	clock    reading
	served   *ServiceCertificate
	channel  *ipmitable.ChannelAccess
	sol      *ipmitable.SOLSettings
	suites   *SuiteLevels
	boot     *BootKept
	left     time.Duration // of the countdown of boot
	sensors  []SensorStatus
}

// Prepare checks d as Restore does, changing nothing: a restored controller is ready, so a state refused here
// never ends a boot. Commit lands what it returns.
func (s *Sim) Prepare(d Durable) (Prepared, error) {
	if s.writeRules == nil && (len(d.Store) > 0 || d.Lockdown) || s.reports == nil && len(d.Reports) > 0 {
		return Prepared{}, ErrDurable
	}
	// The clock owns its place, where a level without one may have had a client's value stored.
	store, err := s.restorable(slices.DeleteFunc(slices.Clone(d.Store),
		func(k StoredValue) bool { return s.shows.owns(k.Place) }))
	if err != nil {
		return Prepared{}, err
	}
	served, err := s.servedOf(d.Served, store)
	if err != nil {
		return Prepared{}, err
	}
	now, saved := s.clk.Now(), d.Saved
	if saved.IsZero() {
		saved = now
	}
	since := now.Sub(saved)
	accounts, next, err := s.restorableAccounts(s.table, d.Accounts, d.NextAccount, since)
	if err != nil {
		return Prepared{}, err
	}
	// Nothing says how a controller turns one form into the other, so neither is made of the other.
	if (d.IPMIUsers != nil) != s.split() {
		return Prepared{}, ErrDurable
	}
	var users []*account
	var nextUser int
	if d.IPMIUsers != nil {
		if users, nextUser, err = s.restorableAccounts(s.ipmi.users, d.IPMIUsers.Users, d.IPMIUsers.Next, since); err != nil {
			return Prepared{}, err
		}
	}
	if err := cmp.Or(s.reports.prepare(d.Reports), s.apart.check(d.Moved), s.book.check(d.Logs), s.ipmi.channel.check(d.Channel),
		s.ipmi.serial.check(d.SOL), s.ipmi.sensors.check(d.Sensors)); err != nil {
		return Prepared{}, err
	}
	if d.ClockAhead != 0 && s.book.sel() == nil || !s.datable(d.Dated) || !s.ipmi.takesLevels(d.Suites) ||
		!s.keeps(d.Boot, saved) {
		return Prepared{}, ErrDurable
	}
	var left time.Duration
	if d.Boot != nil && d.Boot.Count != nil {
		left = d.Boot.Count.Until.Sub(saved)
	}
	return Prepared{reports: slices.Clone(d.Reports), store: store, accounts: accounts, next: next, users: users,
		nextUser: nextUser, lockdown: d.Lockdown, moved: slices.Clone(d.Moved), logs: slices.Clone(d.Logs),
		clock:  reading{ahead: d.ClockAhead, dated: slices.Clone(d.Dated)},
		served: served, channel: d.Channel, sol: d.SOL, suites: d.Suites,
		boot: d.Boot, left: left, sensors: d.Sensors}, nil
}

// Restoring readies the controller for the machine's state to be replaced: its updates and Tasks end, so that none of them
// reaches the state put back or takes it for its own outcome, and the logs take no machine event until Commit. A restore
// fails past this point only on a stopped machine, which the controller never follows again. It must not be called from
// within a request.
func (s *Sim) Restoring() {
	defer s.operate()()
	s.discard()
}

// discard is Restoring for the holder of the writer turn.
func (s *Sim) discard() {
	if u := cmp.Or(s.updates, s.carried); u != nil {
		u.Discard()
	}
	b := s.book
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sync()
	b.restoring = true
}

// Commit makes p the controller's durable state, after Restoring. It cannot fail: what Prepare read is fixed once the
// controller is made, or moves only forward. It must not be called from within a request.
func (s *Sim) Commit(p Prepared) {
	defer s.operate()()
	s.commit(p)
}

// commit is Commit for the holder of the writer turn.
func (s *Sim) commit(p Prepared) {
	if s.ntpOn(p.store, s.m.View()) {
		p.clock.ahead, p.clock.ref = 0, true
	}
	s.clock.now.Store(&p.clock)
	s.reports.commit(p.reports)
	s.apart.commit(p.moved)
	s.book.commit(p.logs)
	s.ipmi.channel.restore(p.channel)
	s.ipmi.serial.restore(p.sol)
	s.ipmi.sensors.set(p.sensors, time.Time{})
	if p.accounts != nil {
		s.table.restore(p.accounts, p.next)
	}
	if p.users != nil {
		s.ipmi.users.restore(p.users, p.nextUser)
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	if s.ipmi.lan.on(s.store) && !s.ipmi.lan.on(p.store) {
		s.ipmi.lan.ended++
	}
	s.store, s.locked, s.downUntil = p.store, p.lockdown, time.Time{}
	s.ipmi.chassis.forget()
	s.ipmi.chassis.lostAC, s.ipmi.chassis.byIPMI = "", ""
	s.restoreBoot(p.boot, p.left)
	s.ipmi.params.setting, s.ipmi.params.levels = false, nil
	if p.suites != nil {
		s.ipmi.params.levels = p.suites.Levels
	}
	s.present(p.served)
}

// servedOf is the pair a snapshot keeps as PEM, checked against store, the values it keeps: a pair needs a set that
// presents one, and its chain kept where the certificate reads back; a chain kept there needs its pair.
func (s *Sim) servedOf(pemPair []byte, store []StoredValue) (*ServiceCertificate, error) {
	at := -1
	if s.writeRules != nil {
		at = slices.IndexFunc(store, func(k StoredValue) bool { return k.Place == s.writeRules.Certificate })
	}
	if pemPair == nil {
		if at >= 0 {
			return nil, ErrDurable
		}
		return nil, nil
	}
	sv, err := ParseServiceCertificate(pemPair)
	var certs string
	if err != nil || at < 0 || json.Unmarshal(store[at].Value, &certs) != nil || certs != sv.Certs {
		return nil, ErrDurable
	}
	return sv, nil
}

// present makes sv what the controller's service presents to each new connection; nil for the node's own. It is
// called with wmu held, so that a snapshot sees the pair and the certificate kept with it together.
func (s *Sim) present(sv *ServiceCertificate) {
	s.served = sv
	if sv == nil {
		s.presented.Store(nil)
		return
	}
	s.presented.Store(&sv.pair)
}

// Certificate is what the controller's service presents to a new connection; nil for the node's own.
func (s *Sim) Certificate() *tls.Certificate { return s.presented.Load() }

// restorable is ks as the store holds them, or ErrDurable for one that neither a PATCH nor an action could have stored. An
// object, which a store once held for one that a PATCH gave without a member, is its members: whole it would hide any other
// that is kept.
func (s *Sim) restorable(ks []StoredValue) ([]StoredValue, error) {
	seen := map[Place]bool{}
	var store []StoredValue
	for len(ks) > 0 {
		k := ks[0]
		ks = ks[1:]
		if c, _ := s.collected(k.Path); c != nil && !seen[k.Place] {
			seen[k.Place] = true
			store = append(store, StoredValue{Place: k.Place, Value: slices.Clone(k.Value)})
			continue
		}
		p, takes := s.storable(k)
		if !takes || seen[k.Place] {
			return nil, ErrDurable
		}
		seen[k.Place] = true
		if JSONKind(k.Value) == '{' {
			members, _ := redfish.ReadPatch(k.Value)
			for _, m := range members {
				ks = append(ks, StoredValue{Place{k.Path, k.Pointer + m.Pointer}, m.Value})
			}
			continue
		}
		store = append(store, StoredValue{Place: k.Place, Value: slices.Clone(p.kept(k.Value))})
	}
	if !s.restorableCertificates(store) || s.clash(store, lookup(nil)) != "" {
		return nil, ErrDurable
	}
	return store, nil
}

// storable is the rule of k's place, and whether a PATCH or an action could have stored k there.
func (s *Sim) storable(k StoredValue) (WriteRule, bool) {
	res, held := s.src.Captured(k.Path)
	setting := s.setting(k.Place)
	p := s.rule(k.Place, setting, odataType(res.Body))
	if !p.keeps() || !held || res.Status/100 != 2 ||
		p.Class == WriteStored && !Allows(res.Header, http.MethodPatch) || len(k.Value) > maxValue ||
		len(bytes.Trim(k.Value, ws)) != len(k.Value) || !redfish.Patchable(k.Value) || !lands(res.Body, k.Pointer) {
		return p, false
	}
	if p.Class == WriteActed && JSONKind(k.Value) == 'n' {
		return p, true // an action may take away what the capture shows, as an eject does an image
	}
	prop := Property{Pointer: k.Pointer, Value: k.Value}
	return p, s.weighed(k.Place, prop, capturedFor(res.Body, []Property{prop})[0], setting) == nil
}

// keep puts each of ks in the configuration store, over any value at its place.
func (s *Sim) keep(ks []StoredValue) { s.land(ks, nil) }

// land puts each of ks in the configuration store, over any value at its place, and has the service present sv
// unless it is nil, in one hold of wmu. The controller's clock takes what is set at its place, before that, and is the
// node's after it where NTP is then on.
func (s *Sim) land(ks []StoredValue, sv *ServiceCertificate) {
	ks = s.setsClock(ks)
	s.wmu.Lock()
	if sv != nil {
		s.present(sv)
	}
	s.put(ks)
	s.wmu.Unlock()
	s.ntpClock(s.storeNow(), s.m.View())
}

// Forget takes what a client set at places out of the configuration store, whose captured value or the machine's then shows.
func (s *Sim) Forget(places []Place) {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	s.store = slices.DeleteFunc(slices.Clone(s.store), func(k StoredValue) bool { return slices.Contains(places, k.Place) })
}

// put is keep with wmu held.
func (s *Sim) put(ks []StoredValue) {
	was := s.ipmi.lan.on(s.store)
	defer func() {
		if was && !s.ipmi.lan.on(s.store) {
			s.ipmi.lan.ended++
		}
	}()
	for _, k := range ks {
		if k.Place == s.ipmi.chassis.Identify {
			s.ipmi.chassis.forget()
		}
		i := slices.IndexFunc(s.store, func(o StoredValue) bool { return o.Place == k.Place })
		if i < 0 {
			s.store = append(s.store, StoredValue{Place: k.Place, Value: slices.Clone(k.Value)})
		} else {
			s.store[i].Value = slices.Clone(k.Value)
		}
	}
}
