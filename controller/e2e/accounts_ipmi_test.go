// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/libhootl/encoding/jsonwalk"
	proto "github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/libhootl/net/rmcp"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/ipmitable"
)

// roomy is a policy under which a password may be too long for an IPMI key, with the lockout of policyA.
var roomy = policyA.with("MinPasswordLength", 1, "MaxPasswordLength", 64)

// levelsA are the levels of the roles over IPMI, and channelA how its channel may be used, until a test sets another.
var (
	levelsA = map[string]proto.Privilege{"Administrator": proto.PrivilegeAdministrator, "Operator": proto.PrivilegeOperator,
		"ReadOnly": proto.PrivilegeUser}
	channelA = ipmitable.ChannelAccess{Mode: 0x22, Limit: proto.PrivilegeAdministrator}
)

// ipmiRig is an account rig whose controller serves IPMI, with more accounts configured after the rig's own.
func ipmiRig(t *testing.T, more ...controller.Account) *wrig {
	t.Helper()
	return ipmiRigOf(t, levelsA, more...)
}

func ipmiRigOf(t *testing.T, levels map[string]proto.Privilege, more ...controller.Account) *wrig {
	t.Helper()
	ss := sessionsFrom([]byte("seed-ipmi"), append(slices.Clone(configured), more...), families[0].rules)
	is := controller.IPMISettings{Levels: levels, Channel: channelA, Locks: true}
	return writeRigOn(t, families[0], acctTree(acctMap, acctRoles, roomy), controller.WithSessions(ss), controller.WithIPMI(is))
}

// Where logins over IPMI do not count, none moves the failures that Redfish counts, and a lock of Redfish's still refuses one.
func TestIPMILoginUncounted(t *testing.T) {
	const name, password = "lock-a", "pw-lock-01"
	ss := sessionsFrom([]byte("seed-ipmi"), configured, families[0].rules)
	is := controller.IPMISettings{Levels: levelsA, Channel: channelA}
	w := writeRigOn(t, families[0], acctTree(acctMap, acctRoles, roomy), controller.WithSessions(ss), controller.WithIPMI(is))
	w.enrolled(name, password, "Operator")
	u := w.user(name)
	w.failTimes(name, 2)
	if w.sim.IPMI().Login(u, false) || w.user(name).Shut {
		t.Error("a wrong login over IPMI is let in, or counts")
	}
	if !w.sim.IPMI().Login(u, true) {
		t.Error("a right login over IPMI is refused")
	}
	w.failTimes(name, 1)
	if !w.user(name).Shut {
		t.Error("a right login over IPMI clears the failures over Redfish")
	}
	if w.sim.IPMI().Login(u, true) {
		t.Error("a right login of a locked account is let in")
	}
}

// user is the account of the name as IPMI has it, which must exist.
func (w *wrig) user(name string) controller.IPMIUser {
	w.t.Helper()
	u, ok := w.sim.IPMI().User(name)
	if !ok || u.Name != name {
		w.t.Fatalf("IPMI knows no %s", name)
	}
	return u
}

// wantKey fails unless the account's IPMI key is the password's, or where there is to be none, unless it was never set.
func (w *wrig) wantKey(what, name, password string) {
	w.t.Helper()
	got := w.user(name).Key
	if password == "" {
		if !got.IsZero() {
			w.t.Errorf("%s: %s holds an IPMI key", what, name)
		}
		return
	}
	want, err := rmcp.NewKey([]byte(password))
	testkit.Must(w.t, err)
	s, _ := rmcp.LookupSuite(17)
	h := rmcp.Handshake{Suite: s, ConsoleID: 1, SystemID: 2, Role: 4, User: "u"}
	code, err := h.RAKP2Code(want)
	testkit.Must(w.t, err)
	if got.IsZero() || h.VerifyRAKP2(code, got) != nil {
		w.t.Errorf("%s: %s does not hold the IPMI key of its password", what, name)
	}
}

// changed sets the password of the account of the name.
func (w *wrig) changed(name, password string) {
	w.t.Helper()
	w.wantDone("a password change of "+name, w.write("PATCH", w.memberOf(name), `{"Password":`+jsonString(password)+`}`))
}

// snapshotted is d as a snapshot's JSON keeps it, and what is read back of it.
func snapshotted(t *testing.T, d controller.Durable) (string, controller.Durable) {
	t.Helper()
	b, err := d.Encode()
	testkit.Must(t, err)
	out, err := controller.ReadDurable(jsonwalk.New(b), 0, 0, 0)
	testkit.Must(t, err)
	out.Saved = d.Saved
	return string(b), out
}

