// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"maps"
	"slices"
	"sync"

	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/machine"
)

// channel is how the IPMI channel may be used: what is in force, and what a reset of a system or of the controller, or a
// system's power going, puts in force again. It looks for one as it is asked, and nothing else does.
type channel struct {
	m         machine.Machine
	computers []string // the systems

	mu           sync.Mutex
	stated       ipmi.ChannelAccess
	active, kept ipmi.ChannelAccess
	set          bool // kept was written, so that it outlasts stated
	// As sync last found them: the controller's life, and each computer's count of resets.
	life   uint64
	resets []string
}

func newChannel(m machine.Machine, systems map[string]string, stated ipmi.ChannelAccess) *channel {
	return &channel{m: m, stated: stated, active: stated, kept: stated,
		computers: slices.Sorted(maps.Values(systems))}
}

// sync puts kept in force again where the controller or a system was reset, or a system's power went, since it was last
// called. It requires c.mu held.
func (c *channel) sync(life uint64) {
	snap := c.m.View()
	resets := make([]string, len(c.computers))
	for i, computer := range c.computers {
		v, _ := snap.Value(machine.Region(computer, machine.Resets))
		resets[i] = v.Text
	}
	if life != c.life || !slices.Equal(c.resets, resets) {
		c.active = c.kept
	}
	c.life, c.resets = life, resets
}

// access is the zero access, which no channel has, where there is none.
func (c *channel) access(life uint64) (active, kept ipmi.ChannelAccess) {
	if c == nil {
		return active, kept
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sync(life)
	return c.active, c.kept
}

// change has f change the two, which says whether it wrote the one that is kept.
func (c *channel) change(life uint64, f func(active, kept *ipmi.ChannelAccess) bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sync(life)
	if f(&c.active, &c.kept) {
		c.set = true
	}
}

// held is what was set to outlast a reset, nil for nothing, as a controller that serves no IPMI has it too.
func (c *channel) held() *ipmi.ChannelAccess {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.set {
		return nil
	}
	kept := c.kept
	return &kept
}

// check takes what held gave.
func (c *channel) check(kept *ipmi.ChannelAccess) error {
	if kept != nil && (c == nil || !kept.Valid()) {
		return ErrDurable
	}
	return nil
}

// restore puts kept in force, or what was stated where it is nil.
func (c *channel) restore(kept *ipmi.ChannelAccess) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.kept, c.set = c.stated, kept != nil
	if c.set {
		c.kept = *kept
	}
	c.active = c.kept
}
