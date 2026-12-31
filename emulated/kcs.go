// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"context"
	"errors"

	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/libhootl/qemu/devices/inband"
)

// overKCS sends m over a KCS channel of r, and reads the answer.
func (c *Controller) overKCS(ctx context.Context, r *run, channel int, m inband.Message) (ipmi.Answer, error) {
	answer, err := (&inband.KCS{Monitor: r.client, Channel: channel, Clock: c.cfg.Clock}).Exchange(ctx, m)
	return answer, c.inbandError(r, err)
}

// inbandError is an error of an exchange over the KCS or the SSIF as Ask and AskOver tell of it.
func (c *Controller) inbandError(r *run, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, inband.ErrNoChannel):
		return ErrNoKCS
	case errors.Is(err, inband.ErrRestarted):
		return ErrRestarted
	case errors.Is(err, inband.ErrNoRead):
		return ErrNoSSIF
	case errors.Is(err, inband.ErrRules), errors.Is(err, inband.ErrLength):
		return ErrBadAnswer
	}
	stalled := c.stalled(r)
	if errors.Is(stalled, ErrStalled) && errors.Is(err, inband.ErrUntaken) {
		return ErrUntaken
	}
	return stalled
}