func TestIPMIKeys(t *testing.T) {
	bare := controller.Account{UserName: "bare", RoleID: "Administrator"}
	null := controller.Account{UserName: "null", Password: "\x00", RoleID: "Administrator"}
	w := ipmiRig(t, bare, null)
	w.wantKey("configured", admin.UserName, admin.Password)
	w.wantKey("configured without a password", bare.UserName, "")
	w.wantKey("configured with one that no login presents", null.UserName, "")
	twenty, twentyOne := strings.Repeat("k", 20), strings.Repeat("k", 21)
	for i, c := range []struct{ password, key string }{{"pw-plain-01", "pw-plain-01"}, {twenty, twenty}, {twentyOne, ""},
		{strings.Repeat("\u00e8", 11), ""}} {
		made, kept := fmt.Sprintf("made-%d", i), fmt.Sprintf("kept-%d", i)
		w.enrolled(made, c.password, "Operator")
		w.wantKey("created", made, c.key)
		w.wantLogsIn("created", made, c.password)
		w.enrolled(kept, "pw-before-01", "Operator")
		w.changed(kept, c.password)
		w.wantKey("changed", kept, c.key)
		w.wantLogsIn("changed", kept, c.password)
		w.wantDone("a delete", w.write("DELETE", w.memberOf(kept), ""))
	}
	w.sim.Reset()
	w.after(bootPause)
	w.wantKey("after a reset", "made-0", "pw-plain-01")
	w.changed(admin2.UserName, "pw-c-changed")
	w.sim.FactoryDefault()
	w.after(bootPause)
	w.wantKey("after a factory default", admin2.UserName, admin2.Password)
	if _, ok := w.sim.IPMI().User("nobody-here"); ok {
		t.Error("IPMI knows a user that no account names")
	}

	off := acctRig(t, families[0], acctTree(acctMap, acctRoles, roomy))
	off.enrolled("made", "pw-plain-01", "Operator")
	for _, name := range []string{admin.UserName, "made"} {
		off.wantKey("a controller that serves no IPMI", name, "")
	}
	if text, _ := snapshotted(t, off.sim.Save()); strings.Contains(strings.ToLower(text), "ipmi") {
		t.Errorf("the state of a controller that serves no IPMI tells of it: %s", text)
	}
}

func TestIPMIUserIDs(t *testing.T) {
	w := ipmiRig(t)
	ids := func() map[string]uint8 {
		out := map[string]uint8{}
		for _, c := range w.sim.Save().Accounts {
			out[c.UserName] = w.user(c.UserName).ID
		}
		return out
	}
	for i, a := range configured {
		if got := w.user(a.UserName).ID; int(got) != i+2 {
			t.Errorf("the configured account %d has user id %d, want %d", i, got, i+2)
		}
	}
	free := uint8(len(configured) + 2)
	w.enrolled("first", "pw-first-01", "Operator")
	second := w.enrolled("second", "pw-second-01", "Operator")
	w.enrolled("third", "pw-third-01", "Operator")
	w.wantDone("a delete", w.write("DELETE", second, ""))
	want := ids()
	if want["first"] != free || want["third"] != free+2 {
		t.Errorf("the created accounts have user ids %v, want the lowest free from %d, kept as another goes", want, free)
	}
	saved := w.sim.Save()
	_, read := snapshotted(t, saved)
	for what, d := range map[string]controller.Durable{"state handed on": saved, "a snapshot": read} {
		w = ipmiRig(t)
		testkit.Must(t, w.sim.Restore(d))
		for name, id := range want {
			if got := w.user(name).ID; got != id {
				t.Errorf("%s: %s has user id %d, want its %d", what, name, got, id)
			}
		}
		w.enrolled("fourth", "pw-fourth-01", "Operator")
		if got := w.user("fourth").ID; got != free+1 {
			t.Errorf("%s: the next account has user id %d, want %d, which the deleted one left", what, got, free+1)
		}
	}
	// However many come and go, no id passes what IPMI can name.
	for range 70 {
		w.wantDone("a delete", w.write("DELETE", w.enrolled("passing", "pw-passing-1", "Operator"), ""))
	}
	w.enrolled("last", "pw-last-0123", "Operator")
	if got := w.user("last").ID; got != free+3 {
		t.Errorf("after many accounts that came and went the next has user id %d, want %d", got, free+3)
	}
	for len(w.sim.Save().Accounts) < controller.MaxAccounts {
		w.enrolled(fmt.Sprintf("full-%d", len(w.sim.Save().Accounts)), "pw-full-0123", "Operator")
	}
	_, full := snapshotted(t, w.sim.Save())
	testkit.Must(t, ipmiRig(t).sim.Restore(full))
	for what, change := range map[string]func(cs []controller.SavedAccount){
		"the null user's":               func(cs []controller.SavedAccount) { cs[len(cs)-1].User = 1 },
		"one past any that is given":    func(cs []controller.SavedAccount) { cs[len(cs)-1].User = controller.MaxAccounts + 2 },
		"another created account's":     func(cs []controller.SavedAccount) { cs[len(cs)-1].User = cs[len(cs)-2].User },
		"a configured account's":        func(cs []controller.SavedAccount) { cs[len(cs)-1].User = 2 },
		"a configured account's, moved": func(cs []controller.SavedAccount) { cs[0].User = 17 },
	} {
		d := saved
		d.Accounts = slices.Clone(saved.Accounts)
		change(d.Accounts)
		wantDurable(t, w.sim.Restore(d), "an account of user id %s", what)
	}
}

