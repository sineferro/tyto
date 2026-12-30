// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sineferro/libhootl/net/rmcp"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/controller/update"
)

// A write takes its turn behind the one under way: one whose life ends as it waits is not taken, and one that the turn comes
// to once the controller is down is not either.
func TestIPMIWriteWaits(t *testing.T) {
	for what, c := range map[string]struct {
		by   string // what lets go of the controller
		ends bool
		want error
	}{
		"its life ends":             {ends: true, want: ipmitable.ErrEnded},
		"the controller boots then": {by: controller.ByControllerReset, want: ipmitable.ErrEnded},
		"the controller goes on":    {},
	} {
		t.Run(what, func(t *testing.T) {
			w := ipmiRig(t)
			waits := make(chan struct{}, 1)
			defer controller.OnWriteWait(func() { waits <- struct{}{} })()
			ctx, end := context.WithCancel(t.Context())
			defer end()
			release := w.sim.Hold()
			wrote := make(chan error, 1)
			go func() { wrote <- w.sim.IPMITable(ctx, func() error { return nil }).Enable(viewerID, false) }()
			got := func() {
				t.Helper()
				select {
				case err := <-wrote:
					wantIs(t, "the write", err, c.want)
				case <-time.After(failsafe):
					t.Fatal("the write never ends")
				}
			}
			select {
			case <-waits:
			case <-time.After(failsafe):
				t.Fatal("the write does not wait")
			}
			if c.ends {
				end()
				got()
				release(c.by)
			} else {
				release(c.by)
				got()
			}
			if enabled := w.entry(viewerID).Enabled; enabled != (c.want != nil) {
				t.Errorf("the account is enabled: %v", enabled)
			}
		})
	}
}

// An update that locks writes locks those of the channel and of serial over LAN, and leaves the accounts to be
// written, as over Redfish.
func TestIPMIUpdateLock(t *testing.T) {
	ss := sessionsFrom([]byte("seed-ipmi"), configured, families[0].rules)
	is := controller.IPMISettings{Levels: levelsA, Channel: channelA, SOL: &solA}
	for _, locks := range []bool{false, true} {
		t.Run(fmt.Sprintf("its lock %v", locks), func(t *testing.T) {
			cfg := phased()
			cfg.Busy = "busy"
			cfg.Refusals["busy"] = update.Refusal{Now: &profile.Refusal{Status: 409, Form: profile.Redfish,
				Message: "ResourceInUse"}}
			cfg.Phases.LockWrites = locks
			f := flashRigOn(t, tagged(), cfg, controller.WithManager(managerAt),
				controller.WithSessions(ss), controller.WithIPMI(is))
			set := func() error {
				return f.table().SetChannel(func(a, _ *ipmitable.ChannelAccess) bool {
					a.Limit = rmcp.PrivilegeUser
					return false
				})
			}
			serial := func() error { return f.table().SetSOL(func(*ipmitable.SOLSettings) error { return nil }) }
			f.push(pushURI, imgGood)
			f.wantRun(t, "in the verify", update.RunRunning, update.PhaseVerify)
			want := error(nil)
			if locks {
				want = ipmitable.ErrBusy
			}
			wantIs(t, "the channel set in the verify", set(), want)
			wantIs(t, "serial over LAN set in the verify", serial(), want)
			testkit.Must(t, f.table().SetPassword(viewerID, "pw-under-01", false))
			f.after(verifyFor)
			f.wantRun(t, "in the apply", update.RunRunning, update.PhaseApply)
			f.applyDone("v2")
			f.settles(t, update.RunRunning, update.PhaseActivate)
			testkit.Must(t, errors.Join(set(), serial()))
		})
	}
}
