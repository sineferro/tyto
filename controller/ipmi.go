// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/libhootl/net/rmcp"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/controller/ipmitable"
)

// The IPMI user ids given. 1 is by convention the null user's, and there is an id for each account a controller holds.
const (
	firstUser = 2
	lastUser  = firstUser + MaxAccounts - 1
)

// IPMISettings are what a controller that serves IPMI over LAN is built with, whether at this level of its node or at another
// that the node may be moved to: it holds each account's password as IPMI needs it, and gives each account a user id.
type IPMISettings struct {
	// Elsewhere says that it is at another level alone, and that this one serves none.
	Elsewhere bool
	// LAN is the place that says whether IPMI over LAN is enabled, which the capture must hold as a boolean; none where
	// nothing turns it off.
	LAN Place
	// SplitUsers says that the users are a table of their own, which starts as the accounts are.
	SplitUsers bool
	// Levels are the highest level of an account of each role. A role not named has no access.
	Levels map[string]ipmi.Privilege
	// Locks has a login count for the lockout of its account: a failed one toward it, and a right one clears the count.
	Locks bool
	// BadPasswords has the LAN configuration tell the policy of that lockout.
	BadPasswords bool
	// Channel is how the channel may be used until it is set.
	Channel ipmitable.ChannelAccess
	// SOL is how serial over LAN is served until that is set, nil where it is not.
	SOL *ipmitable.SOLSettings
	// Chassis is what the device and chassis commands are of.
	Chassis Chassis
	// Sensors are the sensors that have a reading, each of an id of its own.
	Sensors []Sensor
	// Devices are the FRU inventory devices, each of an id of its own.
	Devices []Device
	// LANParameters are the parameters of the LAN configuration that a set may state, each of a number of its own.
	LANParameters []LANParameter
	// Suites are the ids of the cipher suites offered, in their order.
	Suites []uint8
	// OEM are the OEM and group-extension commands, whose fields read a version as Revision does.
	OEM      []OEMCommand
	Revision profile.Revision
	// SEL is the system event log, zero for none.
	SEL SEL
}

// IPMI is what a controller holds for IPMI alone. What the surface reads and writes of the rest goes by an IPMITable.
type IPMI struct {
	users    *table // the accounts, or a table of their own, which has no session and no request; nil where no client logs in
	log      ipmiLog
	channel  *channel // nil where the controller serves no IPMI
	serial   *serial  // nil where it serves none over LAN
	sensors  *sensors // nil for none
	devices  []Device
	oem      []OEMCommand
	revision profile.Revision // of a field of oem
	// elsewhere says that it is served at another level alone.
	elsewhere bool

	// Sim.wmu guards what may change of these.
	lan     lanSwitch
	chassis chassis
	boot    bootOptions
	params  lanParameters
}

// ipmiMarks are what Sim.wmu guards of what a read over IPMI shows.
type ipmiMarks struct {
	chassis chassis
	boot    bootOptions
	params  lanParameters
}

// marksAt are the marks at now. It requires Sim.wmu held.
func (i *IPMI) marksAt(now time.Time) ipmiMarks {
	out := ipmiMarks{i.chassis.at(now), i.boot, i.params}
	out.boot.more = slices.Clone(i.boot.more)
	return out
}

// marksAt are the marks as of view.
func (s *Sim) marksAt(view View) ipmiMarks {
	if m := s.remembered(view); m != nil {
		return m.marks
	}
	now := view.Machine.Now()
	s.wmu.Lock()
	defer s.wmu.Unlock()
	return s.ipmi.marksAt(now)
}

// IPMI is what the controller holds for IPMI, which one that serves none has too, of nothing.
func (s *Sim) IPMI() *IPMI { return &s.ipmi }