func TestIPMIKeysDurable(t *testing.T) {
	const made, short, wide = "pw-made-0123", "pw-changed-01", "pw-far-too-long-for-a-key"
	w := ipmiRig(t)
	at := w.enrolled("made", made, "Operator")
	w.enrolled("wide", wide, "Operator")
	w.changed(admin2.UserName, short)
	saved := w.sim.Save()
	text, read := snapshotted(t, saved)
	secrets := []string{made, short, wide, admin.Password, admin2.Password}

	t.Run("neither a password nor a key is in a snapshot, or prints", func(t *testing.T) {
		u := w.user("made")
		printed := func(v any) string { return fmt.Sprintf("%v %+v %#v %d %x", v, v, v, v, v) }
		for what, s := range map[string]string{"the snapshot": text, "the saved state": printed(saved), "a user": printed(u),
			"a user behind a pointer": printed(&u), "the controller's log": printed(w.sim.Log())} {
			for i, secret := range secrets {
				decimal := strings.Trim(fmt.Sprintf("%d", []byte(secret)), "[]")
				hexes := strings.Trim(strings.TrimPrefix(fmt.Sprintf("%#v", []byte(secret)), "[]byte"), "{}")
				for _, form := range append(digestForms([]byte(secret)), decimal, hexes) {
					if strings.Contains(s, form) {
						t.Errorf("%s holds password %d of those set, in a form of %d bytes", what, i, len(form))
					}
				}
			}
		}
	})
	t.Run("a snapshot marks the accounts that had a key", func(t *testing.T) {
		var form struct {
			Accounts []struct {
				UserName string
				IPMI     struct{ HadKey bool }
			}
		}
		testkit.Must(t, json.Unmarshal([]byte(text), &form))
		for _, a := range form.Accounts {
			if a.IPMI.HadKey != (a.UserName != "wide") {
				t.Errorf("%s is marked %v", a.UserName, a.IPMI.HadKey)
			}
		}
	})
	t.Run("state handed on in process carries the keys", func(t *testing.T) {
		next := ipmiRig(t)
		testkit.Must(t, next.sim.Restore(saved))
		next.wantKey("handed on", "made", made)
		next.wantKey("handed on, changed", admin2.UserName, short)
		next.wantLost()
	})
	t.Run("a snapshot gives back only the keys the accounts file holds", func(t *testing.T) {
		next := ipmiRig(t)
		testkit.Must(t, next.sim.Restore(read))
		next.wantKey("as configured", admin.UserName, admin.Password)
		for name, password := range map[string]string{"made": made, "wide": wide, admin2.UserName: short} {
			next.wantKey("from a snapshot", name, "")
			next.wantLogsIn("from a snapshot", name, password)
		}
		lost := []string{next.memberOf(admin2.UserName), at}
		next.wantLost(lost...)
		// The loss is the account's until it has a password set, so a second snapshot tells of it too.
		_, again := snapshotted(t, next.sim.Save())
		next = ipmiRig(t)
		testkit.Must(t, next.sim.Restore(again))
		next.wantLost(lost...)
		next.changed("made", "pw-again-01")
		next.wantKey("set again", "made", "pw-again-01")
		next.wantLost(lost[0])
		next.sim.FactoryDefault()
		next.after(bootPause)
		next.wantKey("after a factory default", admin2.UserName, admin2.Password)
		next.wantLost()
	})
	t.Run("a mark alone is no key", func(t *testing.T) {
		d := read
		d.Accounts = slices.Clone(read.Accounts)
		for i := range d.Accounts {
			d.Accounts[i].HadKey = true
		}
		next := ipmiRig(t)
		testkit.Must(t, next.sim.Restore(d))
		next.wantKey("marked", "made", "")
		next.wantKey("marked", "wide", "")
	})
	t.Run("an account of a controller that served no IPMI gets a user id, and its missing key is told of", func(t *testing.T) {
		off := acctRig(t, families[0], acctTree(acctMap, acctRoles, roomy))
		testkit.Must(t, off.sim.Restore(saved))
		off.wantKey("where no IPMI is served", "made", "")
		off.wantLost()
		_, d := snapshotted(t, off.sim.Save())
		next := ipmiRig(t)
		testkit.Must(t, next.sim.Restore(d))
		next.wantKey("as configured", admin.UserName, admin.Password)
		next.wantKey("made where no IPMI is served", "made", "")
		if a, b := next.user("made").ID, next.user("wide").ID; int(a) != len(configured)+2 || b != a+1 {
			t.Errorf("the accounts have user ids %d and %d, want the first two free", a, b)
		}
		next.wantLost(next.memberOf(admin2.UserName), at, next.memberOf("wide"))
		next.sim.Continue(off.sim)
		next.wantKey("as configured, gone on from a controller that held none", admin.UserName, admin.Password)
	})
	t.Run("a controller that goes on from another takes its keys where the account is the same", func(t *testing.T) {
		next := ipmiRig(t)
		testkit.Must(t, next.sim.Restore(read))
		next.changed(admin2.UserName, "pw-other-012")
		next.sim.Continue(w.sim)
		next.wantKey("gone on", "made", made)
		next.wantKey("whose password is another now", admin2.UserName, "pw-other-012")
		next.wantLost()
		off := acctRig(t, families[0], acctTree(acctMap, acctRoles, roomy))
		testkit.Must(t, off.sim.Restore(read))
		off.sim.Continue(w.sim)
		off.wantKey("gone on where no IPMI is served", "made", "")
	})
	t.Run("a snapshot whose IPMI part is malformed is refused", func(t *testing.T) {
		const good = `"ipmi":{"user":2,"hadKey":true}`
		if !strings.Contains(text, good) {
			t.Fatal("the snapshot holds no such part")
		}
		for _, bad := range []string{`"ipmi":{"user":258,"hadKey":true}`, `"ipmi":{"user":-1,"hadKey":true}`,
			`"ipmi":{"user":0,"hadKey":true}`, `"ipmi":{"user":1,"hadKey":true}`,
			`"ipmi":{"user":18,"hadKey":true}`, `"ipmi":{"hadKey":true}`, `"ipmi":{"user":2}`, `"ipmi":null`,
			`"ipmi":{"user":2,"hadKey":true,"key":"` + hex.EncodeToString([]byte("k")) + `"}`} {
			if _, err := controller.ReadDurable(jsonwalk.New([]byte(strings.Replace(text, good, bad, 1))), 0, 0, 0); err == nil {
				t.Errorf("%s is read", bad)
			}
		}
	})
}

