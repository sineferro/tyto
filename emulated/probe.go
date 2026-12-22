// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"encoding/json"
	"errors"

	"github.com/sineferro/tyto/machine/vm/qmp"
)

var (
	// ErrNoPin is a pin the emulated machine has not.
	ErrNoPin = errors.New("emulated: the machine has no such pin")
	// ErrIdle is a question of the machine while none runs or its monitor is not up.
	ErrIdle = errors.New("emulated: no emulator runs")
)

// Pin reads the level of the pin of that name of the GPIO controller of the machine that runs now, and says how many resets
// its monitor had told of before the answer, so that a caller can tell a level read across one.
func (c *Controller) Pin(name string) (level bool, resets uint64, err error) {
	client := c.monitor(false)
	if client == nil {
		return false, 0, ErrIdle
	}
	v, resets, err := client.Query("qom-get", map[string]any{"path": gpioPath, "property": name}, resetName)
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

// Resets is how many resets the monitor of the run launched last has told of.
func (c *Controller) Resets() int {
	client := c.monitor(true)
	if client == nil {
		return 0
	}
	return int(client.Seen(resetName)) //nolint:gosec // a count of events read, far below the bound
}

func (c *Controller) monitor(last bool) *qmp.Client {
	c.mu.Lock()
	defer c.mu.Unlock()
	r := c.cur
	if last {
		r = c.last
	}
	if r == nil {
		return nil
	}
	return r.client
}

// Untrace turns off the trace of I2C starts that nothing answered in the machine that runs now.
func (c *Controller) Untrace() error {
	client := c.monitor(false)
	if client == nil {
		return ErrIdle
	}
	return client.Run("trace-event-set-state", map[string]any{"name": UnansweredEvent, "enable": false})
}
