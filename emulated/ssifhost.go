// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"context"
	"errors"
	"net"
	"path/filepath"

	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/libhootl/qemu/devices/inband"
)

const ssifSocket = "ssif.sock"

// ssifLink is the host's end of the SSIF for a run.
type ssifLink struct {
	run  *run
	host *inband.SSIF
}

// ssifConn is a connection that the end of the run closes. The run lets go of it once it is closed: a host dials again after
// each exchange that failed.
type ssifConn struct {
	net.Conn
	release func() bool
}

func (c ssifConn) Close() error {
	c.release()
	return c.Conn.Close()
}

// newSSIFHost is a host whose connection to the bus ends with the run at the latest.
func (c *Controller) newSSIFHost(r *run) *inband.SSIF {
	return &inband.SSIF{
		Address: byte(c.cfg.Recipe.SSIF.Address), //nolint:gosec // 0x08 to 0x77, as the file is checked
		Clock:   c.cfg.Clock,
		Monitor: r.client,
		Dial: func(ctx context.Context) (net.Conn, error) {
			conn, err := new(net.Dialer).DialContext(ctx, "unix", filepath.Join(c.cfg.Directory, ssifSocket))
			if err != nil {
				return nil, err
			}
			return ssifConn{conn, context.AfterFunc(r.ctx, func() { conn.Close() })}, nil
		},
	}
}

// overSSIF sends m over the SSIF and reads the answer. It is called in the in-band turn.
func (c *Controller) overSSIF(ctx context.Context, r *run, m inband.Message) (ipmi.Answer, error) {
	if c.ssif == nil || c.ssif.run != r {
		c.ssif = &ssifLink{r, c.newSSIFHost(r)}
	}
	restarts := r.client.Seen(resetName)
	answer, err := c.ssif.host.Exchange(ctx, m)
	if errors.Is(err, inband.ErrNoRead) && (!r.noSSIF || r.noSSIFIn != restarts) {
		r.noSSIF, r.noSSIFIn = true, restarts
		c.logLine("the firmware refuses IPMI over SMBus: no request is sent to it")
	}
	return answer, c.inbandError(r, err)
}