// refused are the paths of the accounts listed as without IPMI for a reason that has the word in it.
func (w *wrig) refused(word string) (out []string) {
	for _, r := range w.sim.IPMIRefusals() {
		if strings.Contains(r.Why, word) {
			out = append(out, r.Where)
		}
	}
	return out
}

// wantLost checks the paths of the accounts whose IPMI keys were lost.
func (w *wrig) wantLost(want ...string) {
	w.t.Helper()
	if got := w.refused("restore"); !slices.Equal(got, want) {
		w.t.Errorf("the accounts that lost their IPMI keys are %q, want %q", got, want)
	}
}

// An account that Redfish takes and IPMI cannot is listed once, with the reason, until it has a password that IPMI takes.
func TestIPMIRefusals(t *testing.T) {
	const fits, over = "pw-plain-01", "pw-far-too-long-for-a-key"
	sixteen := strings.Repeat("n", 16)
	w := ipmiRig(t, controller.Account{UserName: "wide-file", Password: over, RoleID: "Administrator"},
		controller.Account{UserName: "bare", RoleID: "Administrator"},
		controller.Account{UserName: sixteen + "-file", Password: fits, RoleID: "Administrator"})
	w.enrolled("wide", over, "Operator")
	w.enrolled(sixteen, fits, "Operator")
	w.enrolled(sixteen+"n", fits, "Operator")
	w.enrolled("both-"+sixteen, over, "Operator")
	want := func(what string, w *wrig, word string, names ...string) {
		t.Helper()
		var paths []string
		for _, n := range names {
			paths = append(paths, w.memberOf(n))
		}
		if got := w.refused(word); !slices.Equal(got, paths) {
			t.Errorf("%s: listed for the %s are %q, want %q", what, word, got, paths)
		}
	}
	names := []string{sixteen + "-file", sixteen + "n", "both-" + sixteen}
	want("made", w, "user name", names...)
	want("made", w, "password of 1 to 20 bytes", "wide-file", "bare", "wide")
	if got := len(w.sim.IPMIRefusals()); got != 6 {
		t.Errorf("%d accounts are listed, want 6", got)
	}
	_, read := snapshotted(t, w.sim.Save())
	next := ipmiRig(t, controller.Account{UserName: "wide-file", Password: over, RoleID: "Administrator"},
		controller.Account{UserName: "bare", RoleID: "Administrator"},
		controller.Account{UserName: sixteen + "-file", Password: fits, RoleID: "Administrator"})
	testkit.Must(t, next.sim.Restore(read))
	want("restored", next, "user name", names...)
	want("restored", next, "password of 1 to 20 bytes", "wide-file", "bare", "wide")
	want("restored", next, "restore", sixteen)
	w.changed("wide", fits)
	want("set to one that fits", w, "password of 1 to 20 bytes", "wide-file", "bare")

	off := acctRig(t, families[0], acctTree(acctMap, acctRoles, roomy))
	off.enrolled("wide", over, "Operator")
	if got := off.sim.IPMIRefusals(); len(got) != 0 {
		t.Errorf("a controller that serves no IPMI lists %q", got)
	}
}

