// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"context"
	"fmt"
	"time"

	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/libhootl/qemu/devices/inband"
)

// ErrUntaken is a request over a KCS channel or the SSIF whose first byte the firmware never took: nothing on its side reads
// the channel, or takes the request at the SSIF's address.
var ErrUntaken = fmt.Errorf("%w: the firmware took no byte of the request", ErrStalled)

// AskOver sends rq over the KCS channel of that number, whatever channel the recipe names, or over the recipe's SSIF where it is
// 0. The firmware gets rq at most once, and has as long as patience to start its answer. Either way ends within patience and the
// bound of a message. It is the way to find which interface a firmware serves, where Ask keeps to the one the recipe gives the
// host. Its errors are those of Ask, ErrUntaken among them, with ErrNoKCS for a channel the emulator has not.
func (c *Controller) AskOver(ctx context.Context, channel int, patience time.Duration, rq ipmi.Request) (ipmi.Answer, error) {
	if channel == 0 && c.cfg.Recipe.SSIF == nil {
		return ipmi.Answer{Completion: CodeUnavailable}, ErrNoInband
	}
	return c.ask(ctx, rq, patience+messageBound(), func(ctx context.Context, r *run) (ipmi.Answer, error) {
		m := inband.Message{Request: rq, Patience: patience, Once: true}
		if channel == 0 {
			return c.overSSIF(ctx, r, m)
		}
		return c.overKCS(ctx, r, channel, m)
	})
}
