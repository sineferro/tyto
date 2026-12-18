// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"context"
	"testing"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/controllertest"
	"github.com/sineferro/tyto/internal/wire"
)

func TestHold(t *testing.T) {
	t.Run("a held controller answers nothing, a write and a login included, then boots or answers as freed", func(t *testing.T) {
		for _, by := range []string{controller.ByAC, ""} {
			w := writeRigOn(t, families[0], tagged(), controller.WithManager(managerAt))
			token, _ := w.login(admin)
			release := w.sim.Hold()
			w.wantDown("a read while held", w.do("GET", sys1, "", basicFor(admin)))
			w.wantDown("a write while held", w.write("PATCH", syslog, `{"EnableSyslog":true}`))
			w.wantDown("a reset of the manager while held", w.write("POST", managerResetAt, `{"ResetType":"ForceRestart"}`))
			w.wantDown("a login while held", w.do("POST", sessionsPath, loginBody(admin)))
			w.wantStore("after the requests while held")
			w.wantNoCommand("after the requests while held")
			release(by)
			if by == "" {
				w.wantReads("released with no reboot", token)
				continue
			}
			w.wantDown("a read as it boots", w.do("GET", sys1, "", basicFor(admin)))
			w.wantNotReady("a write as it boots", w.write("PATCH", syslog, `{"EnableSyslog":true}`))
			w.after(bootPause)
			if got := w.do("GET", sys1, "", bearing(token)); got.Status != 401 {
				t.Errorf("the token from before the reboot = %d, want 401", got.Status)
			}
		}
	})
	t.Run("a write waiting its turn as a hold begins is not taken, by store or machine; one under way lands", func(t *testing.T) {
		const late = `{"ResetType":"ForceRestart"}`
		writeWaits, holdWaits := make(chan struct{}, 1), make(chan struct{}, 1)
		defer controller.OnWriteWait(func() { writeWaits <- struct{}{} })()
		defer controller.OnWait(func() { holdWaits <- struct{}{} })()
		var (
			sim      *controller.Sim
			queued   = make(chan controller.Answer, 1)
			released = make(chan func(string), 1)
			first    = true
		)
		owns := func(p string) bool {
			if p == syslog && first {
				first = false
				go func() {
					queued <- sim.Do(context.Background(), &controller.Request{Method: "POST", Path: managerResetAt,
						Header: []wire.Header{basicFor(admin)}, Body: []byte(late), Write: handed(t, late)})
				}()
				<-writeWaits
				go func() { released <- sim.Hold() }()
				<-holdWaits
			}
			return false
		}
		spy := relaySpy{Controller: controllertest.New(func(context.Context, controllertest.Seen) controller.Answer {
			return controller.Answer{Status: 200}
		})}
		w := writeRigOn(t, families[0], tagged(), controller.WithManager(managerAt), relaying(owns, spy))
		sim = w.sim
		w.wantDone("the write under way", w.write("PATCH", syslog, `{"SyslogServer":"first"}`))
		w.wantDown("the write that waited", <-queued)
		release := <-released
		w.wantStore("once held", kept(syslog, "/SyslogServer", `"first"`))
		w.wantNoCommand("once held")
		release("")
	})
}