// One account has one lockout, whichever surface a login comes by.
func TestIPMILockout(t *testing.T) {
	const name, password = "lock-a", "pw-lock-01"
	lock := roomy.seconds("AccountLockoutDuration")
	locking := func(t *testing.T) (*wrig, func(right bool)) {
		w := ipmiRig(t)
		w.enrolled(name, password, "Operator")
		return w, func(right bool) { w.sim.IPMI().Login(w.user(name), right) }
	}
	t.Run("failures of both surfaces make one count, whose lock shuts both until it ends", func(t *testing.T) {
		w, ipmiLogin := locking(t)
		w.failTimes(name, 1)
		ipmiLogin(false)
		if w.user(name).Shut {
			t.Error("two failures of three lock the account")
		}
		w.failTimes(name, 1)
		if !w.user(name).Shut {
			t.Error("the third failure leaves the account open to IPMI")
		}
		w.wantShutOut("locked", name, password)
		ipmiLogin(true) // of a login looked up before the lock, as below
		w.after(lock - time.Nanosecond)
		if !w.user(name).Shut {
			t.Error("the lock ends early")
		}
		w.after(time.Nanosecond)
		if w.user(name).Shut {
			t.Error("the lock does not end")
		}
		w.wantLogsIn("unlocked", name, password)
		for range 3 {
			ipmiLogin(false)
		}
		w.wantShutOut("locked by IPMI alone", name, password)
	})
	t.Run("a right login clears the failures of both", func(t *testing.T) {
		w, ipmiLogin := locking(t)
		w.failTimes(name, 1)
		ipmiLogin(false)
		ipmiLogin(true)
		w.failTimes(name, 2)
		w.wantLogsIn("two failures after a right IPMI login", name, password)
		ipmiLogin(false)
		ipmiLogin(false)
		if w.user(name).Shut {
			t.Error("two failures after a right Redfish login lock the account")
		}
	})
	t.Run("a login is judged as it lands, and only of the account and password it was looked up with", func(t *testing.T) {
		w, _ := locking(t)
		before := w.user(name)
		w.failTimes(name, 3)
		if w.sim.IPMI().Login(before, true) || !w.user(name).Shut {
			t.Error("a right login looked up before the lock opens it, or is let in")
		}
		w.after(lock)
		before = w.user(name)
		w.changed(name, "pw-lock-02")
		w.failTimes(name, 2)
		if w.sim.IPMI().Login(before, true) {
			t.Error("a login with the password before is let in")
		}
		if u := w.user(name); !w.sim.IPMI().Login(u, true) || w.sim.IPMI().Login(u, false) {
			t.Error("a right login of an open account is refused, or a wrong one let in")
		}
		w.failTimes(name, 2)
		w.sim.IPMI().Login(before, true)
		w.failTimes(name, 1)
		w.wantShutOut("a third failure after a right login with the password before", name, "pw-lock-02")

		w.after(lock)
		before = w.user(name)
		w.changed(name, password)
		w.changed(name, "pw-lock-02")
		if w.sim.IPMI().Login(before, true) {
			t.Error("a login is let in whose account had another password since it was looked up")
		}
		before = w.user(name)
		w.wantDone("a delete", w.write("DELETE", w.memberOf(name), ""))
		if w.sim.IPMI().Login(before, true) {
			t.Error("a login of an account that is gone is let in")
		}
		w.enrolled(name, password, "Operator")
		w.failTimes(name, 2)
		w.sim.IPMI().Login(before, false)
		w.wantLogsIn("two failures, and one of the account that had the name", name, password)
		if w.sim.IPMI().Login(controller.IPMIUser{}, true) {
			t.Error("a login of no account is let in")
		}
		none, _ := sim(held{}, direct)
		if none.IPMI().Login(before, true) || len(none.IPMIRefusals()) != 0 {
			t.Error("a controller that holds no accounts lets a login in, or lists one")
		}

		before = w.user(name)
		d := w.sim.Save()
		d.Accounts[len(d.Accounts)-1].UserName = "lock-b"
		testkit.Must(t, w.sim.Restore(d))
		w.sim.IPMI().Login(before, false)
		w.failTimes("lock-b", 2)
		w.wantLogsIn("two failures, and one of the name a restore took the account from", "lock-b", password)
	})
	t.Run("a disabled account is shut to IPMI too", func(t *testing.T) {
		w, _ := locking(t)
		w.write("POST", acctsPath, `{"UserName":"idle","Password":"pw-idle-01","RoleId":"Operator","Enabled":false}`)
		if !w.user("idle").Shut || w.user(name).Shut {
			t.Error("a disabled account is open, or an enabled one shut")
		}
		if w.sim.IPMI().Login(w.user("idle"), true) {
			t.Error("a right login of a disabled account is let in")
		}
	})
}