// newIPMIUsers makes what says who may use IPMI, and how, of a controller that has its table of accounts.
func (s *Sim) newIPMIUsers(is IPMISettings, accounts []Account) (err error) {
	s.ipmi.elsewhere = is.Elsewhere
	if is.SplitUsers {
		// Being apart, the two share a policy but no lockout, and nothing done to a user of one ends a session of the other.
		t := s.table
		s.ipmi.users = &table{ipmi: true, levels: is.Levels, captured: t.captured, kept: t.kept, now: t.now}
		s.ipmi.users.configure(accounts)
	}
	if s.ipmi.lan, err = lanOf(is.LAN, s.src); err != nil {
		return err
	}
	s.ipmi.channel = &channel{m: s.m, stated: is.Channel, active: is.Channel, kept: is.Channel}
	if s.writeRules != nil {
		s.ipmi.channel.computers = slices.Sorted(maps.Values(s.writeRules.Systems))
	}
	if is.SOL != nil {
		s.ipmi.serial = &serial{stated: *is.SOL, now: *is.SOL}
	}
	return nil
}

// newIPMICommands places what the commands of IPMI read and write, of a controller that has its logs.
func (s *Sim) newIPMICommands(is IPMISettings) (err error) {
	if s.ipmi.chassis, err = s.newChassis(is.Chassis); err != nil {
		return err
	}
	if err := s.newBootOptions(); err != nil {
		return err
	}
	if s.ipmi.sensors, err = newSensors(s.m, is.Sensors); err != nil {
		return err
	}
	s.ipmi.devices = is.Devices
	s.ipmi.params.locks, s.ipmi.params.tells, s.ipmi.params.suites = is.Locks, is.BadPasswords, is.Suites
	if err := s.newLANParameters(is.LANParameters); err != nil {
		return err
	}
	if err := s.newOEM(is.OEM, is.Revision); err != nil {
		return err
	}
	return s.newSEL(is.SEL)
}

// split says whether the users of IPMI are a table of their own.
func (s *Sim) split() bool { return s.ipmi.users != s.table }

// IPMIUser is an account as IPMI over LAN sees it, as it was when it was asked for.
type IPMIUser struct {
	// ID is the user id: the lowest that was free when the account was made, and the account's for as long as it exists,
	// over a crash, a level move and a restore. Only a snapshot that holds no id for it has it given another.
	ID    uint8
	Name  string
	Limit ipmi.Privilege // the highest level it may have over a LAN; zero for none
	// Key is zero for an account that IPMI may not use: its password is over 20 bytes, or it has none, or a restore lost the
	// key.
	Key  rmcp.Key
	Shut bool // the account is disabled or locked, or may not use IPMI messaging
	// was is what same knows the account by: a pointer, so that the digest it leads to shows in no print.
	was *account
}

// User is the account of the name, where the controller has one.
func (i *IPMI) User(name string) (IPMIUser, bool) {
	if i.users == nil {
		return IPMIUser{}, false
	}
	i.users.mu.Lock()
	defer i.users.mu.Unlock()
	a := i.users.named(name)
	if a == nil {
		return IPMIUser{}, false
	}
	limit := i.users.limitOf(a)
	return IPMIUser{ID: a.user, Name: a.name, Limit: limit, Key: a.password.key,
		Shut: a.shut(i.users.now()) || a.access&ipmitable.AccessMessaging == 0,
		was:  &account{id: a.id, name: a.name, password: secret{d: a.password.d}, changes: a.changes}}, true
}

// Login has a login over IPMI, whose password was right or not, count for the lockout as one over Redfish does, where
// IPMISettings.Locks has it count at all, and says whether it is let in. It is judged as the account is now, so that a right
// login neither opens a lock made since u was asked for nor gets past it. The login of an account that is gone, or whose
// password was set to another since, is refused and counts for nothing.
func (i *IPMI) Login(u IPMIUser, right bool) bool {
	if u.was == nil || i.users == nil {
		return false
	}
	i.users.mu.Lock()
	defer i.users.mu.Unlock()
	a := i.users.unchanged(u.was)
	if a != nil && !i.params.locks {
		return right && !a.shut(i.users.now())
	}
	return a != nil && i.users.judge(a, right)
}

