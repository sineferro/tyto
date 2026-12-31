// SPDX-License-Identifier: BSD-3-Clause

package ipmi

import (
	"errors"
	"time"

	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/libhootl/ipmi/records"
	"github.com/sineferro/libhootl/net/rmcp"
	"github.com/sineferro/tyto/controller/ipmitable"
)

// ErrConfig refuses a Config that no engine can serve. It names the rule broken in fixed words.
var ErrConfig = errors.New("ipmi: config cannot be served")

// Config is what the surface is told. A field left at its zero value has the default it names.
type Config struct {
	// Seed gives every session id, random number and initialization vector: the same seed, clock steps and datagrams make the
	// same answers. A second engine with the seed repeats the ids and random numbers of the first, and a recorded login may
	// then hold again. So a surface that restarts calls End on the engine it has, and a caller that builds another engine
	// gives it a seed of its own, such as one made of the first seed and a count. An engine without a seed draws from the
	// system's entropy.
	Seed []byte
	// GUID is the system's, as RAKP Message 2 carries it.
	GUID [16]byte
	// Channel is the number of the LAN channel served, 1 to 11. The default is 1.
	Channel uint8
	// Limit is the highest level the channel allows. The default is ipmi.PrivilegeAdministrator.
	Limit ipmi.Privilege
	// Suites are the cipher suites offered, in order. The default is 3 and 17, each at every level. A suite without integrity,
	// 0, 1, 6 or 15, lets anyone who knows a session's id send in it.
	Suites []Suite
	// SuiteLimits holds each login to the Limit of its suite, or to the level that Table has for it once the levels were set.
	// The default only tells them.
	SuiteLimits bool
	// Sessions is the most sessions open at once, up to 63. The default is DefaultSessions.
	Sessions int
	// Timeout is how long a session may be idle. The default is 60 seconds.
	Timeout time.Duration
	// Capabilities is nil for the default: no IPMI 1.5 authentication types, and user names that are not null.
	Capabilities *Capabilities
	// HideUsers answers a login that the user's account refuses, or that names no user, as one whose password is wrong. The
	// default tells them apart. To offer cipher suite 0 defeats it: that suite asks for no password, so only a user who may
	// log in gets a session.
	HideUsers bool
	Statuses  Statuses
	Codes     Codes
	// Levels overrides the level that commands need. One whose command is not served changes nothing.
	Levels map[ipmi.Command]ipmi.Privilege
	// Device is what Get Device ID tells, beside the revision that Table gives. The default is of no number, maker or product,
	// and supports nothing.
	Device ipmitable.Device
	// Records are the sensor data records in order, each of an id and a sensor of its own. The default is none.
	Records []records.Stored
	// SEL serves the commands of the system event log, which Table then has.
	SEL bool
	// LogAddsDropped has each Add SEL Entry store nothing and answer with the id FFFFh. The default stores an event, and drops
	// any other record under its own id.
	LogAddsDropped bool
	// LogReadsWhole has a Get SEL Entry give whole records alone, and refuse an offset and a count but FFh. The default gives
	// parts.
	LogReadsWhole bool
	// SOLNotices has serial over LAN tell its console when the host goes off or on, refuse what is typed while it is off, and
	// tell the console when another's command ends it. The default tells nothing, and takes what is typed to a host that is off.
	SOLNotices bool
	// InvalidSensor is how a sensor without a valid reading answers. The default is a raw value of zero, with the reading
	// unavailable and the sensor scanned.
	InvalidSensor *InvalidSensor
	// MostRead is the most bytes of a FRU inventory device that a read gives. The default is the most there may be, which
	// is what an answer holds beside their count.
	MostRead int
	// WarmReset serves Warm Reset, as the reset that Cold Reset is.
	WarmReset bool
	// SOL, where set, serves serial over LAN, which needs Table. The default is none of it.
	SOL *SOL
	// OEM are the OEM and group-extension commands, which need Table. The first that takes a request answers it, and a command
	// that the engine or a Handler serves is never one of them. The default is none of them.
	OEM []OEMCommand
	// Handlers are the commands served beside the engine's own, which they may not replace.
	Handlers map[ipmi.Command]Handler
	// Table, where set, gives what the user, channel, device, chassis, record, sensor and FRU commands read and write, and
	// has them served. It is asked for each time, and it and what it gives are called as a Handler is. How the channel may be
	// used is then as Table says, and not as Limit does: a datagram outside a session is dropped while the channel takes no
	// IPMI message, but for a ping, and no session has a level over the channel's limit. A session that this lowered keeps the
	// lower level. A write of the table asks may, once no other write can come between, whether the session that it is for may
	// still make it, and where may gives an error it changes nothing and returns that. may is nil where nothing is to be
	// written.
	Table func(may func() error) Table
	// Came, where set, is told of each request as it comes, before anything is done for it. It says whether the request is
	// served at all, and gives the fault that applies to it, the zero Fault for none and a FaultExpire only for one in a
	// session. It is called as a Handler is. The messages of a login, a ping and a datagram that is dropped are no requests.
	Came func(c ipmi.Command, inSession bool) (Fault, bool)
	// Later is given what a FaultLatency holds back, and is set where Came is. It calls answer once, after d has passed, as
	// Handle is called and with whether the request is served still, and sends what that gives as Handle's answer.
	Later func(d time.Duration, answer func(served bool) []byte)
	// Opened, where set, is told of each session as it opens, with how many are open then, and says whether the login is
	// answered. It is called as a Handler is.
	Opened func(sessions int) bool
	// Ran, where set, is told of each request that is answered, before its answer is given, and of each that a fault left
	// without one. It is called as a Handler is.
	Ran func(Ran)
	// Ended, where set, is how many times every session has ended at once, which only rises. A session that opened before its
	// last rise is gone from all that the engine does or tells. It is called as a Handler is, and by Counts too.
	Ended func() uint64
}

