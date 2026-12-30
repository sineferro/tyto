// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/machine/null"
)

// byName is a family that names accounts by their users.
func byName() family {
	f := families[0]
	f.rules.AccountsByName = true
	return f
}

// namedRig is an account rig of such a family, whose users IPMI has too.
func namedRig(t *testing.T) *wrig {
	t.Helper()
	f := byName()
	return writeRigOn(t, f, acctTree(acctMap, acctRoles, roomy), controller.WithSessions(
		sessionsFrom([]byte("seed-named"), configured, f.rules)),
		controller.WithIPMI(controller.IPMISettings{Levels: levelsA, Channel: channelA}))
}

// noSegment are user names that an account may have, and that make no segment of a path.
var noSegment = []string{"a/b", "a b", "a?b", "a#b", "a%41", `a\b`, ".", "..", "jos\u00e9"}

func TestAccountsByName(t *testing.T) {
	const made, password = "maker_h.2", "pw-h-02468"
	at := acctsPath + "/" + made
	t.Run("an account's id and path are its user name, and a client changes and deletes it there", func(t *testing.T) {
		w := namedRig(t)
		var want []string
		for _, a := range configured {
			want = append(want, acctsPath+"/"+a.UserName)
		}
		if got := w.roster(); !slices.Equal(got, want) {
			t.Fatalf("the accounts are at %q, want %q", got, want)
		}
		if loc := w.enrolled(made, password, "ReadOnly"); loc != at {
			t.Fatalf("the account made is at %s, want %s", loc, at)
		}
		got := w.read(at + "/")
		if id, _ := valueAt(t, got, "/Id"); id != `"`+made+`"` {
			t.Errorf("its Id is %s, want its name", id)
		}
		if self, _ := valueAt(t, got, "/@odata.id"); self != `"`+at+`"` {
			t.Errorf("it names itself %s, want %s", self, at)
		}
		for _, p := range []string{acctsPath + "/1", acctsPath + "/8", acctsPath + "/MAKER_H.2"} {
			if got := w.do("GET", p, "", basicFor(admin)); got.Status != 404 {
				t.Errorf("GET %s = %d %s, want 404", p, got.Status, got.Body)
			}
		}
		self := controller.Account{UserName: made, Password: password}
		w.wantForbidden("a PATCH of another account", w.write("PATCH", acctsPath+"/"+viewer.UserName,
			`{"Password":"pw-new-0001"}`, basicFor(self)))
		w.wantDone("a PATCH of itself", w.write("PATCH", at, `{"Password":"pw-new-0001"}`, basicFor(self)))
		w.wantLogsIn("the account by its new password", made, "pw-new-0001")
		w.wantDone("its DELETE", w.write("DELETE", at, "", basicFor(admin)))
		if slices.Contains(w.roster(), at) {
			t.Error("the account deleted is still listed")
		}
	})
	t.Run("a name that is a number is the user's, not that of the account so numbered", func(t *testing.T) {
		w := namedRig(t)
		loc := w.enrolled("2", password, "ReadOnly")
		if v := w.member(loc); loc != acctsPath+"/2" || v.UserName != "2" {
			t.Errorf("%s is the account of %q, want that of 2", loc, v.UserName)
		}
		w.wantDone("its DELETE", w.write("DELETE", loc, "", basicFor(admin)))
		w.wantLogsIn("the second account", admin2.UserName, admin2.Password)
	})
	t.Run("a name that makes no path is refused, and only where names make them", func(t *testing.T) {
		w := namedRig(t)
		numbered := acctRig(t, families[0], acctTree(acctMap, acctRoles, roomy))
		for _, name := range noSegment {
			body := newAcct(name, password, "ReadOnly")
			w.wantPropRefusal("a create of "+name, w.write("POST", acctsPath, body, basicFor(admin)), formsA.Format, "UserName")
			if got := numbered.write("POST", acctsPath, body, basicFor(admin)); got.Status != 201 {
				t.Errorf("a create of %q where accounts are numbered = %d %s, want it made", name, got.Status, got.Body)
			}
			wantIs(t, "IPMI naming a user "+name, w.table().SetName(freeID, name), ipmitable.ErrField)
		}
		if n := len(w.roster()); n != len(configured) {
			t.Errorf("%d accounts are listed after those refused, want %d", n, len(configured))
		}
		wantIs(t, "a restore of such accounts", w.sim.Restore(numbered.sim.Save()), controller.ErrDurable)
	})
	t.Run("a controller that takes on accounts whose names make no path has the others, and the configured", func(t *testing.T) {
		w := namedRig(t)
		numbered := acctRig(t, families[0], acctTree(acctMap, acctRoles, roomy))
		for _, name := range []string{noSegment[0], made, noSegment[1]} {
			numbered.enrolled(name, password, "ReadOnly")
		}
		saved := numbered.sim.Save()
		testkit.Must(t, w.sim.Restore(w.sim.Fit(saved)))
		if got, want := w.roster(), append(namedRig(t).roster(), at); !slices.Equal(got, want) {
			t.Errorf("the accounts are at %q, want %q", got, want)
		}
		w.wantLogsIn("the account whose name makes one", made, password)
		if got := numbered.sim.Fit(saved); !reflect.DeepEqual(got.Accounts, saved.Accounts) {
			t.Errorf("a controller that numbers them takes on %d accounts of %d", len(got.Accounts), len(saved.Accounts))
		}
	})
	t.Run("a rename moves the path", func(t *testing.T) {
		w := namedRig(t)
		testkit.Must(t, w.table().SetName(freeID, made))
		w.read(at)
		testkit.Must(t, w.table().SetName(freeID, "renamed"))
		if got := w.do("GET", at, "", basicFor(admin)); got.Status != 404 {
			t.Errorf("the path of its old name = %d, want 404", got.Status)
		}
		if v := w.member(acctsPath + "/renamed"); v.UserName != "renamed" {
			t.Errorf("the path of its new name is the account of %q", v.UserName)
		}
		if got := w.refused("password"); !slices.Contains(got, acctsPath+"/renamed") {
			t.Errorf("the accounts that have no password for IPMI are %q, want the one renamed among them, by its path", got)
		}
	})
	t.Run("a snapshot holds the accounts, whichever way they are named", func(t *testing.T) {
		w := namedRig(t)
		w.enrolled("first", password, "ReadOnly")
		w.wantDone("a DELETE", w.write("DELETE", acctsPath+"/first", "", basicFor(admin)))
		w.enrolled(made, password, "ReadOnly")
		_, saved := snapshotted(t, w.sim.Save())
		next, numbered := namedRig(t), acctRig(t, families[0], acctTree(acctMap, acctRoles, roomy))
		testkit.Must(t, errors.Join(next.sim.Restore(saved), numbered.sim.Restore(saved)))
		if v := next.member(at); v.UserName != made {
			t.Errorf("%s restored is the account of %q", at, v.UserName)
		}
		if v := numbered.member(acctsPath + "/9"); v.UserName != made {
			t.Errorf("the account restored where they are numbered is of %q, want %q at its number", v.UserName, made)
		}
	})
}

