// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"context"
	"errors"
	"slices"

	"github.com/sineferro/libhootl/net/rmcp"
	"github.com/sineferro/tyto/controller/ipmitable"
)

// nullUser is the IPMI user id of the user without a name, which is disabled and can be given nothing.
const nullUser = 1

// defaultAccess are the access bits of an account that none were set for.
const defaultAccess = ipmitable.AccessMessaging

// IPMITable is the users of IPMI, which are the accounts unless they are a table of their own, and the channel, as the user and
// channel commands of IPMI read and write them. A write passes the gates that an account write over Redfish does and takes
// its turn among them. ipmitable.ErrEnded refuses it where ctx ends first or the controller is down, as either ends IPMI's
// sessions or silences it, and ipmitable.ErrState on a controller that takes no writes and, but for Control and Identify, in
// lockdown.
type IPMITable struct {
	s     *Sim
	ctx   context.Context
	may   func() error
	stale *Frozen // nil for a surface that is not stale
}

// IPMITable is the table of a controller that serves IPMI. Each write asks may in its turn, when no other can change an
// account, whether the one who asked for it still may, and changes nothing where it gives an error, which the write then
// returns.
func (s *Sim) IPMITable(ctx context.Context, may func() error) IPMITable {
	return IPMITable{s: s, ctx: ctx, may: may}
}

// Stale is i as a surface that went stale with f has it: it reads f, and judges a password and writes as i does.
func (i IPMITable) Stale(f *Frozen) IPMITable {
	i.stale = f
	return i
}

// view is what a read is answered from.
func (i IPMITable) view() View {
	if i.stale != nil {
		return i.stale.Own
	}
	return Live(i.s.m.View())
}

// memory is that of the controller which a read shows, nil where it shows what the controller holds now.
func (i IPMITable) memory() *Memory {
	if i.stale == nil {
		return nil
	}
	return i.s.remembered(i.stale.Own)
}

// Users are the users, by their ids.
func (i IPMITable) Users() ipmitable.UserTable {
	if m := i.memory(); m != nil {
		return m.users
	}
	return i.s.ipmi.users.userTable()
}