// levelOf is the level of a: its role's, or its own where it has no role. It requires t.mu held.
func (t *table) levelOf(a *account) ipmi.Privilege {
	if a.role == "" {
		return a.level
	}
	return t.levels[a.role]
}

// limitOf is the highest level that a may have over a LAN, which is no callback connection. It requires t.mu held.
func (t *table) limitOf(a *account) ipmi.Privilege {
	limit := t.levelOf(a)
	if a.access&ipmitable.AccessCallback != 0 {
		return min(limit, ipmi.PrivilegeCallback)
	}
	return limit
}

// Standing is the highest level that the account of u may have now, for a session that u opened, and zero where the
// session may not go on: once the account is gone, renamed or disabled, or may not use IPMI messaging, or once its password
// was set to another, even where it has the first again. A lock ends no session, as over Redfish.
func (i *IPMI) Standing(u IPMIUser) ipmi.Privilege {
	if u.was == nil || i.users == nil {
		return 0
	}
	i.users.mu.Lock()
	defer i.users.mu.Unlock()
	a := i.users.unchanged(u.was)
	if a == nil || !a.enabled || a.access&ipmitable.AccessMessaging == 0 {
		return 0
	}
	return i.users.limitOf(a)
}

// IPMIRequest is a request over IPMI as the log of them holds it: nothing of its data, or of its answer's, but how many bytes
// it held.
type IPMIRequest struct {
	Channel   uint8  `json:"channel"`
	Session   uint32 `json:"session"`   // 0 outside a session
	Privilege uint8  `json:"privilege"` // the session's level as the request came
	NetFn     uint8  `json:"netFn"`
	Command   uint8  `json:"command"`
	// Code is the completion code it was answered with, nil where a fault left it neither carried out nor answered.
	Code   *uint8 `json:"code,omitempty"`
	Length int    `json:"length"`
	Fault  string `json:"fault,omitempty"` // the fault that applied to it
}

// IPMILogEntry is an entry of the log of the requests over IPMI. Times are on the node clock.
type IPMILogEntry struct {
	At   time.Time `json:"at"`
	Done time.Time `json:"done"`
	IPMIRequest
}

// maxIPMILog is how many requests over IPMI the log of them holds.
const maxIPMILog = 4096

// ipmiLog is the log of the requests over IPMI, which is apart from Redfish's as the two surfaces are.
type ipmiLog struct {
	clk     clock.Clock // the node's
	mu      sync.Mutex
	rows    []ipmiLogged
	dropped int // entries the log gave way to newer ones
}

type ipmiLogged struct {
	IPMILogEntry
	came uint64 // its place among the requests of every surface
}

func (l *ipmiLog) held() ([]ipmiLogged, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.rows), l.dropped
}

// Arrival is the place of a request that comes now, over a surface other than Redfish, among those of every surface.
func (s *Sim) Arrival() uint64 {
	if s.table == nil {
		return 0
	}
	s.table.mu.Lock()
	defer s.table.mu.Unlock()
	s.table.arrivals++
	return s.table.arrivals
}

// LogRequest logs a request over IPMI that is answered or lost now and whose Arrival was came. Those logged come in that order.
func (i *IPMI) LogRequest(e IPMILogEntry, came uint64) {
	l := &i.log
	e.Done = l.clk.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.rows) == maxIPMILog {
		l.rows = l.rows[1:] // the next append that finds no room copies those left
		l.dropped++
	}
	l.rows = append(l.rows, ipmiLogged{e, came})
}

// Log is the requests answered over IPMI, in the order they came, oldest first.
func (i *IPMI) Log() []IPMILogEntry {
	rows, _ := i.log.held()
	var out []IPMILogEntry
	for _, r := range rows {
		out = append(out, r.IPMILogEntry)
	}
	return out
}

// Dropped is how many entries the log of the requests over IPMI gave way to newer ones.
func (i *IPMI) Dropped() int {
	i.log.mu.Lock()
	defer i.log.mu.Unlock()
	return i.log.dropped
}