// A controller whose configured accounts cannot be named refuses to be made, unless it numbers them, serves them as captured or
// captured no collection to name them in.
func TestConfiguredAccountsByName(t *testing.T) {
	accounts := acctTree(acctMap, acctRoles, roomy)
	for _, name := range append(noSegment, "a:b") {
		for what, c := range map[string]struct {
			tree           captured
			byName, writes bool
			want           error
		}{"named": {accounts, true, true, controller.ErrAccountName}, "numbered": {accounts, false, true, nil},
			"as captured": {accounts, true, false, nil}, "in no collection": {writeTree(), true, true, nil}} {
			f := families[0]
			f.rules.AccountsByName = c.byName
			opts := []controller.Option{controller.WithSessions(sessionsFrom([]byte("seed"),
				[]controller.Account{{UserName: name, Password: "pw-a-12345", RoleID: "Administrator"}}, f.rules))}
			if c.writes {
				opts = append(opts, controller.WithWrites(writesWith(f.forms, nil)), controller.WithBootTime("bmc", bootPause))
			}
			clk := clock.NewDriven(epoch)
			sim, err := controller.New(c.tree, direct, null.New(clk), clk, opts...)
			if !errors.Is(err, c.want) {
				t.Errorf("%s, an account of %q: New = %v, want %v", what, name, err, c.want)
			}
			if err == nil && len(sim.Fit(sim.Save()).Accounts) != 1 {
				t.Errorf("%s, an account of %q does not fit the controller configured with it", what, name)
			}
		}
	}
}
