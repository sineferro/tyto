// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/testing/ipmiclient"
)

// wantSilent checks that the node reads whatever l sends and answers none of it: a ping, an Open Session and a command in the
// session s, or the first two where s is nil. The node's hook tells that each was dropped, and then the console that nothing
// came.
func (l *lan) wantSilent(what string, s *ipmiclient.Session) {
	l.t.Helper()
	l.wantSilentAt(what, s, "ipmi-dropped")
}

// wantSilentAt is wantSilent where what comes is dropped at unit.
func (l *lan) wantSilentAt(what string, s *ipmiclient.Session, at string) {
	l.t.Helper()
	dropped := make(chan struct{}, 8)
	faulting(l.t, func(_ int, unit string) {
		if unit == at {
			dropped <- struct{}{}
		}
	})
	defer onCrashPoint(nil)
	type call struct {
		name string
		do   func() error
	}
	calls := []call{{"a ping", func() error { _, err := l.c.Ping(l.ctx); return err }},
		{"an Open Session", func() error {
			u, err := l.c.Setup(ipmiclient.Login{Suite: cipherSuite(17), Role: 0x14, User: replayAccount.UserName,
				Password: replayAccount.Password})
			if err == nil {
				_, err = u.Open(l.ctx)
			}
			return err
		}}}
	if s != nil {
		calls = append(calls, call{"a command of a session",
			func() error { _, err := s.Command(l.ctx, 0x06, 0x3d, 0); return err }})
	}
	for _, c := range calls {
		if err := l.unanswered(func() { nodetest.Within(l.t, dropped) }, c.do); err != ipmiclient.ErrSilent {
			l.t.Errorf("%s: %s ends %v, want no answer", what, c.name, err)
		}
	}
}