// IPMI asks and reports while Redfish clients log in and write the same accounts, and the operator saves them. An account
// is seen with the key of its own password or not at all.
func TestIPMIConcurrent(t *testing.T) {
	w := ipmiRig(t)
	at := w.enrolled("busy", "pw-busy-0", "Operator")
	const turns = 200
	s, _ := rmcp.LookupSuite(17)
	h := rmcp.Handshake{Suite: s, ConsoleID: 1, SystemID: 2, Role: 4, User: "busy"}
	codes := map[string]bool{}
	var changes []*controller.Request
	for i := range 4 {
		password := fmt.Sprintf("pw-busy-%d", i)
		key, err := rmcp.NewKey([]byte(password))
		testkit.Must(t, err)
		code, err := h.RAKP2Code(key)
		testkit.Must(t, err)
		codes[string(code)] = true
		body := `{"Password":"` + password + `"}`
		changes = append(changes, &controller.Request{Method: "PATCH", Path: at,
			Header: []wire.Header{basicFor(admin)}, Body: []byte(body), Write: handed(t, body)})
	}
	var wg sync.WaitGroup
	for _, act := range []func(i int){
		func(i int) {
			u, ok := w.sim.IPMI().User("busy")
			code, err := h.RAKP2Code(u.Key)
			if !ok || err != nil || u.Key.IsZero() || !codes[string(code)] {
				t.Errorf("turn %d finds no account with a key of one of its passwords", i)
			}
			w.sim.IPMI().Login(u, i%2 == 0)
		},
		func(i int) { w.sim.Do(t.Context(), changes[i%len(changes)]) },
		func(int) {
			w.sim.Do(t.Context(), &controller.Request{Method: "GET", Path: systemsPath, Header: []wire.Header{basicFor(admin)}})
		},
		func(int) { w.sim.Save() },
		func(int) { w.sim.IPMIRefusals() },
	} {
		wg.Go(func() {
			for i := range turns {
				act(i)
			}
		})
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(failsafe):
		t.Fatal("the two surfaces are still waiting on each other")
	}
}

// A session opened over IPMI goes on as long as its account is the one that opened it, at the level of the role that the
// account has now.
func TestIPMIStanding(t *testing.T) {
	const name, password = "oper-a", "pw-standing-1"
	asked := func(w *wrig, what string, u controller.IPMIUser, want string) {
		w.t.Helper()
		if level := w.sim.IPMI().Standing(u); level != levelsA[want] {
			w.t.Errorf("%s: the session stands at level %d, want %q's", what, level, want)
		}
	}
	opened := func(t *testing.T) (*wrig, controller.IPMIUser) {
		w := ipmiRig(t)
		w.enrolled(name, password, "Operator")
		u := w.user(name)
		asked(w, "as it opens", u, "Operator")
		return w, u
	}
	t.Run("a lock, and the same password set again, end none", func(t *testing.T) {
		w, u := opened(t)
		w.failTimes(name, 3)
		asked(w, "locked", u, "Operator")
		w.changed(name, password)
		asked(w, "of the password it had", u, "Operator")
	})
	t.Run("another password ends it, and the one it had does not bring it back", func(t *testing.T) {
		w, u := opened(t)
		w.changed(name, password+"b")
		asked(w, "of another password", u, "")
		asked(w, "of another password, looked up again", w.user(name), "Operator")
		w.changed(name, password)
		asked(w, "of the password it had, set again", u, "")
	})
	t.Run("a deleted account ends it, and one of its name and id does not stand for it", func(t *testing.T) {
		w, u := opened(t)
		w.wantDone("the delete", w.write("DELETE", w.memberOf(name), ""))
		asked(w, "deleted", u, "")
		w.enrolled(name, password, "Operator")
		if again := w.user(name); again.ID != u.ID {
			t.Fatalf("the account made again has the user id %d, want %d", again.ID, u.ID)
		}
		asked(w, "made again", u, "")
	})
	t.Run("a disabled account ends it, and another role sets its level", func(t *testing.T) {
		for _, c := range []struct {
			what, want string
			change     func(*controller.SavedAccount)
		}{
			{"disabled", "", func(a *controller.SavedAccount) { a.Enabled = false }},
			{"of a lower role", "ReadOnly", func(a *controller.SavedAccount) { a.RoleID = "ReadOnly" }},
		} {
			w, u := opened(t)
			d := w.sim.Save()
			i := slices.IndexFunc(d.Accounts, func(a controller.SavedAccount) bool { return a.UserName == name })
			c.change(&d.Accounts[i])
			testkit.Must(t, w.sim.Restore(d))
			asked(w, c.what, u, c.want)
		}
	})
	t.Run("a restore that disables the account or gives it another password, undone by a second, does not bring it back",
		func(t *testing.T) {
			for what, change := range map[string]func(*controller.SavedAccount){
				"disabled": func(a *controller.SavedAccount) { a.Enabled = false },
				"of another password": func(a *controller.SavedAccount) {
					a.Digest = slices.Clone(a.Digest)
					a.Digest[0]++
				},
			} {
				w, u := opened(t)
				was, between := w.sim.Save(), w.sim.Save()
				testkit.Must(t, w.sim.Restore(was))
				asked(w, "restored as it was", u, "Operator")
				i := slices.IndexFunc(between.Accounts, func(a controller.SavedAccount) bool { return a.UserName == name })
				change(&between.Accounts[i])
				testkit.Must(t, w.sim.Restore(between))
				testkit.Must(t, w.sim.Restore(was))
				asked(w, what+" and then as it was", u, "")
			}
		})
	t.Run("no account at all has none", func(t *testing.T) { asked(ipmiRig(t), "nobody", controller.IPMIUser{}, "") })
}

