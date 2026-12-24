// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"fmt"
	"strings"
	"testing"

	proto "github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/internal/rmcp"
	"github.com/sineferro/tyto/testing/ipmiclient"
	"github.com/sineferro/tyto/testing/machines"
)

// levelsOf is the data of the levels of the suites, of which the first four are given, in two bytes.
func levelsOf(first, second byte) []byte { return []byte{0, first, second, 0, 0, 0, 0, 0, 0} }

// The levels of the suites are set by place, all of them, and refused whole.
func TestIPMISuiteLevels(t *testing.T) {
	t.Parallel()
	l := lanOf(t, modelServed(t, levelRig(t, "surface")))
	s := l.as(replayAccount, proto.PrivilegeAdministrator)
	l.wantLAN("before any was set", s, map[uint8][]byte{24: levelsOf(0x44, 0)})
	set := []byte{0, 0x23, 0x50, 0, 0, 0, 0, 0, 0x15}
	l.sets("levels, of places without a suite too", s, 0, 24, set...)
	for what, c := range map[string]struct {
		code byte
		data []byte
	}{
		"short":                     {0xc7, set[:8]},
		"long":                      {0xc7, append(set[:9:9], 0)},
		"a reserved byte":           {0xcc, append([]byte{1}, set[1:]...)},
		"a level over any there is": {0xcc, levelsOf(0x06, 0)},
		"one in the second place":   {0xcc, levelsOf(0x64, 0)},
	} {
		l.sets(what, s, c.code, 24, c.data...)
	}
	l.wantLAN("as they were set", s, map[uint8][]byte{22: {2}, 23: {0, 3, 17}, 24: set})
}

// The levels that were set are a setting of the controller, which a factory default takes away.
func TestIPMISuiteLevelsKept(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		ends func(t *testing.T, r *replay, l *lan)
		want []byte
	}{
		"a reset of the controller": {func(_ *testing.T, r *replay, _ *lan) { r.n.current().Reset() }, levelsOf(0x23, 0)},
		"a restore": {func(t *testing.T, r *replay, l *lan) {
			snap := snapshotOf(t, r.n)
			l.sets("others", l.as(replayAccount, proto.PrivilegeAdministrator), 0, 24, levelsOf(0x11, 0)...)
			adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
		}, levelsOf(0x23, 0)},
		"a factory default": {func(_ *testing.T, r *replay, _ *lan) { r.n.current().FactoryDefault() }, levelsOf(0x44, 0)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := modelServed(t, levelRig(t, "surface"))
			l := lanOf(t, r)
			before := snapshotOf(t, r.n)
			if strings.Contains(before, "ipmiSuites") {
				t.Error("the snapshot has levels that nothing set")
			}
			l.sets("levels", l.as(replayAccount, proto.PrivilegeAdministrator), 0, 24, levelsOf(0x23, 0)...)
			c.ends(t, r, l)
			booted(t, r.n)
			l.wantLAN("after "+name, l.operates(), map[uint8][]byte{24: c.want})
			adminWant(t, r.n, 204, "POST", "/admin/v1/restore", before)
			l.wantLAN("restored from before they were set", l.operates(), map[uint8][]byte{24: levelsOf(0x44, 0)})
		})
	}
}

