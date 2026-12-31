// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"errors"
	"fmt"
	"maps"
	"math"

	"github.com/sineferro/libhootl/qemu/qmp"
)

// ErrNoADC is the failure of Open where the emulator refuses an analog input that the recipe names, or the reference of one.
var ErrNoADC = errors.New("emulated: the emulator cannot be given an analog input that the recipe names")

// SetVolts says what each signal of volts holds, for the inputs of the converter that the recipe has on it. It never waits
// for the emulator: the run's goroutine sets the inputs that changed.
func (c *Controller) SetVolts(volts map[string]float64) {
	c.lm.Lock()
	changed := !maps.Equal(c.volts, volts)
	c.volts = maps.Clone(volts)
	c.lm.Unlock()
	if changed {
		signal(c.nudgeVolts)
	}
}

// analog is the converter's inputs of one run. The emulator keeps what is set across a reset of the board, so an input is set
// again only where it changed.
type analog struct {
	c   *Controller
	r   *run
	set map[string]uint32 // by the property's place, the microvolts it was last set to
}

// refer sets the references of the engines, which no signal moves.
func (a *analog) refer() error {
	for _, x := range a.c.cfg.Recipe.ADC {
		if x.Reference != nil {
			if err := a.put(x.Engine, "vref", *x.Reference); err != nil {
				return err
			}
		}
	}
	return nil
}

// follow sets each input that is not at what its signal holds now.
func (a *analog) follow() error {
	a.c.lm.Lock()
	volts := a.c.volts
	a.c.lm.Unlock()
	for _, x := range a.c.cfg.Recipe.ADC {
		for _, in := range x.Channels {
			v := volts[in.Signal]
			if in.Ratio != nil {
				v *= *in.Ratio
			}
			if err := a.put(x.Engine, fmt.Sprintf("adci[%d]", in.Channel), v); err != nil {
				return err
			}
		}
	}
	return nil
}

func (a *analog) put(engine int, property string, volts float64) error {
	path := fmt.Sprintf("/machine/soc/adc/engine[%d]", engine)
	micro := uint32(min(max(math.Round(volts*1e6), 0), math.MaxUint32))
	if was, ok := a.set[path+property]; ok && was == micro {
		return nil
	}
	args := map[string]any{"path": path, "property": property, "value": micro}
	if err := a.r.client.Run(a.r.ctx, "qom-set", args); err != nil {
		return err
	}
	a.set[path+property] = micro
	return nil
}

// newAnalog is the converter of r with its references and inputs set, nil where the recipe names no input.
func (c *Controller) newAnalog(r *run) (*analog, error) {
	if len(c.cfg.Recipe.ADC) == 0 {
		return nil, nil
	}
	a := &analog{c: c, r: r, set: map[string]uint32{}}
	err := a.refer()
	if err == nil {
		err = a.follow()
	}
	if errors.Is(err, qmp.ErrRefused) {
		err = ErrNoADC
	}
	return a, err
}

// keepVolts keeps the inputs of a at what their signals hold until its run ends.
func (c *Controller) keepVolts(a *analog) {
	for {
		select {
		case <-c.nudgeVolts:
		case <-a.r.ctx.Done():
			return
		}
		if a.follow() != nil {
			return // the monitor broke, by which the emulator ends or is lost: it took each input before
		}
	}
}
