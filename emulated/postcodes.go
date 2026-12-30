// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/qemu/qmp"
)

const (
	// postWait is how long a code waits for the firmware to take it and those before it, from when the host wrote it.
	postWait = 5 * time.Second
	// maxPosts is the most that waits for the firmware, past which the oldest is dropped.
	maxPosts = 256
	// postPoll is how often the port is looked at while the firmware has not taken a byte; the first look is at once.
	postPoll = 10 * time.Millisecond
	// lpcPath is the device of the emulated SoC that has the port.
	lpcPath = "/machine/soc/lpc"
)

// snoops are the properties of the LPC device's snoop channels: a write is a byte that the host writes to the port, and a read
// is 1 while the firmware has not taken the last one. The firmware reads the channels at one interrupt, so that a byte that
// comes while either is unread could be lost.
var snoops = [...]string{"snoop0", "snoop1"}

// Posted is what the host's POST did, in this order: a boot began, it wrote codes to its port, and it came to rest, as at its
// end, where it hangs, or as the host was reset or lost its power.
type Posted struct {
	Begins bool
	Codes  []byte
	Rests  bool
}

// Post gives what the host's POST did to a firmware that watches its port, and never waits. A code that comes while no emulator
// runs is lost, as is one that waits as the firmware resets, and one that it does not take in time. Those of a boot that it did
// not take in time are counted in the log, once a boot.
func (c *Controller) Post(p Posted) {
	if !c.cfg.Recipe.PostCodes {
		return
	}
	c.mu.Lock()
	r := c.cur
	c.mu.Unlock()
	if r != nil {
		r.posts.put(p, c.cfg.Clock.Now().Add(postWait))
	}
}

// posts is what waits for the firmware of one run.
type posts struct {
	mu   sync.Mutex
	all  []post
	lost int // the codes dropped for want of room since the last take
	wake chan struct{}
}

// post is one byte with the time it is dropped at, or a boot's begin or rest.
type post struct {
	what postKind
	code byte
	by   time.Time
}

type postKind int

const (
	postCode postKind = iota
	postBegins
	postRests
)

func (q *posts) put(p Posted, by time.Time) {
	q.mu.Lock()
	if p.Begins {
		q.all = append(q.all, post{what: postBegins})
	}
	for _, b := range p.Codes {
		q.all = append(q.all, post{code: b, by: by})
	}
	if p.Rests {
		q.all = append(q.all, post{what: postRests})
	}
	past := max(len(q.all)-maxPosts, 0)
	for _, x := range q.all[:past] {
		if x.what == postCode {
			q.lost++
		}
	}
	q.all = slices.Delete(q.all, 0, past)
	q.mu.Unlock()
	signal(q.wake)
}

// take is the next that waits, and how many codes before it found no room.
func (q *posts) take() (next post, lost int, ok bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.all) == 0 {
		return post{}, 0, false
	}
	next, lost = q.all[0], q.lost
	q.all, q.lost = q.all[1:], 0
	return next, lost, true
}

// drop loses what waits, as a reset of the firmware does.
func (q *posts) drop() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.all, q.lost = nil, 0
}

// writePosts gives the firmware of r what waits for it until r ends, one byte at a time.
func (c *Controller) writePosts(r *run) {
	switch _, err := c.portTaken(r); {
	case errors.Is(err, qmp.ErrRefused):
		if !c.portless {
			c.portless = true
			c.logLine("the emulator has no port for the host's POST codes, which the recipe names: the firmware is given none")
		}
		return
	case err != nil:
		return
	}
	untaken, said := 0, false
	say := func() {
		if untaken > 0 && !said {
			said = true
			c.logLine(fmt.Sprintf("POST codes of the host that the firmware did not take within %v, in one boot: %d", postWait,
				untaken))
		}
	}
	for {
		select {
		case <-r.posts.wake:
		case <-r.ctx.Done():
			return
		}
		for {
			p, lost, ok := r.posts.take()
			if !ok {
				break
			}
			untaken += lost
			switch p.what {
			case postBegins:
				say()
				untaken, said = 0, false
			case postRests:
				say()
			case postCode:
				c.SettleComputer(r.ctx) // no host writes a code before its chipset lets it out of its reset
				taken, err := c.writePost(r, p)
				if errors.Is(err, qmp.ErrRefused) {
					c.logLine("the emulator refused a POST code of the host: the firmware is given no more until " +
						"the emulator starts again")
				}
				if err != nil { // else the monitor broke, by which the emulator ends or is lost
					return
				}
				if !taken {
					untaken++
				}
			}
		}
	}
}

// writePost writes the byte of p once the firmware has taken those before it, and says whether it took this one in time.
func (c *Controller) writePost(r *run, p post) (bool, error) {
	if free, err := c.awaitPort(r, p.by); err != nil || !free {
		return false, err
	}
	args := map[string]any{"path": lpcPath, "property": snoops[0], "value": p.code}
	if err := r.client.Run(r.ctx, "qom-set", args); err != nil {
		return false, err
	}
	return c.awaitPort(r, p.by)
}

// awaitPort looks until the firmware has taken every byte, or by has passed, and says which.
func (c *Controller) awaitPort(r *run, by time.Time) (bool, error) {
	for {
		taken, err := c.portTaken(r)
		if taken || err != nil || !c.cfg.Clock.Now().Before(by) {
			return taken, err
		}
		if err := clock.Wait(r.ctx, c.cfg.Clock, postPoll); err != nil {
			return false, err
		}
	}
}

// portTaken says whether the firmware has taken every byte written to the port.
func (c *Controller) portTaken(r *run) (bool, error) {
	for _, name := range snoops {
		v, err := r.client.Query(r.ctx, "qom-get", map[string]any{"path": lpcPath, "property": name})
		if err != nil {
			return false, err
		}
		var unread uint8
		if json.Unmarshal(v, &unread) != nil {
			return false, qmp.ErrRefused
		}
		if unread != 0 {
			return false, nil
		}
	}
	return true, nil
}