func TestIPMILogged(t *testing.T) {
	const bound = 4096
	q := controller.IPMILogEntry{IPMIRequest: controller.IPMIRequest{Channel: 1, Session: 7, Privilege: 3, NetFn: 6, Command: 1,
		Code: new(uint8(0xc1))}}
	// asked has the rig answer n requests over IPMI that come now, the first of length from.
	asked := func(w *wrig, n, from int) {
		for i := range n {
			q := q
			q.At, q.Length = w.clk.Now(), from+i
			w.sim.IPMI().LogRequest(q, w.sim.Arrival())
		}
	}
	// order is the requests of both surfaces, as they came.
	order := func(w *wrig) (out string) {
		for _, e := range w.sim.Requests() {
			if (e.IPMI == nil) == (e.Path == "") {
				t.Fatalf("an entry of both surfaces or of neither: %+v", e)
			}
			if e.IPMI != nil {
				out += "i"
			} else {
				out += "r"
			}
		}
		return out
	}
	wants := func(what string, w *wrig, redfish, gone, ipmi, ipmiGone int) {
		t.Helper()
		if a, b := len(w.sim.Log()), len(w.sim.IPMI().Log()); a != redfish || b != ipmi || len(w.sim.Requests()) != a+b {
			t.Errorf("%s: the logs hold %d and %d and together %d, want %d and %d", what, a, b, len(w.sim.Requests()),
				redfish, ipmi)
		}
		if a, b := w.sim.Dropped(), w.sim.IPMI().Dropped(); a != gone || b != ipmiGone {
			t.Errorf("%s: the logs gave way %d and %d, want %d and %d", what, a, b, gone, ipmiGone)
		}
	}
	t.Run("a request is logged as it was, with the times it came and was answered at", func(t *testing.T) {
		w := ipmiRig(t)
		q := q
		q.At, q.Length = w.clk.Now(), 2
		came := w.sim.Arrival()
		w.after(time.Second)
		w.sim.IPMI().LogRequest(q, came)
		q.Done = w.clk.Now()
		if got := w.sim.IPMI().Log(); !slices.Equal(got, []controller.IPMILogEntry{q}) {
			t.Errorf("the log holds %+v, want %+v", got, q)
		}
	})
	t.Run("a flood over one surface leaves the log of the other whole", func(t *testing.T) {
		w := ipmiRig(t)
		w.read("/redfish/v1")
		asked(w, bound, 0)
		w.read("/redfish/v1")
		wants("at the bound", w, 2, 0, bound, 0)
		asked(w, 1, bound)
		wants("one over it", w, 2, 0, bound, 1)
		if got := w.sim.IPMI().Log(); len(got) != bound || got[0].Length != 1 || got[bound-1].Length != bound {
			t.Errorf("the log holds %d entries, want the newest %d", len(got), bound)
		}
		for range bound {
			w.read("/redfish/v1")
		}
		wants("flooded over Redfish", w, bound, 2, bound, 1)
	})
	t.Run("the requests of both come in order as the clock stands still, and so after a move of the node", func(t *testing.T) {
		w, next := ipmiRig(t), ipmiRig(t)
		ask := func(w *wrig) {
			w.read("/redfish/v1")
			asked(w, 1, 0)
			w.read("/redfish/v1")
			asked(w, 2, 0)
		}
		ask(w)
		next.sim.Continue(w.sim)
		ask(next)
		if got := order(next); got != "ririiririi" {
			t.Errorf("the requests come as %s, want ririiririi", got)
		}
	})
}

// withAccount is tree with an account captured, whose head has tag unless that is "" and whose body holds more.
func withAccount(tree captured, tag, more string) captured {
	at := acctsPath + "/1"
	res := allowing("GET, PATCH", `{"@odata.id":"`+at+`","Id":"1","UserName":"captured"`+more+`}`)
	if tag != "" {
		res.Header = append(res.Header, wire.Header{Name: "ETag", Value: tag})
	}
	tree[at] = res
	coll := tree[acctsPath]
	coll.Body = []byte(strings.Replace(string(coll.Body), `"Members":[]`, `"Members":[{"@odata.id":"`+at+`"}]`, 1))
	tree[acctsPath] = coll
	return tree
}

