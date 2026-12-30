// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine/null"
)

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// digestForms are the ways a digest could be shown: its bytes, in hex either case, and in base64 either alphabet.
func digestForms(d []byte) []string {
	return []string{string(d), hex.EncodeToString(d), strings.ToUpper(hex.EncodeToString(d)),
		base64.StdEncoding.EncodeToString(d), base64.RawStdEncoding.EncodeToString(d),
		base64.URLEncoding.EncodeToString(d), base64.RawURLEncoding.EncodeToString(d)}
}

// wantNoDigest fails if text holds any saved account's digest in any form.
func (w *wrig) wantNoDigest(what string, text []byte) {
	w.t.Helper()
	for _, c := range w.sim.Save().Accounts {
		for _, form := range digestForms(c.Digest) {
			if len(c.Digest) > 0 && strings.Contains(string(text), form) {
				w.t.Errorf("%s: %s holds %s's digest", w.f.name, what, c.UserName)
			}
		}
	}
}

func TestAccountDigests(t *testing.T) {
	t.Run("a digest is the password's SHA-256", func(t *testing.T) {
		w := acctRig(t, families[0], acctTree(acctMap, acctRoles, policyA))
		w.enrolled("kat-a", "pw-kat-0123", "ReadOnly")
		const want = "384c6269a08682df8f5c68acf3b5d332b19bff44b5446735e91c419d2d7397db"
		for _, c := range w.sim.Save().Accounts {
			if c.UserName == "kat-a" && hex.EncodeToString(c.Digest) != want {
				t.Errorf("the digest of a known password is %x, want %s", c.Digest, want)
			}
		}
	})
	t.Run("no answer, log entry or unmodelled write holds a digest", func(t *testing.T) {
		forAccounts(t, func(f family, w *wrig, p policy) {
			var seen []controller.Answer
			do := func(a controller.Answer) { seen = append(seen, a) }
			made := w.enrol(admin, "dig-a", "pw-dig-0123", "Operator")
			do(made)
			loc := valueOf(made, "Location")
			do(w.enrol(admin, "dig-a", "pw-dig-0123", "Operator"))
			do(w.enrol(admin, "dig-b", "short", "Operator"))
			do(w.write("PATCH", loc, `{"Password":"pw-dig-4567"}`))
			do(w.write("PATCH", loc, `{"Locked":false}`))
			do(w.write("PATCH", loc, `{"Password":"x"}`))
			do(w.do("GET", loc, "", basicFor(admin)))
			do(w.do("GET", acctsPath, "", basicFor(admin)))
			do(w.do("GET", accountService, "", basicFor(admin)))
			do(w.sessionFor("dig-a", "pw-dig-4567"))
			do(w.sessionFor("dig-a", "wrong-pw-0"))
			do(w.basicGet("dig-a", "wrong-pw-0"))
			for n, a := range seen {
				var head strings.Builder
				for _, h := range a.Header {
					head.WriteString(h.Name + ": " + h.Value + "\n")
				}
				w.wantNoDigest(fmt.Sprintf("answer %d", n), append([]byte(head.String()), a.Body...))
			}
			if !slices.ContainsFunc(w.sim.Save().Accounts, func(c controller.SavedAccount) bool {
				return c.UserName == "dig-a" && len(c.Digest) > 0
			}) {
				t.Fatalf("%s: the save holds no digest of the created account to look for", f.name)
			}
			w.wantNoDigest("the request log", []byte(fmt.Sprintf("%+v", w.sim.Log())))
			w.wantNoDigest("the unmodelled list", []byte(fmt.Sprintf("%+v", w.sim.Unmodelled())))
		})
	})
	t.Run("a save and a restore hand over copies of the digests", func(t *testing.T) {
		w := acctRig(t, families[0], acctTree(acctMap, acctRoles, policyA))
		w.enrolled("alias-a", "pw-alias-01", "ReadOnly")
		saved := w.sim.Save()
		for i := range saved.Accounts {
			for j := range saved.Accounts[i].Digest {
				saved.Accounts[i].Digest[j] ^= 0xff
			}
		}
		w.wantLogsIn("an account after its saved digest was changed", "alias-a", "pw-alias-01")
		d := w.sim.Save()
		other := acctRig(t, families[0], acctTree(acctMap, acctRoles, policyA))
		testkit.Must(t, other.sim.Restore(d))
		for i := range d.Accounts {
			for j := range d.Accounts[i].Digest {
				d.Accounts[i].Digest[j] ^= 0xff
			}
		}
		other.wantLogsIn("a restored account after the restored digest was changed", "alias-a", "pw-alias-01")
	})
}

