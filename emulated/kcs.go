// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"context"
	"errors"

	"github.com/sineferro/libhootl/qemu/devices/ipmi"
)

// overKCS sends m over a KCS channel of r, and reads the answer.
func (c *Controller) overKCS(ctx context.Context, r *run, channel int, m ipmi.Message) ([]byte, error) {
	raw, err := (&ipmi.KCS{Monitor: r.client, Channel: channel, Clock: c.cfg.Clock}).Exchange(ctx, m)
	return raw, c.inbandError(r, err)
}

// inbandError is an error of an exchange over the KCS or the SSIF as Ask and AskOver tell of it.
func (c *Controller) inbandError(r *run, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ipmi.ErrNoChannel):
		return ErrNoKCS
	case errors.Is(err, ipmi.ErrRestarted):
		return ErrRestarted
	case errors.Is(err, ipmi.ErrNoRead):
		return ErrNoSSIF
	case errors.Is(err, ipmi.ErrRules), errors.Is(err, ipmi.ErrLength):
		return ErrBadAnswer
	}
	stalled := c.stalled(r)
	if errors.Is(stalled, ErrStalled) && errors.Is(err, ipmi.ErrUntaken) {
		return ErrUntaken
	}
	return stalled
}