// Requests are those of Log and of the IPMI's together, in the order they came.
func (s *Sim) Requests() []LogEntry {
	rows, _ := s.ipmi.log.held()
	var out []LogEntry
	before := func(came uint64) {
		for ; len(rows) > 0 && rows[0].came < came; rows = rows[1:] {
			out = append(out, LogEntry{At: rows[0].At, Done: rows[0].Done, IPMI: &rows[0].IPMIRequest})
		}
	}
	if s.table != nil {
		for _, e := range s.table.answered() {
			before(e.came)
			out = append(out, e.LogEntry)
		}
	}
	before(math.MaxUint64)
	return out
}

// lanSwitch is what turns IPMI over LAN on and off.
type lanSwitch struct {
	at       Place // none for a controller that nothing turns it off on
	captured bool
	ended    uint64 // the times that every IPMI session ended: each reboot, and each time that at was set to false
}

// lanOf is the switch at the place at of src.
func lanOf(at Place, src Recorded) (lanSwitch, error) {
	if at == (Place{}) {
		return lanSwitch{}, nil
	}
	res, _ := src.Captured(at.Path) // of no body where there is none
	switch c := capturedFor(res.Body, []Property{{Pointer: at.Pointer}})[0]; string(c.value) {
	case "true":
		return lanSwitch{at: at, captured: true}, nil
	case "false":
		return lanSwitch{at: at}, nil
	}
	return lanSwitch{}, ErrLAN
}

// ErrLAN is a place said to enable IPMI over LAN at which the capture holds no boolean.
var ErrLAN = errors.New("controller: the capture holds no boolean at the place that enables IPMI over LAN")

// on is whether IPMI over LAN is enabled with the store as it is.
func (l lanSwitch) on(store []StoredValue) bool {
	if l.at == (Place{}) {
		return true
	}
	if v, ok := lookup(store)(l.at); ok {
		return string(v) == "true"
	}
	return l.captured
}

// IPMILAN says whether the controller answers IPMI over LAN now, which it does where that is enabled and the controller is
// not down, and how many times the IPMI sessions open with it have ended: one opened when the count was lower is over.
func (s *Sim) IPMILAN() (on bool, ended uint64) {
	s.wmu.Lock()
	on, ended = s.ipmi.lan.on(s.store), s.ipmi.lan.ended
	s.wmu.Unlock()
	return on && !s.Down(), ended
}

// IPMIRefusal is an account that cannot log in over IPMI whatever its level, and why: by its path, or by its user id where
// IPMI's users are a table of their own.
type IPMIRefusal struct{ Where, Why string }

// Why an account cannot log in over IPMI, the reason that no password mends first.
const (
	whyName   = "its user name is over the 16 bytes that IPMI takes"
	whyLost   = "a restore did not bring back its password, which IPMI needs: set it again"
	whyLength = "IPMI needs a password of 1 to 20 bytes"
)

// maxIPMIName is the most bytes of a user name in IPMI's login.
const maxIPMIName = 16

// IPMIRefusals are the users of IPMI that cannot log in there, of a controller that holds keys for it.
func (s *Sim) IPMIRefusals() []IPMIRefusal {
	if s.table == nil || !s.ipmi.users.ipmi {
		return nil
	}
	s.ipmi.users.mu.Lock()
	defer s.ipmi.users.mu.Unlock()
	var out []IPMIRefusal
	for _, a := range s.ipmi.users.accounts {
		why := a.noLogin()
		if why == "" {
			continue
		}
		where := s.accts + "/" + s.ipmi.users.segment(a)
		if s.split() {
			where = fmt.Sprintf("IPMI user %d", a.user)
		}
		out = append(out, IPMIRefusal{Where: where, Why: why})
	}
	return out
}