func TestAccountsDurable(t *testing.T) {
	t.Run("created accounts are saved, never their passwords, and restored logging in", func(t *testing.T) {
		forAccounts(t, func(f family, w *wrig, p policy) {
			loc := w.enrolled("kept-a", "pw-kept-01", "Operator")
			w.enrolled("kept-b", "pw-kept-02", "ReadOnly")
			saved := w.sim.Save()
			if made, conf := madeOf(saved), len(saved.Accounts)-len(madeOf(saved)); len(made) != 2 || conf != len(configured) {
				t.Fatalf("%s: the save holds %+v, want the two created accounts and every configured one", f.name,
					saved.Accounts)
			}
			for _, c := range saved.Accounts {
				if len(c.Digest) == 0 || strings.Contains(string(c.Digest), "pw-kept") {
					t.Errorf("%s: %s is saved with digest %x", f.name, c.UserName, c.Digest)
				}
			}
			if b, _ := json.Marshal(saved); strings.Contains(string(b), "pw-kept") ||
				strings.Contains(fmt.Sprintf("%#v", saved), "pw-kept") {
				t.Errorf("%s: the save holds a password", f.name)
			}
			other := acctRig(t, f, acctTree(acctMap, acctRoles, p))
			if err := other.sim.Restore(saved); err != nil {
				t.Fatalf("%s: restore of a save = %v", f.name, err)
			}
			other.wantLogsIn("a restored Operator", "kept-a", "pw-kept-01")
			other.wantLogsIn("a restored ReadOnly account", "kept-b", "pw-kept-02")
			if v := other.member(loc); v.UserName != "kept-a" || v.RoleID != "Operator" {
				t.Errorf("%s: the restored member at %s reads %+v", f.name, loc, v)
			}
			other.wantForbidden("the restored ReadOnly account's write", other.write("PATCH", typedSystem,
				`{"AssetTag":"x"}`, basicRaw("kept-b:pw-kept-02")))
			other.wantLogsIn("a configured account beside restored ones", admin2.UserName, admin2.Password)
			if again := other.enrolled("kept-c", "pw-kept-03", "ReadOnly"); again == loc {
				t.Errorf("%s: a create after the restore took a restored member's path", f.name)
			}
		})
	})
	t.Run("a lock is saved and restored with its end", func(t *testing.T) {
		w := acctRig(t, families[0], acctTree(acctMap, acctRoles, policyA))
		w.enrolled("locked-a", "pw-lock-01", "Operator")
		w.failTimes("locked-a", 3)
		other := acctRig(t, families[0], acctTree(acctMap, acctRoles, policyA))
		testkit.Must(t, other.sim.Restore(w.sim.Save()))
		other.wantShutOut("a restored locked account", "locked-a", "pw-lock-01")
		other.after(policyA.seconds("AccountLockoutDuration"))
		other.wantLogsIn("a restored locked account once its lock ends", "locked-a", "pw-lock-01")
	})
	t.Run("a restore replaces the accounts whole, ending the sessions of those it drops", func(t *testing.T) {
		w := acctRig(t, families[0], acctTree(acctMap, acctRoles, policyA))
		w.enrolled("drop-a", "pw-drop-01", "Operator")
		tok, _ := w.login(controller.Account{UserName: "drop-a", Password: "pw-drop-01"})
		testkit.Must(t, w.sim.Restore(controller.Durable{}))
		w.wantShutOut("an account the restore dropped", "drop-a", "pw-drop-01")
		w.wantForm("A: a read with its token", w.do("GET", systemsPath, "", bearing(tok)), rulesA.Unauthorized)
		w.wantLogsIn("a configured account after the restore", admin.UserName, admin.Password)
	})
	t.Run("a password change ends the account's sessions and no other's", func(t *testing.T) {
		w := acctRig(t, families[0], acctTree(acctMap, acctRoles, policyA))
		loc := w.enrolled("pwd-a", "pw-pwd-01", "Operator")
		w.enrolled("pwd-b", "pw-pwd-02", "Operator")
		tok, _ := w.login(controller.Account{UserName: "pwd-a", Password: "pw-pwd-01"})
		other, _ := w.login(controller.Account{UserName: "pwd-b", Password: "pw-pwd-02"})
		w.wantDone("the change", w.write("PATCH", loc, `{"Password":"pw-pwd-03"}`))
		w.wantForm("A: a read with the changed account's token", w.do("GET", systemsPath, "", bearing(tok)),
			rulesA.Unauthorized)
		if got := w.do("GET", systemsPath, "", bearing(other)); got.Status != http.StatusOK {
			t.Errorf("another account's token reads %d after the change, want 200", got.Status)
		}
		w.wantLogsIn("the account with its new password", "pwd-a", "pw-pwd-03")
	})
	t.Run("a controller that does not model writes holds no accounts to restore", func(t *testing.T) {
		w := acctRig(t, families[0], acctTree(acctMap, acctRoles, policyA))
		w.enrolled("base-a", "pw-base-01", "Operator")
		r := rigged(t, rulesA, acctTree(acctMap, acctRoles, policyA), "seed-replay-restore")
		wantDurable(t, r.sim.Restore(w.sim.Save()), "restore of accounts into a replay")
	})
	t.Run("a reset keeps the created accounts; a factory default drops them and their sessions", func(t *testing.T) {
		w := acctRig(t, families[0], acctTree(acctMap, acctRoles, policyA))
		w.enrolled("stay-a", "pw-stay-01", "Operator")
		w.sim.Reset()
		w.after(bootPause)
		w.wantLogsIn("a created account after a reset", "stay-a", "pw-stay-01")
		tok, _ := w.login(controller.Account{UserName: "stay-a", Password: "pw-stay-01"})
		w.sim.FactoryDefault()
		w.after(bootPause)
		w.wantShutOut("a created account after a factory default", "stay-a", "pw-stay-01")
		w.wantForm("A: its token after a factory default", w.do("GET", systemsPath, "", bearing(tok)), rulesA.Unauthorized)
		w.wantLogsIn("a configured account after a factory default", admin.UserName, admin.Password)
		if got := madeOf(w.sim.Save()); len(got) != 0 {
			t.Errorf("after a factory default the save holds the created %+v", got)
		}
	})
	t.Run("a factory default forgets a configured account's failures", func(t *testing.T) {
		long := policyA.with("AccountLockoutDuration", 86400, "AccountLockoutCounterResetAfter", 86400) // past the boot
		w := acctRig(t, families[0], acctTree(acctMap, acctRoles, long))
		w.failTimes(viewer.UserName, 2)
		w.sim.FactoryDefault()
		w.after(bootPause)
		w.failTimes(viewer.UserName, 2)
		w.wantLogsIn("one short of the threshold again", viewer.UserName, viewer.Password)
	})
	t.Run("a disabled account is saved and restored disabled", func(t *testing.T) {
		w := acctRig(t, families[0], acctTree(acctMap, acctRoles, policyA))
		got := w.write("POST", acctsPath, `{"UserName":"idle-j","Password":"pw-j-97531","RoleId":"Operator","Enabled":false}`)
		loc := valueOf(got, "Location")
		other := acctRig(t, families[0], acctTree(acctMap, acctRoles, policyA))
		testkit.Must(t, other.sim.Restore(w.sim.Save()))
		other.wantShutOut("a restored disabled account", "idle-j", "pw-j-97531")
		if v := other.member(loc); v.Enabled == nil || *v.Enabled {
			t.Errorf("the restored disabled account reads Enabled %v", v.Enabled)
		}
	})
	t.Run("the failure count and its time are saved and restored", func(t *testing.T) {
		w := acctRig(t, families[0], acctTree(acctMap, acctRoles, policyA))
		w.enrolled("count-a", "pw-count-01", "Operator")
		w.failTimes("count-a", 2)
		other := acctRig(t, families[0], acctTree(acctMap, acctRoles, policyA))
		testkit.Must(t, other.sim.Restore(w.sim.Save()))
		other.failAs("count-a", false)
		other.wantShutOut("one failure past a restore that held two", "count-a", "pw-count-01")
		w.after(policyA.seconds("AccountLockoutCounterResetAfter"))
		spanned := acctRig(t, families[0], acctTree(acctMap, acctRoles, policyA))
		testkit.Must(t, spanned.sim.Restore(w.sim.Save()))
		spanned.failAs("count-a", false)
		spanned.wantLogsIn("one failure past a restore saved reset-after after the restored ones", "count-a",
			"pw-count-01")
	})
	t.Run("a lock and a failure window keep what was left of them at the save, on any clock", func(t *testing.T) {
		resetAfter, lock := policyA.seconds("AccountLockoutCounterResetAfter"), policyA.seconds("AccountLockoutDuration")
		w := acctRig(t, families[0], acctTree(acctMap, acctRoles, policyA))
		w.after(time.Hour)
		w.enrolled("count-b", "pw-count-02", "Operator")
		w.enrolled("locked-b", "pw-lock-02", "Operator")
		w.failTimes("count-b", 2)
		w.failTimes("locked-b", 3)
		saved := w.sim.Save()
		for name, ahead := range map[string]time.Duration{"behind": 0, "ahead": 2 * time.Hour} {
			inside := acctRig(t, families[0], acctTree(acctMap, acctRoles, policyA))
			inside.after(ahead)
			testkit.Must(t, inside.sim.Restore(saved))
			inside.wantShutOut(name+": a lock just restored", "locked-b", "pw-lock-02")
			inside.after(min(resetAfter, lock) - time.Nanosecond)
			inside.wantShutOut(name+": a lock a moment before what was left of it passes", "locked-b", "pw-lock-02")
			inside.failAs("count-b", false)
			inside.wantShutOut(name+": one failure a moment inside what was left of the window", "count-b", "pw-count-02")
			past := acctRig(t, families[0], acctTree(acctMap, acctRoles, policyA))
			past.after(ahead)
			testkit.Must(t, past.sim.Restore(saved))
			for _, a := range past.sim.Save().Accounts {
				if a.UserName == "count-b" && !a.LockedUntil.IsZero() {
					t.Errorf("%s: an account restored with no lock holds one until %v", name, a.LockedUntil)
				}
			}
			past.after(max(resetAfter, lock))
			past.wantLogsIn(name+": a lock once what was left of it passed", "locked-b", "pw-lock-02")
			past.failAs("count-b", false)
			past.wantLogsIn(name+": one failure once what was left of the window passed", "count-b", "pw-count-02")
		}
	})
	t.Run("no id is given twice across a save and a restore", func(t *testing.T) {
		w := acctRig(t, families[0], acctTree(acctMap, acctRoles, policyA))
		w.enrolled("id-a", "pw-id-0123", "ReadOnly")
		gone := w.enrolled("id-b", "pw-id-0123", "ReadOnly")
		w.wantDone("the delete", w.write("DELETE", gone, ""))
		saved := w.sim.Save()
		other := acctRig(t, families[0], acctTree(acctMap, acctRoles, policyA))
		testkit.Must(t, other.sim.Restore(saved))
		if next := other.enrolled("id-c", "pw-id-0123", "ReadOnly"); next == gone {
			t.Errorf("a create after the restore took the deleted account's path %s", gone)
		}
		behind := w.sim.Save()
		behind.NextAccount = 1
		if err := other.sim.Restore(behind); err != nil {
			t.Fatalf("a restore whose counter is behind its ids = %v", err)
		}
		held := other.roster()
		if next := other.enrolled("id-d", "pw-id-0123", "ReadOnly"); slices.Contains(held, next) {
			t.Errorf("a create after a restore whose counter is behind took %s, held already", next)
		}
		testkit.Must(t, other.sim.Restore(controller.Durable{}))
		held = other.roster()
		for _, name := range []string{"id-e", "id-f"} {
			if next := other.enrolled(name, "pw-id-0123", "ReadOnly"); slices.Contains(held, next) {
				t.Errorf("a create after a restore with no counter took %s, a configured account's", next)
			}
		}
		if err := acctRig(t, families[0], acctTree(acctMap, acctRoles, policyA)).sim.Restore(other.sim.Save()); err != nil {
			t.Errorf("the accounts made after a restore with no counter cannot be restored: %v", err)
		}
		saved.NextAccount = -1
		wantDurable(t, other.sim.Restore(saved), "a restore with a negative id counter")
	})
	t.Run("a configured account's changed password and its lock are durable; a factory default sets them back",
		func(t *testing.T) {
			long := policyA.with("AccountLockoutDuration", 3600)
			w := acctRig(t, families[0], acctTree(acctMap, acctRoles, long))
			w.wantDone("a configured account's password change", w.write("PATCH", w.memberOf(admin2.UserName),
				`{"Password":"pw-c-changed"}`))
			w.failTimes(viewer.UserName, 3)
			other := acctRig(t, families[0], acctTree(acctMap, acctRoles, long))
			testkit.Must(t, other.sim.Restore(w.sim.Save()))
			other.wantNotIn("the configured password after a restore of the changed one", admin2.UserName, admin2.Password)
			other.wantLogsIn("the changed password restored", admin2.UserName, "pw-c-changed")
			other.wantNotIn("a configured account restored locked", viewer.UserName, viewer.Password)
			other.sim.FactoryDefault()
			other.after(bootPause)
			other.wantLogsIn("the configured password after a factory default", admin2.UserName, admin2.Password)
			other.wantNotIn("the changed password after a factory default", admin2.UserName, "pw-c-changed")
			other.wantLogsIn("a configured account unlocked by a factory default", viewer.UserName, viewer.Password)
		})
	t.Run("a restore keeps the sessions of the accounts it keeps, and ends those of an account it replaces",
		func(t *testing.T) {
			other := acctRig(t, families[1], acctTree(acctMap, acctRoles, policyB))
			other.enrolled("spare-z", "pw-spare-01", "Operator")
			otherDigest := other.sim.Save().Accounts[len(configured)].Digest
			for what, change := range map[string]func(c *controller.SavedAccount){
				"its role":          func(c *controller.SavedAccount) { c.RoleID = "ReadOnly" },
				"its password":      func(c *controller.SavedAccount) { c.Digest = slices.Clone(otherDigest) },
				"its id":            func(c *controller.SavedAccount) { c.ID = "99" },
				"its enabled state": func(c *controller.SavedAccount) { c.Enabled = false },
			} {
				w := acctRig(t, families[1], acctTree(acctMap, acctRoles, policyB))
				w.enrolled("keep-a", "pw-keep-01", "Operator")
				w.enrolled("swap-b", "pw-swap-01", "Operator")
				kept, _ := w.login(controller.Account{UserName: "keep-a", Password: "pw-keep-01"})
				swapped, _ := w.login(controller.Account{UserName: "swap-b", Password: "pw-swap-01"})
				conf, _ := w.login(admin2)
				d := w.sim.Save()
				for i, c := range d.Accounts {
					if c.UserName == "swap-b" {
						change(&d.Accounts[i])
					}
				}
				if err := w.sim.Restore(d); err != nil {
					t.Fatalf("%s: %v", what, err)
				}
				w.wantReads("B: "+what+": a session of an account the restore kept", kept)
				w.wantReads("B: "+what+": a configured account's session", conf)
				w.wantForm("B: a session of an account the restore changed "+what, w.do("GET", systemsPath, "",
					bearing(swapped)), rulesB.Unauthorized)
			}
		})
	t.Run("a configured account's failure count is restored, its digest copied, and one left out comes back as configured",
		func(t *testing.T) {
			w := acctRig(t, families[0], acctTree(acctMap, acctRoles, policyA))
			w.failTimes(viewer.UserName, 2)
			w.wantDone("a configured account's change", w.write("PATCH", w.memberOf(admin2.UserName),
				`{"Password":"pw-c-changed"}`))
			d := w.sim.Save()
			other := acctRig(t, families[0], acctTree(acctMap, acctRoles, policyA))
			testkit.Must(t, other.sim.Restore(d))
			for i := range d.Accounts {
				for j := range d.Accounts[i].Digest {
					d.Accounts[i].Digest[j] ^= 0xff
				}
			}
			other.wantLogsIn("a restored configured account after the snapshot's digest changed", admin2.UserName,
				"pw-c-changed")
			other.failAs(viewer.UserName, false)
			other.wantShutOut("one failure past a restore of a configured account that held two", viewer.UserName,
				viewer.Password)
			w.failTimes(admin.UserName, 3)
			left := w.sim.Save()
			left.Accounts = slices.DeleteFunc(left.Accounts, func(c controller.SavedAccount) bool {
				return c.UserName == admin2.UserName || c.UserName == admin.UserName
			})
			testkit.Must(t, w.sim.Restore(left))
			w.wantLogsIn("a configured account left out of a restore, with its configured password", admin2.UserName,
				admin2.Password)
			w.wantLogsIn("a locked configured account left out of a restore", admin.UserName, admin.Password)
		})
	t.Run("a restore it could not have saved is refused, changing nothing", func(t *testing.T) {
		w := acctRig(t, families[0], acctTree(acctMap, acctRoles, policyA))
		w.enrolled("base-a", "pw-base-01", "Operator")
		w.enrolled("base-b", "pw-base-02", "ReadOnly")
		good := w.sim.Save()
		edit := func(mod func(d *controller.Durable)) controller.Durable {
			d := good
			d.Accounts = make([]controller.SavedAccount, len(good.Accounts))
			for i, c := range good.Accounts {
				c.Digest = slices.Clone(c.Digest)
				d.Accounts[i] = c
			}
			mod(&d)
			return d
		}
		find := func(d *controller.Durable, name string) *controller.SavedAccount {
			for i := range d.Accounts {
				if d.Accounts[i].UserName == name {
					return &d.Accounts[i]
				}
			}
			t.Fatalf("the save holds no %s: %+v", name, good.Accounts)
			return nil
		}
		set := func(mod func(c *controller.SavedAccount)) controller.Durable {
			return edit(func(d *controller.Durable) { mod(find(d, "base-b")) })
		}
		baseA := find(&good, "base-a").ID
		for what, d := range map[string]controller.Durable{
			"a name twice":                       set(func(c *controller.SavedAccount) { c.UserName = "base-a" }),
			"a name in another case twice":       set(func(c *controller.SavedAccount) { c.UserName = "BASE-A" }),
			"a configured account's name":        set(func(c *controller.SavedAccount) { c.UserName = admin.UserName }),
			"an id twice":                        set(func(c *controller.SavedAccount) { c.ID = baseA }),
			"an empty id":                        set(func(c *controller.SavedAccount) { c.ID = "" }),
			"an id holding a slash":              set(func(c *controller.SavedAccount) { c.ID = "a/b" }),
			"a negative id":                      set(func(c *controller.SavedAccount) { c.ID = "-1" }),
			"an empty name":                      set(func(c *controller.SavedAccount) { c.UserName = "" }),
			"a name holding a control":           set(func(c *controller.SavedAccount) { c.UserName = "ba\u0007se" }),
			"a name holding a format character":  set(func(c *controller.SavedAccount) { c.UserName = "base\u200b-b" }),
			"a name holding a colon":             set(func(c *controller.SavedAccount) { c.UserName = "ba:se" }),
			"a role the controller lacks":        set(func(c *controller.SavedAccount) { c.RoleID = "Nobody" }),
			"no digest":                          set(func(c *controller.SavedAccount) { c.Digest = nil }),
			"a short digest":                     set(func(c *controller.SavedAccount) { c.Digest = c.Digest[:len(c.Digest)-1] }),
			"a long digest":                      set(func(c *controller.SavedAccount) { c.Digest = append(c.Digest, 0) }),
			"a negative failure count":           set(func(c *controller.SavedAccount) { c.Failures = -1 }),
			"a lockout count past any threshold": set(func(c *controller.SavedAccount) { c.Failures = 1 << 21 }),
			"more accounts than it holds": edit(func(d *controller.Durable) {
				for n := len(d.Accounts); n <= controller.MaxAccounts; n++ {
					c := *find(d, "base-b")
					c.UserName, c.ID = fmt.Sprintf("over-%d", n), fmt.Sprintf("9%d", n)
					d.Accounts = append(d.Accounts, c)
				}
			}),
			"a created account under a configured account's id": edit(func(d *controller.Durable) {
				find(d, "base-b").ID = find(d, admin.UserName).ID
			}),
			"a configured account the controller was not configured with": set(func(c *controller.SavedAccount) {
				c.Configured = true
			}),
			"a configured account under another role": edit(func(d *controller.Durable) {
				find(d, viewer.UserName).RoleID = "Administrator"
			}),
			"a configured account under another id": edit(func(d *controller.Durable) {
				find(d, viewer.UserName).ID = "99"
			}),
			"a configured account disabled": edit(func(d *controller.Durable) { find(d, viewer.UserName).Enabled = false }),
			"a configured account twice": edit(func(d *controller.Durable) {
				d.Accounts = append(d.Accounts, *find(d, viewer.UserName))
			}),
		} {
			wantDurable(t, w.sim.Restore(d), "restore of %s", what)
			w.wantLogsIn("an account after the refused restore of "+what, "base-b", "pw-base-02")
		}
		if got := w.sim.Save(); len(madeOf(got)) != 2 {
			t.Errorf("after the refused restores the save holds %+v", got.Accounts)
		}
	})
}

