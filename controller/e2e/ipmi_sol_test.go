// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/libhootl/files/jsonwalk"
	"github.com/sineferro/libhootl/net/rmcp"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/machine"
)

// solA is how the controller of solRig serves serial over LAN until that is set, and solB another way.
var (
	solA = ipmitable.SOLSettings{Enabled: true, Level: rmcp.PrivilegeUser, Accumulate: 1, Threshold: 2, Retries: 3,
		RetryInterval: 4}
	solB = ipmitable.SOLSettings{Level: rmcp.PrivilegeAdministrator, Accumulate: 5, Threshold: 6, Retries: 7, RetryInterval: 8}
)

func solRig(t *testing.T) *wrig {
	t.Helper()
	ss := sessionsFrom([]byte("seed-ipmi"), slices.Clone(configured), families[0].rules)
	is := controller.IPMISettings{Levels: levelsA, Channel: channelA, SOL: &solA, Chassis: controller.Chassis{Computer: "host"}}
	return writeRigOn(t, families[0], acctTree(acctMap, acctRoles, roomy), controller.WithSessions(ss), controller.WithIPMI(is))
}

func (w *wrig) wantSOL(what string, want ipmitable.SOLSettings) {
	w.t.Helper()
	if got := w.table().SOL(); got != want {
		w.t.Errorf("%s: %+v, want %+v", what, got, want)
	}
}

func (w *wrig) setSOL(to ipmitable.SOLSettings) {
	w.t.Helper()
	testkit.Must(w.t, w.table().SetSOL(func(s *ipmitable.SOLSettings) error { *s = to; return nil }))
}

// What is set of serial over LAN is kept, but for the mark that it is being set, which is of the controller's life and of the
// boot of the system.
func TestIPMISerial(t *testing.T) {
	marked := solB
	marked.InProgress = true
	t.Run("one that is refused changes nothing", func(t *testing.T) {
		w, why := solRig(t), errors.New("why")
		wantIs(t, "a change", w.table().SetSOL(func(s *ipmitable.SOLSettings) error { *s = solB; return why }), why)
		w.wantSOL("after it", solA)
	})
	t.Run("in lockdown", func(t *testing.T) {
		w := solRig(t)
		w.sim.Lockdown(true)
		wantIs(t, "a change", w.table().SetSOL(func(*ipmitable.SOLSettings) error { return nil }), ipmitable.ErrState)
		wantIs(t, "an access", w.table().SetSOLAccess(viewerID, false), ipmitable.ErrState)
	})
	t.Run("a reset of the controller", func(t *testing.T) {
		w := solRig(t)
		w.setSOL(marked)
		w.wantSOL("before it", marked)
		w.sim.Reset()
		w.after(bootPause)
		w.wantSOL("after it", solB)
	})
	t.Run("a reset of the system", func(t *testing.T) {
		w := solRig(t)
		w.setSOL(marked)
		w.m.Publish(machine.Command{From: machine.Source{Kind: machine.Operator}, Act: machine.Power{Computer: "host"}},
			machine.Change{Key: statekey.Region("host", statekey.Resets), Value: ok("1")})
		w.wantSOL("after it", solB)
	})
	t.Run("a factory default", func(t *testing.T) {
		w := solRig(t)
		w.setSOL(solB)
		testkit.Must(t, w.table().SetSOLAccess(adminID, false))
		w.sim.FactoryDefault()
		w.after(bootPause)
		w.wantSOL("after it", solA)
		if w.entry(adminID).NoSOL || w.sim.Save().SOL != nil {
			t.Error("what was set is kept")
		}
	})
	t.Run("a restore", func(t *testing.T) {
		w := solRig(t)
		w.enrolled("made", "pw-made-0123", "Operator")
		plain, _ := snapshotted(t, w.sim.Save())
		w.setSOL(ipmitable.SOLSettings{InProgress: true, Enabled: true, Level: solA.Level, Accumulate: 1, Threshold: 2,
			Retries: 3, RetryInterval: 4})
		if text, _ := snapshotted(t, w.sim.Save()); text != plain || strings.Contains(text, "OL") {
			t.Errorf("with the mark alone set it saves %s", text)
		}
		w.setSOL(marked)
		for _, id := range []uint8{adminID, freeID} {
			testkit.Must(t, w.table().SetSOLAccess(id, false))
		}
		testkit.Must(t, w.sim.Restore(w.sim.Save()))
		w.wantSOL("restored to what it had", solB)
		text, read := snapshotted(t, w.sim.Save())
		next := solRig(t)
		testkit.Must(t, next.sim.Restore(read))
		next.wantSOL("of a snapshot", solB)
		if !next.entry(adminID).NoSOL || !next.entry(freeID).NoSOL || next.entry(viewerID).NoSOL {
			t.Errorf("of a snapshot the users are %+v", next.table().Users())
		}
		testkit.Must(t, next.sim.Restore(solRig(t).sim.Save()))
		next.wantSOL("of one where nothing was set", solA)
		const form = `"ipmiSOL":{"enabled":false,"level":4,"accumulate":5,"threshold":6,"retries":7,"retryInterval":8}`
		if !strings.Contains(text, form) {
			t.Fatalf("the state holds no %s: %s", form, text)
		}
		for _, bad := range []string{`"ipmiSOL":null`, `"ipmiSOL":{"enabled":false}`, strings.Replace(form, "5", "256", 1),
			strings.Replace(form, "false", "0", 1)} {
			if _, err := controller.ReadDurable(jsonwalk.New([]byte(strings.Replace(text, form, bad, 1))), 0, 0, 0); err == nil {
				t.Errorf("%s is read", bad)
			}
		}
		read.SOL.Threshold = 0
		wantIs(t, "settings that none may have", next.sim.Restore(read), controller.ErrDurable)
	})
	t.Run("a controller without it", func(t *testing.T) {
		w := ipmiRig(t)
		wantIs(t, "a change", w.table().SetSOL(func(*ipmitable.SOLSettings) error { return nil }), ipmitable.ErrState)
		w.wantSOL("what it has", ipmitable.SOLSettings{})
		d := w.sim.Save()
		d.SOL = &solB
		wantIs(t, "a restore of it", w.sim.Restore(d), controller.ErrDurable)
		if w.sim.Fit(d).SOL != nil || solRig(t).sim.Fit(d).SOL == nil {
			t.Error("what fits one controller is what the other takes")
		}
	})
}