// A snapshot whose levels this controller could not have kept is refused.
func TestIPMISuiteLevelsRefused(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "surface"))
	l := lanOf(t, r)
	l.sets("levels", l.as(replayAccount, proto.PrivilegeAdministrator), 0, 24, levelsOf(0x23, 0)...)
	snap := snapshotOf(t, r.n)
	const kept = `"ipmiSuites":{"ids":"0311","levels":"2300000000000000"}`
	if !strings.Contains(snap, kept) {
		t.Fatalf("the snapshot has no %s", kept)
	}
	for what, bad := range map[string]string{
		"other suites":          strings.Replace(kept, "0311", "1103", 1),
		"a level there is not":  strings.Replace(kept, "2300", "2306", 1),
		"too few levels":        strings.Replace(kept, "2300", "23", 1),
		"no hex":                strings.Replace(kept, "2300", "230g", 1),
		"levels of no suites":   `"ipmiSuites":{"levels":"2300000000000000"}`,
		"a member there is not": strings.Replace(kept, "}", `,"more":0}`, 1),
	} {
		t.Run(what, func(t *testing.T) {
			adminWant(t, r.n, 400, "POST", "/admin/v1/restore", strings.Replace(snap, kept, bad, 1))
		})
	}
	none := modelServed(t, levelRig(t, "boot"))
	plain := snapshotOf(t, none.n)
	const next = `"nextAccount":`
	if !strings.Contains(plain, next) {
		t.Fatal("the snapshot holds no account table")
	}
	adminWant(t, none.n, 400, "POST", "/admin/v1/restore",
		strings.Replace(plain, next, `"ipmiSuites":{"ids":"0311","levels":"2300000000000000"},`+next, 1))
}

// A move takes the levels along where the same suites are offered, over a level that serves no IPMI too.
func TestIPMISuiteLevelsMoved(t *testing.T) {
	t.Parallel()
	const ipmi = "ipmi: {}\n"
	other := machines.Replace("families/levels.yaml", "    version: L2\n    profile:\n", "    version: L2\n    profile:\n"+
		"      ipmi: {cipherSuites: {value: [{id: 17}, {id: 3}], from: manual}}\n")
	for name, c := range map[string]struct {
		second string
		more   []machines.Change
		there  []byte // nil for no IPMI
		back   []byte
	}{
		"the same suites":             {ipmi, nil, levelsOf(0x23, 0), levelsOf(0x23, 0)},
		"a level without IPMI":        {"", nil, nil, levelsOf(0x23, 0)},
		"the suites in another order": {ipmi, []machines.Change{other}, levelsOf(0x44, 0), levelsOf(0x44, 0)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := modelServed(t, levelsBooting(t, ipmi, c.second, c.more...))
			l := lanOf(t, r)
			l.sets("levels", l.as(replayAccount, proto.PrivilegeAdministrator), 0, 24, levelsOf(0x23, 0)...)
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			if c.there != nil {
				l.wantLAN("there", l.operates(), map[uint8][]byte{24: c.there})
			}
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b1"}`)
			l.wantLAN("back", l.operates(), map[uint8][]byte{24: c.back})
		})
	}
}

// A login is held to the levels set where the family holds it to the limits of the suites, and nowhere else. A session that is
// open goes on.
func TestIPMISuiteLevelsHeld(t *testing.T) {
	t.Parallel()
	for name, held := range map[string]bool{"held": true, "only told": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := lanOf(t, modelServed(t, levelRig(t, "surface", machines.Replace(plainFamily, "defaults:\n",
				fmt.Sprintf("defaults:\n  ipmi: {cipherSuites: {value: [{id: 3}, {id: 17}, {id: 8, limit: user}], "+
					"from: manual}, suiteLimits: {value: %v, from: manual}}\n", held)))))
			open := l.as(replayAccount, proto.PrivilegeAdministrator)
			l.sets("none, an operator's, and over the limit of the third", open, 0, 24, levelsOf(0x30, 4)...)
			login := func(suite uint8, level proto.Privilege) error {
				_, err := l.c.Login(l.ctx, ipmiclient.Login{Suite: cipherSuite(suite), Role: rmcp.Role(0x10 | level),
					User: replayAccount.UserName, Password: replayAccount.Password})
				return err
			}
			for _, c := range []struct {
				suite uint8
				level proto.Privilege
				holds bool // where the levels are held to
			}{{3, proto.PrivilegeCallback, false}, {17, proto.PrivilegeOperator, true}, {17, proto.PrivilegeAdministrator, false},
				{8, proto.PrivilegeAdministrator, true}} {
				err := login(c.suite, c.level)
				if want := c.holds || !held; (err == nil) != want {
					t.Errorf("a login with suite %d at level %d: %v, want it to hold %v", c.suite, c.level, err, want)
				}
			}
			l.sets("a session from before", open, 0, 24, levelsOf(0x04, 0)...)
		})
	}
}