// madeOf is the created accounts d holds.
func madeOf(d controller.Durable) []controller.SavedAccount {
	return slices.DeleteFunc(slices.Clone(d.Accounts), func(c controller.SavedAccount) bool { return c.Configured })
}

func TestAccountsBounds(t *testing.T) {
	t.Run("New refuses more configured accounts than a controller holds, or two of one name in any case", func(t *testing.T) {
		build := func(n int, extra ...string) error {
			var many []controller.Account
			for k := range n {
				many = append(many, controller.Account{UserName: fmt.Sprintf("conf-%d", k), Password: "pw-conf-01",
					RoleID: "Administrator"})
			}
			for _, name := range extra {
				many = append(many, controller.Account{UserName: name, Password: "pw-conf-01", RoleID: "ReadOnly"})
			}
			clk := clock.NewDriven(epoch)
			_, err := controller.New(acctTree(acctMap, acctRoles, policyA), direct, null.New(clk), clk,
				controller.WithSessions(sessionsFrom([]byte("seed-many"), many, rulesA)),
				controller.WithWrites(writesWith(formsA, &recBinder{})), controller.WithBootTime("bmc", 0))
			return err
		}
		if err := build(controller.MaxAccounts); err != nil {
			t.Errorf("New with %d configured accounts = %v", controller.MaxAccounts, err)
		}
		if err := build(controller.MaxAccounts + 1); err == nil {
			t.Errorf("New with %d configured accounts succeeded, want a refusal", controller.MaxAccounts+1)
		}
		if err := build(2, "twin-a", "TWIN-A"); err == nil {
			t.Error("New with two configured names equal in any case succeeded, want a refusal")
		}
		if err := build(2, "twin-a", "twin-b"); err != nil {
			t.Errorf("New with two configured names that differ = %v", err)
		}
	})
	t.Run("the account collection is modelled only where the account service names it, below itself", func(t *testing.T) {
		ownMap := accountService + "/PrivilegeMap"
		for what, link := range map[string]string{"the systems": systemsPath, "the session collection": sessionsPath,
			"a path beside the account service": "/redfish/v1/AccountServiceX/Accounts",
			"the role collection":               strings.TrimSuffix(rolesPath, "/"), "the privilege map": ownMap} {
			tree := acctTree(acctMap, acctRoles, policyA)
			body := strings.Replace(string(tree[accountService].Body), `"`+acctsPath+`"`, `"`+link+`"`, 1)
			if link == ownMap {
				body = strings.Replace(body, `"`+privilegeMap+`"`, `"`+ownMap+`"`, 1)
				tree[ownMap] = tree[privilegeMap]
			}
			tree[accountService] = allowing("GET, PATCH", body)
			w := acctRig(t, families[0], tree)
			for _, p := range []string{link, acctsPath} {
				got := w.write("POST", p, newAcct("hij-a", "pw-h-01234", "ReadOnly"))
				if got.Status == http.StatusCreated && strings.HasPrefix(valueOf(got, "Location"), p+"/") {
					t.Errorf("%s: a create at %s = 201 at %s", what, p, valueOf(got, "Location"))
				}
			}
			w.wantShutOut(what+": the account sent", "hij-a", "pw-h-01234")
			if link == systemsPath {
				if got := w.read(systemsPath); string(got.Body) != string(tree[systemsPath].Body) {
					t.Errorf("%s: GET %s = %q, want the captured bytes", what, systemsPath, got.Body)
				}
			}
		}
	})
	t.Run("a lockout value past the bound is unusable", func(t *testing.T) {
		w := acctRig(t, families[0], acctTree(acctMap, acctRoles, policyA.with("AccountLockoutDuration", 1<<21)))
		w.enrolled("bound-a", "pw-bound-01", "Operator")
		w.failTimes("bound-a", 3)
		w.wantLogsIn("a duration past the bound: after three failures", "bound-a", "pw-bound-01")
	})
	t.Run("a reset-after of zero or not captured never resets the count by time", func(t *testing.T) {
		for what, p := range map[string]policy{"zero": policyA.with("AccountLockoutCounterResetAfter", 0),
			"not captured": policyA.with("AccountLockoutCounterResetAfter", nil)} {
			w := acctRig(t, families[0], acctTree(acctMap, acctRoles, p))
			w.enrolled("never-a", "pw-never-01", "Operator")
			w.failTimes("never-a", 2)
			w.after(24 * time.Hour)
			w.failAs("never-a", false)
			w.wantShutOut(what+": a failure a day after two", "never-a", "pw-never-01")
		}
	})
	t.Run("a full session table refuses a locked, disabled or deleted account as a wrong password", func(t *testing.T) {
		forAccounts(t, func(f family, w *wrig, p policy) {
			w.enrolled("lock-a", "pw-lock-01", "Operator")
			w.write("POST", acctsPath, `{"UserName":"idle-b","Password":"pw-idle-01","RoleId":"Operator","Enabled":false}`)
			gone := w.enrolled("gone-c", "pw-gone-01", "Operator")
			w.wantDone("the delete", w.write("DELETE", gone, ""))
			w.failTimes("lock-a", p["AccountLockoutThreshold"].(int))
			for range f.rules.Cap {
				w.login(admin2)
			}
			w.wantForm(f.name+": a right password into the full table", w.do("POST", sessionsPath, loginBody(admin2)),
				f.rules.Refused)
			for _, c := range [][2]string{{"lock-a", "pw-lock-01"}, {"idle-b", "pw-idle-01"}, {"gone-c", "pw-gone-01"}} {
				w.wantForm(f.name+": "+c[0]+" into the full table", w.sessionFor(c[0], c[1]), f.rules.LoginRefused)
			}
		})
	})
}