// noLogin is why a has no name or password that a login over IPMI takes, "" where it has both.
func (a *account) noLogin() string {
	switch {
	case len(a.name) > maxIPMIName:
		return whyName
	case a.password.lost:
		return whyLost
	case a.password.key.IsZero():
		return whyLength
	}
	return ""
}

// overIPMI says whether a, of the accounts that Redfish shows, may use IPMI where the controller serves it from them. That a is
// disabled or locked is told apart. It requires s.table.mu held.
func (s *Sim) overIPMI(a *account) bool {
	return s.table.ipmi && !s.ipmi.elsewhere && a.noLogin() == "" && a.access&ipmitable.AccessMessaging != 0 &&
		s.table.limitOf(a) != 0
}

// same is the account that was is of, if it still has its password.
func (t *table) same(was *account) *account {
	a := t.byID(was.id)
	if a == nil || a.name != was.name || !sameSecret(was.password, a.password) {
		return nil
	}
	return a
}

// unchanged is same where no other password was set in between either.
func (t *table) unchanged(was *account) *account {
	a := t.same(was)
	if a == nil || a.changes != was.changes {
		return nil
	}
	return a
}

// secretOf is the secret of a password: its digest and, where the controller serves IPMI, its key. A password that no
// login presents has no key, since IPMI would take an empty one for right.
func (t *table) secretOf(password string) secret {
	s := digested(password)
	if t.ipmi && credential(password) {
		s.key, _ = rmcp.NewKey([]byte(password)) // none for one that is too long
	}
	return s
}

// restored is the secret of the account that c keeps, configured with initial if at all. A password that is still the one
// configured has its key again; any other has only the key that c was handed in process.
func (t *table) restored(c SavedAccount, initial secret) secret {
	s := secret{d: slices.Clone(c.Digest)}
	if !t.ipmi {
		return s
	}
	s.size = c.Size
	if sameSecret(s, initial) {
		s.key, s.lost = initial.key, initial.lost
	} else {
		s.key = c.Key
		s.lost = c.Key.IsZero() && (c.HadKey || c.User == 0)
	}
	return s
}

// freeUser is the lowest IPMI user id that none of accounts has, or 0 where the controller serves no IPMI.
func (t *table) freeUser(accounts []*account) uint8 {
	if !t.ipmi {
		return 0
	}
	id := uint8(firstUser)
	for hasUser(accounts, id) {
		id++
	}
	return id
}

func hasUser(accounts []*account, id uint8) bool {
	return slices.ContainsFunc(accounts, func(a *account) bool { return a.user == id })
}

// restoredUser is the IPMI user id of the created account that c keeps, beside accounts, and whether it can be: the one it
// had, or a free one where the controller that saved it served no IPMI.
func (t *table) restoredUser(c SavedAccount, accounts []*account) (uint8, bool) {
	if !t.ipmi || c.User == 0 {
		return t.freeUser(accounts), true
	}
	return c.User, c.User >= firstUser && c.User <= lastUser && !hasUser(accounts, c.User)
}

// accessOf are the access bits of the account that c keeps.
func (t *table) accessOf(c SavedAccount) uint8 {
	if !t.ipmi || c.Access == nil {
		return defaultAccess
	}
	return *c.Access
}

// keepsIPMI says whether what c keeps of its use over IPMI is what a controller could have saved.
func (c SavedAccount) keepsIPMI() bool {
	return (c.Size == 0 || c.Size == 16 || c.Size == 20) && (c.Access == nil || *c.Access&^ipmitable.AccessBits == 0)
}

// takeKeys takes the IPMI keys of the accounts of from that t has too, each with the same password.
func (t *table) takeKeys(from *table) {
	if !t.ipmi {
		return
	}
	from.mu.Lock()
	held := make([]account, len(from.accounts))
	for i, a := range from.accounts {
		held[i] = *a
	}
	from.mu.Unlock()
	t.mu.Lock()
	defer t.mu.Unlock()
	for i := range held {
		if a := t.same(&held[i]); a != nil && !held[i].password.key.IsZero() {
			a.password = held[i].password
		}
	}
}
