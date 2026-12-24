// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/internal/rmcp"
)

// The IPMI user ids given. 1 is by convention the null user's, and there is an id for each account a controller holds.
const (
	firstUser = 2
	lastUser  = firstUser + MaxAccounts - 1
)

// usersOf is the table of the users of IPMI: table, or where they are split one that starts as table does, under the same policy.
// Being apart, the two share no lockout, and nothing done to a user of one ends a session of the other.
func (t *table) usersOf(ss Sessions) *table {
	if !ss.IPMI || !ss.SplitUsers {
		return t
	}
	u := &table{ipmi: true, levels: ss.Levels, captured: t.captured, kept: t.kept, now: t.now}
	u.configure(ss.Accounts)
	return u
}

// split says whether the users of IPMI are a table of their own.
func (s *Sim) split() bool { return s.users != s.table }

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

// IPMIUser is the account of the name, where the controller has one.
func (s *Sim) IPMIUser(name string) (IPMIUser, bool) {
	if s.table == nil {
		return IPMIUser{}, false
	}
	s.users.mu.Lock()
	defer s.users.mu.Unlock()
	a := s.users.named(name)
	if a == nil {
		return IPMIUser{}, false
	}
	limit := s.users.limitOf(a)
	return IPMIUser{ID: a.user, Name: a.name, Limit: limit, Key: a.password.key,
		Shut: a.shut(s.users.now()) || a.access&ipmitable.AccessMessaging == 0,
		was:  &account{id: a.id, name: a.name, password: secret{d: a.password.d}, changes: a.changes}}, true
}

// IPMILogin has a login over IPMI, whose password was right or not, count for the lockout as one over Redfish does, where
// Sessions.Locks has it count at all, and says whether it is let in. It is judged as the account is now, so that a right
// login neither opens a lock made since u was asked for nor gets past it. The login of an account that is gone, or whose
// password was set to another since, is refused and counts for nothing.
func (s *Sim) IPMILogin(u IPMIUser, right bool) bool {
	if u.was == nil || s.table == nil {
		return false
	}
	s.users.mu.Lock()
	defer s.users.mu.Unlock()
	a := s.users.unchanged(u.was)
	if a != nil && !s.params.locks {
		return right && !a.shut(s.users.now())
	}
	return a != nil && s.users.judge(a, right)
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

// IPMIStanding is the highest level that the account of u may have now, for a session that u opened, and zero where the
// session may not go on: once the account is gone, renamed or disabled, or may not use IPMI messaging, or once its password
// was set to another, even where it has the first again. A lock ends no session, as over Redfish.
func (s *Sim) IPMIStanding(u IPMIUser) ipmi.Privilege {
	if u.was == nil || s.table == nil {
		return 0
	}
	s.users.mu.Lock()
	defer s.users.mu.Unlock()
	a := s.users.unchanged(u.was)
	if a == nil || !a.enabled || a.access&ipmitable.AccessMessaging == 0 {
		return 0
	}
	return s.users.limitOf(a)
}

// IPMIRequest is a request over IPMI as the log of them holds it: nothing of its data but how many bytes there were.
type IPMIRequest struct {
	At, Done       time.Time // on the node clock
	Channel        uint8
	Session        uint32 // 0 outside a session
	Privilege      uint8  // the session's level as the request came
	NetFn, Command uint8
	Code           uint8 // the completion code it was answered with
	Length         int
	Fault          string // the fault that applied to it, "" for none
	Lost           bool   // the fault left it neither carried out nor answered, so that it has no code
}

// maxIPMILog is how many requests over IPMI the log of them holds.
const maxIPMILog = 4096

// ipmiLog is the log of the requests over IPMI, which is apart from Redfish's as the two surfaces are.
type ipmiLog struct {
	mu      sync.Mutex
	rows    []ipmiLogged
	dropped int // entries the log gave way to newer ones
}

type ipmiLogged struct {
	IPMIRequest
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

// IPMIAnswered logs a request over IPMI that is answered or lost now and whose Arrival was came. Those logged come in that order.
func (s *Sim) IPMIAnswered(r IPMIRequest, came uint64) {
	r.Done = s.clk.Now()
	l := &s.ipmiLog
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.rows) == maxIPMILog {
		l.rows = l.rows[1:] // the next append that finds no room copies those left
		l.dropped++
	}
	l.rows = append(l.rows, ipmiLogged{r, came})
}

// IPMILog is the requests answered over IPMI, in the order they came, oldest first.
func (s *Sim) IPMILog() []IPMIRequest {
	rows, _ := s.ipmiLog.held()
	var out []IPMIRequest
	for _, r := range rows {
		out = append(out, r.IPMIRequest)
	}
	return out
}

// IPMIDropped is how many entries the log of the requests over IPMI gave way to newer ones.
func (s *Sim) IPMIDropped() int {
	s.ipmiLog.mu.Lock()
	defer s.ipmiLog.mu.Unlock()
	return s.ipmiLog.dropped
}

// Answered is a request of either log: the one member that is not nil.
type Answered struct {
	Redfish *LogEntry
	IPMI    *IPMIRequest
}

// Requests are those of Log and of IPMILog together, in the order they came.
func (s *Sim) Requests() []Answered {
	rows, _ := s.ipmiLog.held()
	var out []Answered
	before := func(came uint64) {
		for ; len(rows) > 0 && rows[0].came < came; rows = rows[1:] {
			out = append(out, Answered{IPMI: &rows[0].IPMIRequest})
		}
	}
	if s.table != nil {
		for _, e := range s.table.answered() {
			before(e.came)
			out = append(out, Answered{Redfish: &e.LogEntry})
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
func (l lanSwitch) on(store []Kept) bool {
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
	on, ended = s.lan.on(s.store), s.lan.ended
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
	if s.table == nil || !s.users.ipmi {
		return nil
	}
	s.users.mu.Lock()
	defer s.users.mu.Unlock()
	var out []IPMIRefusal
	for _, a := range s.users.accounts {
		var why string
		switch {
		case len(a.name) > maxIPMIName:
			why = whyName
		case a.password.lost:
			why = whyLost
		case a.password.key.IsZero():
			why = whyLength
		default:
			continue
		}
		where := s.accts + "/" + a.id
		if s.split() {
			where = fmt.Sprintf("IPMI user %d", a.user)
		}
		out = append(out, IPMIRefusal{Where: where, Why: why})
	}
	return out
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
func (t *table) restored(c Created, initial secret) secret {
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
func (t *table) restoredUser(c Created, accounts []*account) (uint8, bool) {
	if !t.ipmi || c.User == 0 {
		return t.freeUser(accounts), true
	}
	return c.User, c.User >= firstUser && c.User <= lastUser && !hasUser(accounts, c.User)
}

// accessOf are the access bits of the account that c keeps.
func (t *table) accessOf(c Created) uint8 {
	if !t.ipmi || c.Access == nil {
		return defaultAccess
	}
	return *c.Access
}

// keepsIPMI says whether what c keeps of its use over IPMI is what a controller could have saved.
func (c Created) keepsIPMI() bool {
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