func TestAccountPasswordChange(t *testing.T) {
	t.Run("a change is held to the create's rules", func(t *testing.T) {
		for i, f := range families {
			p := policies[i]
			lo, hi := p["MinPasswordLength"].(int), p["MaxPasswordLength"].(int)
			w := acctRig(t, f, acctTree(acctMap, acctRoles, p))
			loc := w.enrolled("chg-a", strings.Repeat("k", lo), "ReadOnly")
			current := strings.Repeat("k", lo)
			for n, c := range []struct {
				password string
				ok       bool
			}{
				{strings.Repeat("q", lo-1), false}, {strings.Repeat("\u00e8", hi), true},
				{strings.Repeat("\U0001f511", hi+1), false}, {"pw\u0000-0123456", false}, {"pw\u0085-0123456", false},
				{"pw-\u202e-01234", true},
			} {
				what := fmt.Sprintf("change %d to %d characters", n, len([]rune(c.password)))
				body := `{"Password":` + jsonString(c.password) + `}`
				got := w.write("PATCH", loc, body)
				if c.ok {
					w.wantDone(what, got)
					current = c.password
					w.wantLogsIn(what, "chg-a", current)
					continue
				}
				w.wantPropRefusal(what, got, f.forms.Format, "Password")
				if escaped := jsonString(c.password); strings.Contains(string(got.Body), c.password) ||
					strings.Contains(string(got.Body), escaped[1:len(escaped)-1]) {
					t.Errorf("%s: the refusal of %s echoes it", f.name, what)
				}
				w.wantLogsIn(what+": the password kept", "chg-a", current)
			}
			for _, c := range []struct{ body, prop string }{{`{"Password":12345678}`, "Password"},
				{`{"Password":null}`, "Password"}, {`{"Password":{"x":"y"}}`, "Password"}} {
				got := w.write("PATCH", loc, c.body)
				w.wantPropRefusal(c.body, got, f.forms.TypeError, c.prop)
				if strings.Contains(string(got.Body), "12345678") {
					t.Errorf("%s: the type refusal echoes the value", f.name)
				}
			}
			w.wantRefusal("a change the view could not read", w.writeAs("PATCH", loc, []byte(`{"Password":"pw`), nil),
				f.forms.Malformed)
			empty := &controller.Write{Props: []controller.Property{{Pointer: "/Password"}}}
			if got := w.writeAs("PATCH", loc, nil, empty); got.Status < 400 {
				t.Errorf("%s: a change holding an empty value = %d, want a refusal", f.name, got.Status)
			}
			w.wantLogsIn("the password after refused changes", "chg-a", current)
			w.wantUnmodelled("password changes")
		}
	})
	t.Run("a change starts the failure count again, keeps the lock, and holds for configured accounts",
		func(t *testing.T) {
			w := acctRig(t, families[0], acctTree(acctMap, acctRoles, policyA))
			loc := w.enrolled("side-a", "pw-side-01", "Operator")
			w.failTimes("side-a", 2)
			w.wantDone("a change", w.write("PATCH", loc, `{"Password":"pw-side-02"}`))
			w.failTimes("side-a", 2)
			w.wantLogsIn("two failures after a change that followed two", "side-a", "pw-side-02")
			w.failTimes("side-a", 3)
			w.wantDone("a change while locked", w.write("PATCH", loc, `{"Password":"pw-side-03"}`))
			w.wantNotIn("the new password while still locked", "side-a", "pw-side-03")
			w.after(policyA.seconds("AccountLockoutDuration"))
			w.wantLogsIn("the new password once the lock ends", "side-a", "pw-side-03")
			w.wantDone("a configured account's change", w.write("PATCH", w.memberOf(admin2.UserName),
				`{"Password":"pw-c-changed"}`))
			w.wantLogsIn("the configured account's new password", admin2.UserName, "pw-c-changed")
			w.wantNotIn("its old password", admin2.UserName, admin2.Password)
		})
}

