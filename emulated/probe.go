// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/sineferro/libhootl/qemu/qmp"
)

var (
	// ErrNoPin is a pin the emulated machine has not.
	ErrNoPin = errors.New("emulated: the machine has no such pin")
	// ErrIdle is a question of the machine while none runs or its monitor is not up.
	ErrIdle = errors.New("emulated: no emulator runs")
	// ErrBadWord is a read of memory whose answer is not one word.
	ErrBadWord = errors.New("emulated: the monitor's answer is not a word of memory")
)

// Pin reads the level of the pin of that name of the GPIO controller of the machine that runs now, and says how many resets
// its monitor had told of before the answer, so that a caller can tell a level read across one.
func (c *Controller) Pin(name string) (level bool, resets uint64, err error) {
	r := c.monitored()
	if r == nil {
		return false, 0, ErrIdle
	}
	v, resets, err := r.client.QueryCounting(r.ctx, "qom-get", map[string]any{"path": gpioPath, "property": name}, resetName)
	switch {
	case errors.Is(err, qmp.ErrRefused):
		return false, resets, ErrNoPin
	case err != nil:
		return false, resets, err
	case json.Unmarshal(v, &level) != nil:
		return false, resets, ErrNoPin
	}
	return level, resets, nil
}

// Word reads the 32-bit word at the physical address of the machine that runs now, as its processor would, and says how many
// resets its monitor had told of before the answer. A device's register read so is read as the firmware reads it.
func (c *Controller) Word(at uint32) (word uint32, resets uint64, err error) {
	r := c.monitored()
	if r == nil {
		return 0, 0, ErrIdle
	}
	answer, resets, err := r.client.QueryCounting(r.ctx, "human-monitor-command",
		map[string]any{"command-line": fmt.Sprintf("xp /1wx %#x", at)}, resetName)
	if err != nil {
		return 0, resets, err
	}
	var text string
	if len(answer) > maxReading || json.Unmarshal(answer, &text) != nil {
		return 0, resets, ErrBadWord
	}
	_, rest, _ := strings.Cut(text, ": ")
	fields := strings.Fields(rest)
	if len(fields) != 1 {
		return 0, resets, ErrBadWord
	}
	n, perr := strconv.ParseUint(fields[0], 0, 32)
	if perr != nil {
		return 0, resets, ErrBadWord
	}
	return uint32(n), resets, nil
}

// Restarts is how many resets the firmware has made of itself in the run launched last, those of the runs it was started
// over from included.
func (c *Controller) Restarts() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.last == nil {
		return 0
	}
	return c.last.restarts
}

// monitored is the run that is under way, nil where none is or its monitor is not up yet.
func (c *Controller) monitored() *run {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cur == nil || c.cur.client == nil {
		return nil
	}
	return c.cur
}

// Untrace turns off the trace of I2C starts that nothing answered in the machine that runs now.
func (c *Controller) Untrace() error {
	r := c.monitored()
	if r == nil {
		return ErrIdle
	}
	return r.client.Run(r.ctx, "trace-event-set-state", map[string]any{"name": UnansweredEvent, "enable": false})
}