// typesOf is the AccountTypes that the account at path reads.
func (w *wrig) typesOf(path string) string {
	w.t.Helper()
	got, _ := valueAt(w.t, w.read(path), "/AccountTypes")
	return got
}

// An account tells of IPMI where the controller serves that from the accounts and the account may use it: its name and its
// password fit, its role has a level, and messaging is on. Whether it is enabled is told apart.
func TestAccountTypes(t *testing.T) {
	const password, redfish, both = "pw-types-0123", `["Redfish"]`, `["Redfish","IPMI"]`
	w := ipmiRig(t)
	at := w.enrolled("made", password, "Operator")
	for _, c := range []struct {
		what string
		set  func() error
		want string
	}{
		{"made", func() error { return nil }, both},
		{"messaging off", func() error { return w.table().SetAccess(freeID, new(uint8(0)), proto.PrivilegeOperator) }, redfish},
		{"messaging on", func() error {
			return w.table().SetAccess(freeID, new(uint8(ipmitable.AccessMessaging)), proto.PrivilegeOperator)
		}, both},
		{"disabled", func() error { return w.table().Enable(freeID, false) }, both},
		{"a password past IPMI's", func() error { w.changed("made", "pw-far-too-long-for-a-key"); return nil }, redfish},
		{"one that fits", func() error { return w.table().SetPassword(freeID, password, false) }, both},
	} {
		testkit.Must(t, c.set())
		if got := w.typesOf(at); got != c.want {
			t.Errorf("%s: the account is of %s, want %s", c.what, got, c.want)
		}
	}
	for what, who := range map[string][3]string{"a role with no level": {"no-level", password, "Auditor"},
		"a name past IPMI's": {"a-name-of-17-byte", password, "Operator"}} {
		if got := w.typesOf(w.enrolled(who[0], who[1], who[2])); got != redfish {
			t.Errorf("%s: the account is of %s, want %s", what, got, redfish)
		}
	}
	split := splitRig(t)
	if got := split.typesOf(split.memberOf(viewer.UserName)); got != redfish {
		t.Errorf("where IPMI has users of its own the account is of %s, want %s", got, redfish)
	}
	none := acctRig(t, families[0], acctTree(acctMap, acctRoles, policyA))
	if got := none.typesOf(none.memberOf(viewer.UserName)); got != redfish {
		t.Errorf("where no IPMI is served the account is of %s, want %s", got, redfish)
	}
}

// The AccountTypes captured of an account stand, whatever it may use.
func TestAccountTypesCaptured(t *testing.T) {
	for _, c := range []struct{ captured, want string }{
		{`,"AccountTypes":["Redfish"]`, `["Redfish"]`},
		{`,"AccountTypes":["WebUI","Redfish"]`, `["WebUI","Redfish"]`},
		{`,"AccountTypes":"Redfish"`, `["Redfish","IPMI"]`},
		{`,"AccountTypes":null`, `["Redfish","IPMI"]`},
		{"", `["Redfish","IPMI"]`},
	} {
		ss := sessionsFrom([]byte("seed-ipmi"), configured, families[0].rules)
		w := writeRigOn(t, families[0], withAccount(acctTree(acctMap, acctRoles, roomy), "", c.captured),
			controller.WithSessions(ss), controller.WithIPMI(controller.IPMISettings{Levels: levelsA, Channel: channelA}))
		if got := w.typesOf(acctsPath + "/1"); got != c.want {
			t.Errorf("captured with %q the account is of %s, want %s", c.captured, got, c.want)
		}
		if got := w.typesOf(acctsPath + "/2"); got != `["Redfish","IPMI"]` {
			t.Errorf("beside one captured with %q another account is of %s, want both", c.captured, got)
		}
	}
}

// What is changed of an account over IPMI, and shows over Redfish, gives it another tag.
func TestAccountTagOverIPMI(t *testing.T) {
	w := ipmiRig(t)
	at := w.enrolled("made", "pw-tagged-01", "Operator")
	tag := func() string { return valueOf(w.read(at), "ETag") }
	last := tag()
	if last == "" || tag() != last {
		t.Fatalf("the account is tagged %q, then %q, want one tag", last, tag())
	}
	tb := w.table()
	for _, c := range []struct {
		what string
		set  func() error
	}{
		{"messaging off", func() error { return tb.SetAccess(freeID, new(uint8(0)), proto.PrivilegeOperator) }},
		{"another level", func() error { return tb.SetAccess(freeID, nil, proto.PrivilegeUser) }},
		{"disabled", func() error { return tb.Enable(freeID, false) }},
		{"renamed", func() error { return tb.SetName(freeID, "again") }},
	} {
		testkit.Must(t, c.set())
		if got := tag(); got == last || got == "" {
			t.Errorf("%s: the tag is %q as before, or none", c.what, got)
		} else {
			last = got
		}
	}
}
