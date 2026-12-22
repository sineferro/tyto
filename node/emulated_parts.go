// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"bytes"
	"context"
	"strconv"
	"strings"

	"github.com/sineferro/tyto/emulated/endpoint"
	"github.com/sineferro/tyto/emulated/i2c"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/platform/answerer"
)

// feed keeps the controller's parts at what the machine holds, until ctx ends: once at the start, and again after every batch
// of the machine's, of the machine the node runs at the time. A part answers from what was set on it, and so no part waits on
// the machine, a lock of the node's or the controller's monitor.
func (e *emulatedBMC) feed(ctx context.Context) {
	n := e.n
	mo := n.modelNow()
	seq := mo.m.View().Seq()
	fed := make([]image, len(e.i2c))
	e.push(ctx, mo, fed)
	for {
		batches, more, whole := mo.m.Events(seq)
		for _, b := range batches {
			for _, ev := range b.Events {
				seq = max(seq, ev.Seq)
			}
		}
		if len(batches) > 0 || !whole {
			e.settle()
			e.push(ctx, mo, fed)
		}
		if more == nil {
			// The machine has stopped: the node runs another where it moved, and none once it ends.
			if cur := n.modelNow(); cur != mo {
				mo, seq = cur, cur.m.View().Seq()
				e.push(ctx, mo, fed)
				continue
			}
			<-ctx.Done()
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-more:
		}
	}
}

// image is what an EEPROM was last given: the FRU device, and whether the level it was given at serves none of its id.
type image struct {
	bytes    []byte
	unserved bool
}

// push sets each part to what the machine holds now. fed is what each EEPROM was last given, so that the firmware's own writes
// to it are kept until the machine's FRU changes, and what the part cannot hold is said once, not at each batch.
func (e *emulatedBMC) push(ctx context.Context, mo *model, fed []image) {
	view := mo.m.View()
	e.pushLines(mo, view)
	parts := e.c.Parts()
	for i, x := range e.i2c {
		switch part := parts[i].(type) {
		case *i2c.Sensor:
			v, ok := view.Value(machine.Quantity(x.Signal))
			c, err := strconv.ParseFloat(v.Text, 64)
			part.Set(c, ok && v.Validity == machine.Valid && err == nil)
		case *i2c.EEPROM:
			e.pushFRU(ctx, mo, part, x, &fed[i])
		case *i2c.CPLD:
			var regs [256]byte
			for _, g := range x.Registers {
				regs[g.At] = registerOf(g, view)
			}
			part.Set(regs)
		case *i2c.PMBus:
			part.Set(powerOf(x, view))
		case *endpoint.Endpoint:
			part.Changed()
		}
	}
	partsFed(view.Seq())
}

// powerReadings are the keys of a PMBus part's signals, as the readings of the part are.
var powerReadings = [i2c.Readings]string{i2c.VIN: "vin", i2c.VOUT: "vout", i2c.IOUT: "iout", i2c.PIN: "pin", i2c.TEMP: "temp"}

// powerOf is what a PMBus part shows of the component it is: present and powered as the registers of a CPLD read it, and each
// reading its signal.
func powerOf(x platform.RecipeI2C, view machine.Instant) i2c.PMBusState {
	s := i2c.PMBusState{
		Present: registerOf(platform.RecipeRegister{Reads: platform.ReadsPresence, Of: x.Of}, view) == 1,
		On:      registerOf(platform.RecipeRegister{Reads: platform.ReadsPower, Of: x.Of}, view) == 1,
	}
	for r, key := range powerReadings {
		v, ok := view.Value(machine.Quantity(x.Signals[key]))
		n, err := strconv.ParseFloat(v.Text, 64)
		s.Value[r], s.Valid[r] = n, ok && v.Validity == machine.Valid && err == nil
	}
	return s
}

// pushFRU gives an EEPROM the FRU device it holds where it changed. The controller goes on with its recipe at a level whose set
// may serve no device of the id: the part is not there then.
func (e *emulatedBMC) pushFRU(ctx context.Context, mo *model, part *i2c.EEPROM, x platform.RecipeI2C, was *image) {
	if !mo.pl.Sets[string(answerer.BMC)].IPMI.ServesFRU(*x.FRU) {
		if !was.unserved {
			*was = image{unserved: true}
			part.Set(nil)
			e.n.log("the FRU device %d of the BMC's EEPROM is not served at this level: the part is not there", *x.FRU)
		}
		return
	}
	got := e.n.current().IPMITable(ctx, nil).Device(*x.FRU)
	if !was.unserved && bytes.Equal(got, was.bytes) {
		return
	}
	*was = image{bytes: got}
	if !part.Set(got) {
		e.n.log("the FRU device %d of the BMC is of %d bytes, which its EEPROM of %d bytes cannot hold", *x.FRU, len(got), x.Size)
	}
}

// registerOf is the byte a register of a CPLD reads: of the part, its presence; of a part or computer, 1 where it has power; of
// firmware, a number of its version.
func registerOf(g platform.RecipeRegister, view machine.Instant) byte {
	switch g.Reads {
	case platform.ReadsPresence:
		for _, fault := range []string{machine.FaultAbsent, machine.FaultDark} {
			if _, gone := view.Value(machine.Faulted(g.Of, fault)); gone {
				return 0
			}
		}
		return 1
	case platform.ReadsPower:
		if v, ok := view.Value(machine.Region(g.Of, machine.PowerRegion)); ok && v.Validity == machine.Valid &&
			(v.Text == machine.PowerOn || v.Text == machine.PoweringOff) {
			return 1
		}
		return 0
	}
	v, ok := view.Value(machine.Slot(g.Of, g.Firmware, machine.Active))
	if !ok || v.Validity != machine.Valid {
		return 0
	}
	return versionNumber(v.Text, g.Field)
}

// versionNumber is the field-th of the dotted numbers of a version, counted from 0, from the digits that begin it; 0 where
// there is none or it is over 255.
func versionNumber(version string, field int) byte {
	fields := strings.Split(version, ".")
	if field >= len(fields) {
		return 0
	}
	digits := fields[field]
	if end := strings.IndexFunc(digits, func(r rune) bool { return r < '0' || r > '9' }); end >= 0 {
		digits = digits[:end]
	}
	if n, err := strconv.Atoi(digits); err == nil && n <= 255 {
		return byte(n) //nolint:gosec // within a byte
	}
	return 0
}
