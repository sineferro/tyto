// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import "github.com/sineferro/tyto/testing/ipmiclient"

// wantSilent is nodetest's of a node whose hook tells that each datagram was dropped.
func (l *lan) wantSilent(what string, s *ipmiclient.Session) {
	l.T.Helper()
	l.wantSilentAt(what, s, "ipmi-dropped")
}

// wantSilentAt is wantSilent where what comes is dropped at unit.
func (l *lan) wantSilentAt(what string, s *ipmiclient.Session, at string) {
	l.T.Helper()
	dropped := make(chan struct{}, 8)
	faulting(l.T, func(_ int, unit string) {
		if unit == at {
			dropped <- struct{}{}
		}
	})
	defer onCrashPoint(nil)
	l.WantSilent(what, s, dropped)
}