// userTable is t as IPMI shows it, of no user for a nil one.
func (t *table) userTable() ipmitable.UserTable {
	if t == nil {
		return ipmitable.UserTable{}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	out := ipmitable.UserTable{Max: lastUser}
	for _, a := range t.accounts {
		out.Users = append(out.Users, ipmitable.UserEntry{ID: a.user, Name: a.name, Enabled: a.enabled, Fixed: a.configured,
			Access: a.access, Limit: t.levelOf(a), NoSOL: a.noSOL})
	}
	return out
}

// write runs f in the turn of a write, once the gates let it by.
func (i IPMITable) write(f func() error) error {
	return i.turn(func() error {
		i.s.wmu.Lock()
		locked := i.s.locked
		i.s.wmu.Unlock()
		if locked {
			return ipmitable.ErrState
		}
		return f()
	})
}

// writeIdle is write for what an update's lock refuses too, with ipmitable.ErrBusy: reset says whether f resets the controller.
func (i IPMITable) writeIdle(reset bool, f func() error) error {
	return i.write(func() error {
		if i.s.writesLocked(reset) {
			return ipmitable.ErrBusy
		}
		return f()
	})
}

// turn is write by what a lockdown lets by.
func (i IPMITable) turn(f func() error) error {
	s := i.s
	if s.writeRules == nil {
		return ipmitable.ErrState
	}
	if !s.writer.take(i.ctx, writeWaits) {
		return ipmitable.ErrEnded
	}
	defer s.handOn()
	defer s.writer.give()
	if s.Down() {
		return ipmitable.ErrEnded
	}
	if err := i.may(); err != nil {
		return err
	}
	return f()
}

// change has f change the account of a user id, with t.mu held. Where there is none, a request that asks for what an id
// without a user has changes nothing, which is no error.
func (i IPMITable) change(id uint8, nothing bool, f func(t *table, a *account) error) error {
	return i.write(func() error {
		t := i.s.ipmi.users
		t.mu.Lock()
		defer t.mu.Unlock()
		a, err := t.user(id)
		switch {
		case err == nil:
			return f(t, a)
		case nothing && !errors.Is(err, ipmitable.ErrRange):
			return nil
		}
		return err
	})
}

// user is the account of an IPMI user id.
func (t *table) user(id uint8) (*account, error) {
	switch {
	case id < nullUser || id > lastUser:
		return nil, ipmitable.ErrRange
	case id == nullUser:
		return nil, ipmitable.ErrState
	}
	if n := slices.IndexFunc(t.accounts, func(a *account) bool { return a.user == id }); n >= 0 {
		return t.accounts[n], nil
	}
	return nil, ipmitable.ErrNoUser
}

// SetName names a user. A name for an id that has none makes an account, disabled, without a password or IPMI messaging, and
// of the role at the lowest level, or without access where the users are a table of their own. An empty name deletes the
// account. One that the controller was configured with can be neither renamed nor deleted, as over Redfish. The name that a
// user is shown to have, which is cut, is the one it has.
func (i IPMITable) SetName(id uint8, name string) error {
	return i.write(func() error {
		s, t := i.s, i.s.ipmi.users
		t.mu.Lock()
		defer t.mu.Unlock()
		a, err := t.user(id)
		switch {
		case errors.Is(err, ipmitable.ErrRange):
			return err
		case a == nil && name == "" || a != nil && a.shown() == name:
			return nil
		case id == nullUser || a != nil && a.configured:
			return ipmitable.ErrState
		case name == "":
			t.delete(a)
			return nil
		case !t.names(name) || t.taken(name, a):
			return ipmitable.ErrField
		case a != nil:
			t.end(a)
			a.name = name
			return nil
		}
		made := &account{name: name, password: t.secretOf(""), user: id}
		if !s.split() {
			if made.role, err = s.lowestRole(); err != nil {
				return err
			}
		}
		t.add(made)
		return nil
	})
}

// SetPassword sets a password, which the account policy judges, as one over Redfish. It ends nothing where the user has the
// password already, and gives back the key that a restore lost.
func (i IPMITable) SetPassword(id uint8, password string, wide bool) error {
	return i.change(id, false, func(t *table, a *account) error {
		if !t.validPassword(password) {
			return ipmitable.ErrField
		}
		set := t.secretOf(password)
		set.size = sizeOf(wide)
		if sameSecret(set, a.password) {
			a.password = set
			return ipmitable.ErrSamePassword
		}
		t.setPassword(a, set, i.s.writeRules.KeepSessions)
		return nil
	})
}

// sizeOf is the size a password is given in over IPMI.
func sizeOf(wide bool) uint8 {
	if wide {
		return 20
	}
	return 16
}

// TestPassword says whether a user has a password, and has it in the size that it was set with, if that was over IPMI. It is
// no login, so that the lockout is not concerned.
func (i IPMITable) TestPassword(id uint8, password string, wide bool) error {
	t := i.s.ipmi.users
	t.mu.Lock()
	defer t.mu.Unlock()
	a, err := t.user(id)
	switch {
	case err != nil:
		return err
	case a.password.size != 0 && a.password.size != sizeOf(wide):
		return ipmitable.ErrPasswordSize
	case !sameSecret(t.secretOf(password), a.password):
		return ipmitable.ErrPassword
	}
	return nil
}

// shown is the name of a as IPMI has room for it.
func (a *account) shown() string { return a.name[:min(len(a.name), maxIPMIName)] }

// Enable enables or disables an account, which Redfish then shows as Enabled. Disabling it ends its sessions.
func (i IPMITable) Enable(id uint8, on bool) error {
	return i.change(id, !on, func(t *table, a *account) error {
		if !on {
			t.end(a)
		}
		a.enabled = on
		return nil
	})
}

// SetAccess gives a user a level, unless it has it already, and sets its access bits. An account gets the one role of the
// level, and is refused whole where no role has it, or more than one. So is another level for one that the controller was
// configured with, in either table.
func (i IPMITable) SetAccess(id uint8, bits *uint8, limit rmcp.Privilege) error {
	return i.change(id, limit == 0 && (bits == nil || *bits == 0), func(t *table, a *account) error {
		switch {
		case limit == t.levelOf(a):
		case a.configured:
			return ipmitable.ErrState
		case i.s.split():
			a.level = limit
		default:
			role, err := i.s.roleOf(limit)
			if err != nil {
				return err
			}
			a.role = role
		}
		if bits != nil {
			a.access = *bits
		}
		return nil
	})
}

// Channel is how the channel may be used.
func (i IPMITable) Channel() (active, kept ipmitable.ChannelAccess) {
	if m := i.memory(); m != nil {
		return m.active, m.kept
	}
	return i.s.ipmi.channel.access(i.s.lives.Load())
}

// SetChannel changes how the channel may be used; change says whether it wrote the kept one, if only to what it was. Unlike an
// account write, a lock that an update has on writes refuses it, with ipmitable.ErrBusy.
func (i IPMITable) SetChannel(change func(active, kept *ipmitable.ChannelAccess) bool) error {
	return i.writeIdle(false, func() error {
		i.s.ipmi.channel.change(i.s.lives.Load(), change)
		return nil
	})
}

// roleOf is the role that this controller holds at a level, where there is one and no more.
func (s *Sim) roleOf(level rmcp.Privilege) (string, error) {
	var found []string
	for role, l := range s.table.levels {
		if l == level && s.knownRole(role) {
			found = append(found, role)
		}
	}
	if len(found) != 1 {
		return "", ipmitable.ErrState
	}
	return found[0], nil
}

// lowestRole is the role at the lowest level that any has.
func (s *Sim) lowestRole() (string, error) {
	var lowest rmcp.Privilege
	for role, l := range s.table.levels {
		if l != 0 && (lowest == 0 || l < lowest) && s.knownRole(role) {
			lowest = l
		}
	}
	return s.roleOf(lowest)
}
