// SPDX-License-Identifier: BSD-3-Clause

package serve

import "github.com/sineferro/tyto/node/nodetest"

// The shared helpers, under the names the tests use.
const (
	adminSecret = nodetest.AdminSecret
	failsafe    = nodetest.Failsafe
	sessionsAt  = nodetest.SessionsAt
)

type (
	answers       = nodetest.Answers
	guardedBuffer = nodetest.GuardedBuffer
)

var (
	epoch         = nodetest.Epoch
	replayAccount = nodetest.ReplayAccount

	adminRead   = nodetest.AdminRead
	captured200 = nodetest.Captured200
	getWith     = nodetest.GetWith
	leaves      = nodetest.Leaves
	loginAt     = nodetest.LoginAt
	loginJSON   = nodetest.LoginJSON
	rootDump    = nodetest.RootDump
	writeAt     = nodetest.WriteAt
)
