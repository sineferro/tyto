// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package cpld

// seams is what a test waits on of a configuration port.
type seams struct {
	pages   int
	reached chan struct{}
}

// Reached is closed once pages pages of configuration are written since the last erase, for a test to cut a programmer's
// run among them. A later call takes the place of one that still waits.
func (c *Port) Reached(pages int) <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seams = seams{pages, make(chan struct{})}
	ch := c.seams.reached
	c.hookWritten()
	return ch
}

// hookWritten requires mu held.
func (c *Port) hookWritten() {
	if c.seams.reached != nil && c.flash.written >= c.seams.pages {
		close(c.seams.reached)
		c.seams.reached = nil
	}
}
