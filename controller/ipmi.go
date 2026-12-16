// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"slices"

	"github.com/sineferro/tyto/internal/ipmi"
)

// The IPMI user ids given. 1 is by convention the null user's, and there is an id for each account a controller holds.
const (
	firstUser = 2
	lastUser  = firstUser + MaxAccounts - 1
)

// IPMIUser is an account as IPMI over LAN sees it, as it was when it was asked for.
type IPMIUser struct {
	// ID is the user id: the lowest that was free when the account was made, and the account's for as long as it exists,
	// over a crash, a level move and a restore. Only a snapshot that holds no id for it has it given another.
	ID         uint8
	Name, Role string
	// Key is zero for an account that IPMI may not use: its password is over 20 bytes, or it has none, or a restore lost the
	// key.
	Key  ipmi.Key
	Shut bool // the account is disabled or locked
	// was is what same knows the account by: a pointer, so that the digest it leads to shows in no print.
	was *account
}

// IPMIUser is the account of the name, where the controller has one.
func (s *Sim) IPMIUser(name string) (IPMIUser, bool) {
	if s.t == nil {
		return IPMIUser{}, false
	}
	s.t.mu.Lock()
	defer s.t.mu.Unlock()
	a := s.t.named(name)
	if a == nil {
		return IPMIUser{}, false
	}
	return IPMIUser{ID: a.user, Name: a.name, Role: a.role, Key: a.password.key, Shut: a.shut(s.t.now()),
		was: &account{id: a.id, name: a.name, password: secret{d: a.password.d}}}, true
}

// IPMILogin has a login over IPMI, whose password was right or not, count for the lockout as one over Redfish does, and
// says whether it is let in. It is judged as the account is now, so that a right login neither opens a lock made since u
// was asked for nor gets past it. The login of an account that is gone, or whose password is another by now, is refused and
// counts for nothing.
func (s *Sim) IPMILogin(u IPMIUser, right bool) bool {
	if u.was == nil || s.t == nil {
		return false
	}
	s.t.mu.Lock()
	defer s.t.mu.Unlock()
	a := s.t.same(u.was)
	return a != nil && s.t.judge(a, right)
}

// IPMIRefusal is an account, by its path, that cannot log in over IPMI whatever its role, and why.
type IPMIRefusal struct{ Path, Why string }

// Why an account cannot log in over IPMI, the reason that no password mends first.
const (
	whyName   = "its user name is over the 16 bytes that IPMI takes"
	whyLost   = "a restore did not bring back its password, which IPMI needs: set it again"
	whyLength = "IPMI needs a password of 1 to 20 bytes"
)

// maxIPMIName is the most bytes of a user name in IPMI's login.
const maxIPMIName = 16

// IPMIRefusals are the accounts that log in over Redfish alone, though the controller holds keys for IPMI.
func (s *Sim) IPMIRefusals() []IPMIRefusal {
	if s.t == nil || !s.t.ipmi {
		return nil
	}
	s.t.mu.Lock()
	defer s.t.mu.Unlock()
	var out []IPMIRefusal
	for _, a := range s.t.accounts {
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
		out = append(out, IPMIRefusal{Path: s.accts + "/" + a.id, Why: why})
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

// secretOf is the secret of a password: its digest and, where the controller serves IPMI, its key. A password that no
// login presents has no key, since IPMI would take an empty one for right.
func (t *table) secretOf(password string) secret {
	s := digested(password)
	if t.ipmi && credential(password) {
		s.key, _ = ipmi.NewKey([]byte(password)) // none for one that is too long
	}
	return s
}

// restored is the secret of the account that c keeps, configured with initial if at all. A password that is still the one
// configured has its key again; any other has only the key that c was handed in process.
func (t *table) restored(c Created, initial secret) secret {
	s := secret{d: slices.Clone(c.Digest)}
	switch {
	case !t.ipmi:
	case sameSecret(s, initial):
		return initial
	default:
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

// takeKeys takes the IPMI keys of the accounts of from that t has too, each with the same password.
func (t *table) takeKeys(from []account) {
	if !t.ipmi {
		return
	}
	for i := range from {
		if a := t.same(&from[i]); a != nil && !from[i].password.key.IsZero() {
			a.password = from[i].password
		}
	}
}
