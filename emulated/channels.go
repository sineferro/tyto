// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"
)

// ErrUntaken is a request over a KCS channel whose first byte the firmware never took: nothing on its side reads the channel.
var ErrUntaken = fmt.Errorf("%w: the firmware took no byte of the request", ErrStalled)

// AskOver sends rq once over the KCS channel kcs, whatever channel the recipe names, or over the recipe's SSIF where kcs is
// 0, and waits as long as patience for the start of the answer; it takes no step to recover a message that failed. It is the
// way to find which interface a firmware serves, where Ask keeps to the one the recipe gives the host. Its errors are those
// of Ask, ErrUntaken among them, with ErrNoKCS for a channel the emulator has not.
func (c *Controller) AskOver(ctx context.Context, kcs int, patience time.Duration, rq Request) (Reply, error) {
	if kcs == 0 && c.cfg.Recipe.SSIF == nil {
		return Reply{Code: CodeUnavailable}, ErrNoInband
	}
	return c.ask(ctx, rq, patience+messageBound, func(ctx context.Context, r *run, body []byte) ([]byte, error) {
		if kcs == 0 {
			return c.ssifExchange(ctx, r, body)
		}
		h := &kcsHost{c: c, r: r, chn: strconv.Itoa(kcs), seen: r.client.Seen(resetName), patience: patience}
		raw, err := h.exchange(ctx, body)
		if errors.Is(err, ErrStalled) && !h.took {
			err = ErrUntaken
		}
		return raw, err
	})
}