func TestAccountCreateIfMatch(t *testing.T) {
	w := acctRig(t, families[0], acctTree(acctMap, acctRoles, policyA))
	got := w.write("POST", acctsPath, newAcct("match-a", "pw-match-01", "ReadOnly"), basicFor(admin),
		wire.Header{Name: "If-Match", Value: `"not-the-collection's-tag"`})
	if got.Status != http.StatusCreated {
		t.Errorf("a create with a stale If-Match = %d %q, want 201", got.Status, got.Body)
	}
}

func TestAccountsConcurrent(t *testing.T) {
	send := func(w *wrig, method, path, body string, h ...wire.Header) controller.Answer {
		r := &controller.Request{Method: method, Path: path, Header: h, Body: []byte(body)}
		if body != "" {
			r.Write = handed(w.t, body)
		}
		return w.sim.Do(w.t.Context(), r)
	}
	t.Run("creates, deletes and logins from many clients leave each account as its last write left it", func(t *testing.T) {
		w := acctRig(t, families[1], acctTree(acctMap, acctRoles, policyB))
		const clients = 6
		type outcome struct {
			client           int
			created, deleted bool
		}
		creates := make([]*controller.Request, clients)
		for c := range clients {
			body := newAcct(fmt.Sprintf("conc-%d", c), fmt.Sprintf("pw-conc-%d", c), "ReadOnly")
			creates[c] = &controller.Request{Method: "POST", Path: acctsPath, Header: []wire.Header{basicFor(admin)},
				Body: []byte(body), Write: handed(t, body)}
		}
		done := make(chan outcome, clients)
		for c := range clients {
			go func() {
				name, password := fmt.Sprintf("conc-%d", c), fmt.Sprintf("pw-conc-%d", c)
				got := w.sim.Do(t.Context(), creates[c])
				o := outcome{client: c, created: got.Status == http.StatusCreated}
				for range 5 {
					w.sim.Do(t.Context(), &controller.Request{Method: "GET", Path: systemsPath,
						Header: []wire.Header{basicRaw(name + ":" + password)}})
					w.sim.Do(t.Context(), &controller.Request{Method: "GET", Path: systemsPath,
						Header: []wire.Header{basicRaw(name + ":wrong")}})
				}
				if o.created && c%2 == 0 {
					out := w.sim.Do(t.Context(), &controller.Request{Method: "DELETE", Path: valueOf(got, "Location"),
						Header: []wire.Header{basicFor(admin)}})
					o.deleted = twoXX(out.Status)
				}
				done <- o
			}()
		}
		live := 0
		for range clients {
			o := <-done
			if !o.created || o.deleted != (o.client%2 == 0) {
				t.Errorf("client %d: created %v, deleted %v", o.client, o.created, o.deleted)
			}
			if o.created && !o.deleted {
				live++
			}
		}
		if got := len(w.roster()); got != len(configured)+live {
			t.Errorf("after the concurrent clients the collection lists %d, want %d", got, len(configured)+live)
		}
		for c := range clients {
			name, password := fmt.Sprintf("conc-%d", c), fmt.Sprintf("pw-conc-%d", c)
			if c%2 == 0 {
				w.wantShutOut("a concurrently deleted account", name, password)
			} else {
				w.wantLogsIn("a concurrently created account", name, password)
			}
		}
	})
	t.Run("creates of one name at once make one account", func(t *testing.T) {
		w := acctRig(t, families[1], acctTree(acctMap, acctRoles, policyB))
		body := newAcct("same-a", "pw-same-01", "ReadOnly")
		got := make(chan int, 6)
		var wg sync.WaitGroup
		for range 6 {
			wg.Go(func() { got <- send(w, "POST", acctsPath, body, basicFor(admin)).Status })
		}
		wg.Wait()
		close(got)
		made := 0
		for s := range got {
			if s == http.StatusCreated {
				made++
			}
		}
		if made != 1 || len(w.roster()) != len(configured)+1 {
			t.Errorf("%d of 6 creates of one name made it, the collection lists %d", made, len(w.roster()))
		}
	})
	t.Run("creates at the cap at once stop at the cap", func(t *testing.T) {
		w := acctRig(t, families[1], acctTree(acctMap, acctRoles, policyB))
		var wg sync.WaitGroup
		for n := range 2 * controller.MaxAccounts {
			body := newAcct(fmt.Sprintf("cap-%d", n), "pw-cap-01", "ReadOnly")
			wg.Go(func() { send(w, "POST", acctsPath, body, basicFor(admin)) })
		}
		wg.Wait()
		if got := len(w.roster()); got != controller.MaxAccounts {
			t.Errorf("concurrent creates left %d accounts, want %d", got, controller.MaxAccounts)
		}
	})
	t.Run("failures at the threshold at once lock the account", func(t *testing.T) {
		w := acctRig(t, families[0], acctTree(acctMap, acctRoles, policyA))
		w.enrolled("race-a", "pw-race-01", "Operator")
		var wg sync.WaitGroup
		for range 12 {
			wg.Go(func() { send(w, "GET", systemsPath, "", basicRaw("race-a:wrong-pw-0")) })
		}
		wg.Wait()
		w.wantShutOut("after concurrent failures", "race-a", "pw-race-01")
	})
	t.Run("a delete against logins leaves the account gone", func(t *testing.T) {
		w := acctRig(t, families[1], acctTree(acctMap, acctRoles, policyB))
		loc := w.enrolled("del-a", "pw-del-012", "Operator")
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() { send(w, "GET", systemsPath, "", basicRaw("del-a:pw-del-012")) })
		}
		wg.Go(func() { send(w, "DELETE", loc, "", basicFor(admin)) })
		wg.Wait()
		w.wantShutOut("an account deleted against logins", "del-a", "pw-del-012")
	})
}

