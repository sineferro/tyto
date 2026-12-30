// SPDX-License-Identifier: BSD-3-Clause

package controllertest

import (
	"crypto/tls"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/tyto/controller"
)

// Idle does nothing of what a view asks of a controller beside its answers. A test's own controller embeds it and writes what
// the test is about.
type Idle struct{}

func (Idle) Streams(string, string) (int64, bool)                   { return 0, false }
func (Idle) Delay(*controller.Request) (time.Duration, clock.Clock) { return 0, nil }
func (Idle) Certificate() *tls.Certificate                          { return nil }
func (Idle) Down() bool                                             { return false }
func (Idle) Taken(*controller.Request, int)                         {}
func (Idle) Failure(string, int) controller.Answer                  { return controller.Answer{} }
func (Idle) Expire(*controller.Request)                             {}
