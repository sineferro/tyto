// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"bytes"
	"context"
	"fmt"
	"slices"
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
	fed := e.given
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
				e.settle() // a transition that ended on it before this was shown in no batch the feed reads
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
		case <-e.c.Reconfigured():
			e.report(mo, fed)
		}
	}
}

// restore runs install, which makes a snapshot the state of the machine of mo, and gives the parts that state: what waits
// in them belongs to the state left behind. Nothing of it takes force, and no CPLD configures itself anew. The snapshot
// holds no flash of a part's, so a configuration port's is the design restored, and what a flash the BMC writes holds is
// taken as read. It requires opmu held.
func (e *emulatedBMC) restore(mo *model, install func() (map[string]darkState, error)) (map[string]darkState, error) {
	// Held so that the feed neither acts on the restored state before the parts have it, nor gives a word of before after it.
	e.cpld.Lock()
	defer e.cpld.Unlock()
	dark, err := install()
	if err != nil {
		return nil, err
	}
	e.owed.Store(false)
	e.c.DiscardHeld()
	view := mo.m.View()
	for i, x := range e.i2c {
		switch part := e.c.Parts()[i].(type) {
		case *endpoint.Endpoint:
			part.Discard()
		case *i2c.CPLDConfig:
			v, held := view.Value(machine.Slot(x.Of, x.Firmware, machine.Active))
			load(part, v)
			e.given[i].design, e.given[i].supplies = fmt.Sprint(v, held), supplies(view, x.Of)
		}
	}
	return dark, nil
}

// load gives a CPLD the design of the slot's value v, in flash and in force.
func load(part *i2c.CPLDConfig, v machine.Value) (usable bool) {
	usercode, ok := usercodeOf(v.Text)
	part.Load(usercode, v.Validity != machine.Failed)
	return ok
}

// supplies is the count of the times the component of got its power back.
func supplies(view machine.Instant, of string) string {
	v, _ := view.Value(machine.Region(of, machine.Supplies))
	return v.Text
}

// report tells the machine of each CPLD whose design in force is not the one the machine holds.
func (e *emulatedBMC) report(mo *model, fed []image) {
	e.cpld.Lock()
	defer e.cpld.Unlock()
	for i, x := range e.i2c {
		part, ok := e.c.Parts()[i].(*i2c.CPLDConfig)
		if !ok {
			continue
		}
		fact := mo.m.View()
		v, held := fact.Value(machine.Slot(x.Of, x.Firmware, machine.Active))
		usercode, valid := part.Running()
		if sameDesign(v, held, usercode, valid) {
			continue
		}
		found := machine.Found{Component: x.Of, Firmware: x.Firmware, Valid: valid}
		if valid {
			found.Version = fmt.Sprintf("%08x", usercode)
		}
		from := machine.Source{Kind: machine.Controller, ID: string(e.id)}
		if r := mo.m.Do(machine.Command{From: from, Act: found}); r.Outcome != machine.Applied {
			e.n.log("the machine took no word of the CPLD design of %s: %s", x.Of, r.Outcome)
			continue
		}
		// The batch of this word is no other's write, though the part may have configured itself again before it is met.
		fed[i].design = fmt.Sprint(mo.m.View().Value(machine.Slot(x.Of, x.Firmware, machine.Active)))
	}
}

// sameDesign is whether the slot's value v, where held, is what a CPLD with this design in force would make it.
func sameDesign(v machine.Value, held bool, usercode uint32, valid bool) bool {
	failed := held && v.Validity == machine.Failed
	if !valid {
		return failed
	}
	was, _ := usercodeOf(v.Text)
	return !failed && was == usercode
}

// usercodeOf is the usercode a version names, and false where it names none.
func usercodeOf(version string) (uint32, bool) {
	n, err := strconv.ParseUint(version, 16, 32)
	if err != nil || len(version) > 8 {
		return 0, false
	}
	return uint32(n), true
}

// pushDesign gives a CPLD the design the machine holds where that changed and is not what the part runs, as when the node
// starts or another writes the slot.
func (e *emulatedBMC) pushDesign(part *i2c.CPLDConfig, x platform.RecipeI2C, view machine.Instant, was *image) {
	gone := false
	for _, fault := range []string{machine.FaultAbsent, machine.FaultDark} {
		if _, ok := view.Value(machine.Faulted(x.Of, fault)); ok {
			gone = true
		}
	}
	part.SetPresent(!gone)
	v, held := view.Value(machine.Slot(x.Of, x.Firmware, machine.Active))
	fact := fmt.Sprint(v, held)
	if fact == was.design {
		return
	}
	was.design = fact
	// The part's own word to the machine is no other's write: its flash may hold what is not yet in force.
	if usercode, valid := part.Running(); sameDesign(v, held, usercode, valid) {
		return
	}
	if !load(part, v) && held {
		e.n.log("the version of the CPLD design of %s is no usercode: the part holds 0", x.Of)
	}
}

// pushCPLD gives the configuration port of a CPLD what the machine holds, and says whether the CPLD got its power back.
func (e *emulatedBMC) pushCPLD(part *i2c.CPLDConfig, x platform.RecipeI2C, mo *model, was *image) bool {
	e.cpld.Lock()
	defer e.cpld.Unlock()
	view := mo.m.View() // under the lock: one from before a restore would undo it
	e.pushDesign(part, x, view, was)
	now := supplies(view, x.Of)
	if now == was.supplies {
		return false
	}
	was.supplies = now
	part.PowerCycle()
	return true
}

// silent is whether the CPLD of part has no design in force, by what the machine holds.
func (e *emulatedBMC) silent(of string, view machine.Instant) bool {
	return slices.ContainsFunc(e.i2c, func(x platform.RecipeI2C) bool {
		if x.Kind != platform.PartCPLDConfig || x.Of != of {
			return false
		}
		v, ok := view.Value(machine.Slot(x.Of, x.Firmware, machine.Active))
		return ok && v.Validity == machine.Failed
	})
}

// image is what an EEPROM was last given: the FRU device, and whether the level it was given at serves none of its id; and
// of a CPLD's configuration port, the machine's fact of its design and of the times it got power, as last seen.
type image struct {
	bytes    []byte
	unserved bool
	design   string
	supplies string
}

// push sets each part to what the machine holds now, and has a CPLD that got its power back since configure itself from its
// flash. fed is what each EEPROM was last given, so that the firmware's own writes
// to it are kept until the machine's FRU changes, and what the part cannot hold is said once, not at each batch.
func (e *emulatedBMC) push(ctx context.Context, mo *model, fed []image) {
	view := mo.m.View()
	e.pushLines(mo, view)
	parts := e.c.Parts()
	cycled := false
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
			part.SetSilent(x.Of != "" && e.silent(x.Of, view))
		case *i2c.PMBus:
			part.Set(powerOf(x, view))
		case *endpoint.Endpoint:
			part.Changed()
		case *i2c.CPLDConfig:
			cycled = e.pushCPLD(part, x, mo, &fed[i]) || cycled
		}
	}
	if cycled {
		e.report(mo, fed)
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
// may serve no device of the id, or one the part cannot hold: the part is not there then.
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
		part.Set(nil)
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