// A snapshot taken while account writes are listed as unmodelled must not wait on them, nor they on it.
func TestAccountSaveBesideListedWrites(t *testing.T) {
	w := acctRig(t, families[0], acctTree(acctMap, acctRoles, policyA))
	loc := w.enrolled("listed-a", "pw-listed-01", "ReadOnly")
	writes := []*controller.Request{
		{Method: "PATCH", Path: loc, Header: []wire.Header{basicFor(admin)}, Body: []byte(`{"Locked":false}`),
			Write: handed(t, `{"Locked":false}`)},
		{Method: "PUT", Path: loc, Header: []wire.Header{basicFor(admin)}, Body: []byte(`{"Password":"pw-x-01234"}`),
			Write: handed(t, `{"Password":"pw-x-01234"}`)},
		{Method: "POST", Path: loc, Header: []wire.Header{basicFor(admin)}, Body: []byte(`{"Password":"pw-x-01234"}`),
			Write: handed(t, `{"Password":"pw-x-01234"}`)},
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		var wg sync.WaitGroup
		for n := range 1000 {
			r := writes[n%len(writes)]
			wg.Go(func() { w.sim.Do(t.Context(), r) })
			wg.Go(func() { w.sim.Save() })
		}
		wg.Wait()
	}()
	select {
	case <-done:
	case <-time.After(failsafe):
		t.Fatal("snapshots and listed account writes are still waiting on each other")
	}
	if n := len(w.sim.Unmodelled()); n != len(writes) {
		t.Errorf("the listed writes are %+v, want one entry for each method", w.sim.Unmodelled())
	}
}

// prepareErr is what Prepare refuses d with.
func prepareErr(sim *controller.Sim, d controller.Durable) error {
	_, err := sim.Prepare(d)
	return err
}

// The check a node makes of every controller before it restores any judges the accounts as the restore does.
func TestAccountsPrepare(t *testing.T) {
	w := acctRig(t, families[0], acctTree(acctMap, acctRoles, policyA))
	w.enrolled("check-a", "pw-check-01", "Operator")
	good := w.sim.Save()
	if _, err := w.sim.Prepare(good); err != nil {
		t.Errorf("Prepare of a save = %v", err)
	}
	bad := w.sim.Save()
	bad.Accounts[len(bad.Accounts)-1].RoleID = "Nobody"
	wantDurable(t, prepareErr(w.sim, bad), "Prepare of an account with a role the controller lacks")
	bad = w.sim.Save()
	bad.NextAccount = -1
	wantDurable(t, prepareErr(w.sim, bad), "Prepare of a negative id counter")
	r := rigged(t, rulesA, acctTree(acctMap, acctRoles, policyA), "seed-replay-restorable")
	wantDurable(t, prepareErr(r.sim, good), "Prepare of accounts into a replay")
	w.wantLogsIn("the account after the checks", "check-a", "pw-check-01")
}
