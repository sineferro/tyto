// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"context"
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/internal/nodeclock"
	"github.com/sineferro/tyto/internal/qemu"
)

// redialMillis is how long the emulator waits before it connects a link's socket again once it was closed.
const redialMillis = "100"

// acceptPause is how long a link's socket rests after an accept that failed, as one does while descriptors are short.
const acceptPause = 100 * time.Millisecond

// linkSocket is where the controller listens for the emulator's stream of link k.
func linkSocket(dir string, k int) string { return filepath.Join(dir, "link"+strconv.Itoa(k)+".sock") }

// forwardSocket is where the emulator forwards the serving port's TCP service at port from, other than HTTPS's.
func forwardSocket(dir string, port int) string {
	return filepath.Join(dir, strconv.Itoa(port)+".sock")
}

// served says whether link k is served by one of serve.
func served(serve []func(context.Context, net.Conn), k int) bool {
	return k < len(serve) && serve[k] != nil
}

// linkArgs are the emulator's arguments that lead the connections of the firmware to the peer of link k into the
// controller's socket: the character device, and what the link's network takes of it.
func linkArgs(l platform.RecipeLink, dir string, k int) (chardev []string, netdev string, err error) {
	path := linkSocket(dir, k)
	if len(path) > maxSocket {
		return nil, "", ErrSocketPath
	}
	id := "link" + strconv.Itoa(k)
	return []string{"-chardev", "socket,id=" + id + ",path=" + qemu.Quote(path) + ",reconnect-ms=" + redialMillis},
		",guestfwd=tcp:" + l.Peer + ":" + strconv.Itoa(l.Port) + "-chardev:" + id, nil
}

// listenLinks listens on the socket of each link that is served, before any emulator runs, and serves their streams
// until Close. The directory's lock is held, so that a socket found there is one left behind.
func (c *Controller) listenLinks() error {
	for k := range c.cfg.Recipe.Links {
		if !served(c.cfg.Links, k) {
			continue
		}
		path := linkSocket(c.cfg.Directory, k)
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return ErrDirectory
		}
		ln, err := new(net.ListenConfig).Listen(context.Background(), "unix", path)
		if err != nil {
			return ErrDirectory
		}
		if len(c.links) == 0 {
			c.logLine("a link carries all the firmware's connections to its peer over one stream: one connection at a time")
		}
		c.links = append(c.links, ln)
		c.wg.Add(1)
		go c.acceptLink(ln, k)
	}
	return nil
}

func (c *Controller) closeLinks() {
	for _, ln := range c.links {
		_ = ln.Close()
	}
}

// acceptLink serves the streams of link k one at a time: the emulator makes one, and makes it again once it is closed.
func (c *Controller) acceptLink(ln net.Listener, k int) {
	defer c.wg.Done()
	for {
		conn, err := ln.Accept()
		if errors.Is(err, net.ErrClosed) {
			return // by Close or by a failed Open
		}
		if err != nil {
			if nodeclock.Wait(c.quitCtx, c.cfg.Clock, acceptPause) != nil {
				return
			}
			continue
		}
		c.serveLink(conn, k)
	}
}

// serveLink hands conn to what serves link k for as long as the run lasts that it came in: a stream of no run, such as
// that of the proof's launch, is dropped.
func (c *Controller) serveLink(conn net.Conn, k int) {
	defer conn.Close()
	c.mu.Lock()
	if c.cur == nil || c.closed {
		c.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(c.cur.ctx)
	c.streams[k] = cancel
	c.mu.Unlock()
	defer cancel()
	defer context.AfterFunc(ctx, func() { _ = conn.Close() })()
	c.cfg.Links[k](ctx, conn)
}

// cutLinks ends the streams under way, as a reset of the firmware does: the emulator keeps its stream across one, which
// would hand the firmware that starts the rest of what the one before had begun. A reset of a run no longer current, told
// late, has no stream to end.
func (c *Controller) cutLinks(r *run) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if r != c.cur {
		return
	}
	for _, cancel := range c.streams {
		cancel()
	}
}