// Ran is a request that was answered, or that met a fault, as a log may show it: it holds nothing of the data that came or
// went.
type Ran struct {
	Channel uint8
	Session uint32         // 0 outside a session
	Level   ipmi.Privilege // the session's as the request came, 0 outside one
	Command ipmi.Command
	Code    uint8     // the completion code
	Length  int       // how many bytes of data came
	At      time.Time // when it came, or when its FaultLatency was over
	Fault   FaultKind // that of the fault that applied, "" for none
	Lost    bool      // it was not carried out, as the fault had no session left for it, and has no code
}

// Suite is a cipher suite offered, by the id rmcp.LookupSuite knows it by. It is one that rmcp.Serves.
type Suite struct {
	ID uint8
	// Limit is the highest level the suite may be used at, zero being every level, which is told as that of an administrator.
	// It is held to only under Config.SuiteLimits.
	Limit ipmi.Privilege
}

// Capabilities is what Get Channel Authentication Capabilities reports beside the support of RMCP+. Neither field changes
// who may log in.
type Capabilities struct {
	// Types is the IPMI 1.5 authentication types, bits 0 to 5 without bit 3, which is reserved.
	Types uint8
	// Login is the bits 0 to 4 of the login status: anonymous login, null and other user names, and user level and per-message
	// authentication disabled.
	Login uint8
}

// Statuses are the status codes that refuse a session setup, by what is wrong.
type Statuses struct {
	NoSuite     rmcp.Status // no offered suite is proposed, or none at the level asked for: rmcp.StatusNoSuiteMatch
	NoResources rmcp.Status // every session is taken: rmcp.StatusNoResources
	Level       rmcp.Status // an Open Session Request for a level there is not: rmcp.StatusInvalidRole
	UnknownUser rmcp.Status // no such user, or not of the level it is looked up with: rmcp.StatusUnauthorizedName
	Disabled    rmcp.Status // AccessDisabled, or User.Login refused: rmcp.StatusUnauthorizedName
	NameLength  rmcp.Status // a name over 16 bytes, or padded: rmcp.StatusInvalidNameLength
	Privilege   rmcp.Status // RAKP Message 1 for a level there is not, or of a user with no access: rmcp.StatusUnauthorizedRole
	Integrity   rmcp.Status // the console does not hold the password: rmcp.StatusInvalidCheckValue
}

// Codes are the completion codes that refuse a command, by what is wrong.
type Codes struct {
	Unserved  uint8 // 0xc1
	Privilege uint8 // the session's level is too low, or there is no session: 0xd4
	Length    uint8 // 0xc7
	Field     uint8 // 0xcc
	// Those of a request that Table refuses.
	Busy         uint8 // ipmitable.ErrBusy: 0xc0
	State        uint8 // ipmitable.ErrState: 0xd5
	Range        uint8 // ipmitable.ErrRange: 0xc9
	Absent       uint8 // ipmitable.ErrNoUser: 0xcb
	SamePassword uint8 // ipmitable.ErrSamePassword: 0, as though it were set
	// NoDevice answers for a FRU inventory device that is not there: 0xcb.
	NoDevice uint8
	Full     uint8 // ipmitable.ErrFull: 0xc4
}

// Accounts are the users that may log in. The engine calls it, and what it returns, only from Handle, and holds no lock while
// it does.
type Accounts interface {
	// User is the user of the name, and whether it may log in now; where it may not, the User says nothing. One whose Key,
	// Login or Standing was never set is taken for AccessUnknown. It is asked at RAKP Message 1 and again at Message 3, which
	// is judged by the second.
	User(name string) (User, Access)
}

// Access says whether a name may log in.
type Access uint8

// The answers of Accounts.User.
const (
	AccessUnknown  Access = iota // there is no such user
	AccessDisabled               // it is disabled or locked out
	AccessGranted
)

// User is an account as IPMI sees it.
type User struct {
	ID    uint8 // the user id, up to 63
	Key   rmcp.Key
	Limit ipmi.Privilege // the highest level it may have, zero being no access
	// Login is told of the login that the user was looked up for, once: whether the console proved that it holds the
	// password. What it returns is whether the user is let in. Where it is not though the password was right, since its
	// account was locked, disabled or changed meanwhile, the login is refused with Statuses.Disabled. Under cipher suite 0,
	// which asks for no password, it is not called.
	Login func(right bool) bool
	// Standing is the highest level that a session this user opened may have now, zero where it is to end: the account is
	// gone, disabled, of another password or of no access. It is asked of every open session as each datagram comes, before
	// the datagram is read. A session whose limit it lowered keeps the lower one.
	Standing func() ipmi.Privilege
}
