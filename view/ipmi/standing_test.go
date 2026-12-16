// SPDX-License-Identifier: BSD-3-Clause

package ipmi_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/testing/ipmiclient"
	view "github.com/sineferro/tyto/view/ipmi"
)

func TestStanding(t *testing.T) {
	// raised is a rig with a session of root's at the level of an administrator, and one of oper's.
	raised := func(t *testing.T) (*rig, *ipmiclient.Client, *ipmiclient.Session, *ipmiclient.Session) {
		t.Helper()
		r := serving(t, view.Config{})
		c := r.console(1)
		s, other := r.login(c, as("root")), r.login(c, asking(0x13, as("oper")))
		if _, err := s.SetPrivilege(r.ctx, administrator); err != nil {
			t.Fatal(err)
		}
		return r, c, s, other
	}
	limited := func(r *rig, name string, level ipmi.Privilege) {
		u := r.users.users[name]
		u.Limit = level
		r.users.users[name] = u
	}
	t.Run("a session whose user stands no more ends at the next datagram, whoever sends it", func(t *testing.T) {
		r, _, s, other := raised(t)
		r.users.access["root"] = view.AccessDisabled
		r.works(other)
		r.holds(1, 0)
		delete(r.users.access, "root")
		_, err := s.Command(r.ctx, probes, uint8(callback))
		wantErr(t, "a command in a session that has ended", err, ipmiclient.ErrSilent)
	})
	t.Run("the place of a session that ends is free for the login under way", func(t *testing.T) {
		r := serving(t, view.Config{Sessions: 1})
		r.login(r.console(1), as("root"))
		limited(r, "root", 0)
		r.works(r.login(r.console(2), asking(0x13, as("oper"))))
	})
	t.Run("a session's level falls with its user's limit, and stays there when that rises again", func(t *testing.T) {
		r, _, s, _ := raised(t)
		limited(r, "root", operator)
		_, err := s.Command(r.ctx, probes, uint8(administrator))
		wantErr(t, "a command above the limit", err, code(0xd4))
		if _, err := s.Command(r.ctx, probes, uint8(operator)); err != nil {
			t.Errorf("a command at the limit: %v", err)
		}
		limited(r, "root", administrator)
		_, err = s.Command(r.ctx, probes, uint8(administrator))
		wantErr(t, "a command above the level it fell to", err, code(0xd4))
		_, err = s.SetPrivilege(r.ctx, administrator)
		wantErr(t, "a raise above the limit it fell to", err, code(0x81))
	})
	t.Run("a limit over the session's level leaves it there", func(t *testing.T) {
		r := serving(t, view.Config{})
		s := r.login(r.console(1), as("root"))
		limited(r, "root", operator)
		_, err := s.Command(r.ctx, probes, uint8(operator))
		wantErr(t, "a command above the level of the session", err, code(0xd4))
		if at, err := s.SetPrivilege(r.ctx, operator); err != nil || at != operator {
			t.Errorf("a raise to the limit: %d, %v", at, err)
		}
	})
	t.Run("the accounts may end every session as they are asked", func(t *testing.T) {
		r, c, _, _ := raised(t)
		r.users.onStanding = func() { r.engine.End() }
		if _, err := c.Ping(r.ctx); err != nil {
			t.Error(err)
		}
		r.holds(0, 0)
	})
}

func TestRan(t *testing.T) {
	var ran []view.Ran
	var r *rig
	r = serving(t, view.Config{Channel: 5, Ran: func(q view.Ran) {
		ran = append(ran, q)
		r.engine.Counts() // it holds no lock of the engine's
	}})
	start := r.clk.Now()
	c := r.console(1)
	s := r.login(c, as("root"))
	if _, err := c.Ping(r.ctx); err != nil {
		t.Fatal(err)
	}
	if len(ran) != 0 {
		t.Errorf("a login and a ping are told of as %+v", ran)
	}
	r.clk.Advance(time.Second)
	for _, call := range []struct {
		do   func() error
		want error
	}{
		{func() error { _, err := s.SetPrivilege(r.ctx, administrator); return err }, nil},
		{func() error { _, err := s.Command(r.ctx, probes, uint8(administrator), 1, 2, 3); return err }, nil},
		{func() error { _, err := s.Command(r.ctx, probes, uint8(oem)); return err }, code(0xd4)},
		{func() error { _, err := c.Command(r.ctx, 0x0a, 0x11, 1, 2); return err }, code(0xc1)},
		{func() error { _, err := c.LegacyCommand(r.ctx, 0x0a, 0x11); return err }, code(0xc1)},
	} {
		wantErr(t, "a request", call.do(), call.want)
	}
	if len(ran) != 5 {
		t.Fatalf("five requests are told of as %+v", ran)
	}
	id, at := s.ID, start.Add(time.Second)
	want := []view.Ran{
		{Channel: 5, Session: id, Level: user, Command: view.Command{NetFn: app, Number: setLevel}, Length: 1, At: at},
		{Channel: 5, Session: id, Level: administrator, Command: view.Command{NetFn: probes, Number: 4}, Length: 3, At: at},
		{Channel: 5, Session: id, Level: administrator, Command: view.Command{NetFn: probes, Number: 5}, Code: 0xd4, At: at},
		{Channel: 5, Command: view.Command{NetFn: 0x0a, Number: 0x11}, Code: 0xc1, Length: 2, At: at},
		{Channel: 5, Command: view.Command{NetFn: 0x0a, Number: 0x11}, Code: 0xc1, At: at},
	}
	if !slices.Equal(ran, want) {
		t.Errorf("told of %+v, want %+v", ran, want)
	}
	r.engine.End()
	_, err := s.Command(r.ctx, probes, uint8(callback))
	wantErr(t, "a command of a session that has ended", err, ipmiclient.ErrSilent)
	if len(ran) != 5 {
		t.Errorf("a datagram that is dropped is told of as %+v", ran[5:])
	}
}
