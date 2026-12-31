// SPDX-License-Identifier: BSD-3-Clause

package board

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/sineferro/libhootl/qemu/devices/i2c"
	"github.com/sineferro/libhootl/qemu/devices/pldm"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/emulated/cpld"
	"github.com/sineferro/tyto/machine"
)

// feed keeps the controller's parts at what the machine holds, until ctx ends: once at the start, and again after every batch
// of the machine's, of the machine the node runs at the time. A part answers from what was set on it, and so no part waits on
// the machine, a lock of the node's or the controller's monitor.
func (e *Controller) feed(ctx context.Context) {
	mo := e.node.Machine()
	view := mo.View()
	seq, host := view.Seq(), e.postOf(mo, view)
	e.push(ctx, mo)
	for {
		batches, more, whole := mo.Events(seq)
		for _, b := range batches {
			for _, ev := range b.Events {
				seq = max(seq, ev.Seq)
			}
		}
		if len(batches) > 0 || !whole {
			e.settle()
			e.push(ctx, mo)
			for _, b := range batches {
				e.post(ctx, mo, seq, host.next(b))
			}
		}
		if more == nil {
			// The machine has stopped: the node runs another where it moved, and none once it ends.
			if cur := e.node.Machine(); cur.Core != mo.Core {
				mo, view = cur, cur.View()
				was := host
				seq, host = view.Seq(), e.postOf(mo, view)
				e.settle() // a transition that ended on it before this was shown in no batch the feed reads
				e.push(ctx, mo)
				e.post(ctx, mo, seq, host.since(was, view)) // and nor was a state of POST that it came to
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
			e.report()
		}
	}
}

// load gives a CPLD the design of the slot's value v, in flash and in force.
func load(part *cpld.Port, v machine.Value) (usable bool) {
	usercode, ok := usercodeOf(v.Text)
	part.Load(usercode, v.Validity != machine.Failed)
	return ok
}

// supplies is the count of the times the component of got its power back.
func supplies(view machine.Instant, of string) string {
	v, _ := view.Value(statekey.Region(of, statekey.Supplies))
	return v.Text
}

// report tells the machine of each CPLD whose design in force is not the one the machine holds. It is an act, so that a word
// that meets a level move is told to the machine after it.
func (e *Controller) report() { e.node.Acting(func() { e.tell(e.node.Machine()) }) }

// tell is report to mo, the machine the node runs. It requires the operator's lock.
func (e *Controller) tell(mo Machine) {
	for i, x := range e.c.Parts() {
		part, ok := x.Device.(*cpld.Port)
		if !ok {
			continue
		}
		fact := mo.View()
		v, held := fact.Value(statekey.Slot(x.Of, x.Firmware, statekey.Active))
		usercode, valid := part.Running()
		if sameDesign(v, held, usercode, valid) {
			continue
		}
		found := machine.Found{Component: x.Of, Firmware: x.Firmware, Valid: valid}
		if valid {
			found.Version = fmt.Sprintf("%08x", usercode)
		}
		from := machine.Source{Kind: machine.Controller, ID: string(e.id)}
		if r := mo.Do(machine.Command{From: from, Act: found}); r.Outcome != machine.Applied {
			e.node.Log("the machine took no word of the CPLD design of %s: %s", x.Of, r.Outcome)
			continue
		}
		// The batch of this word is no other's write, though the part may have configured itself again before it is met.
		e.given[i].design = fmt.Sprint(mo.View().Value(statekey.Slot(x.Of, x.Firmware, statekey.Active)))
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
func (e *Controller) pushDesign(part *cpld.Port, x platform.RecipeI2C, view machine.Instant, was *image) {
	part.SetPresent(!absentOrDark(view, x.Of))
	v, held := view.Value(statekey.Slot(x.Of, x.Firmware, statekey.Active))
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
		e.node.Log("the version of the CPLD design of %s is no usercode: the part holds 0", x.Of)
	}
}

// pushCPLD gives the configuration port of a CPLD what the machine holds, and says whether the CPLD got its power back.
func (e *Controller) pushCPLD(part *cpld.Port, x platform.RecipeI2C, mo Machine, was *image) bool {
	view := mo.View()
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
func (e *Controller) silent(of string, view machine.Instant) bool {
	return slices.ContainsFunc(e.recipe.I2C, func(x platform.RecipeI2C) bool {
		if x.Kind != platform.PartCPLDConfig || x.Of != of {
			return false
		}
		v, ok := view.Value(statekey.Slot(x.Of, x.Firmware, statekey.Active))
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
// flash. An EEPROM is given its FRU only where the machine's changed, so that the firmware's own writes to it are kept until
// then, and what the part cannot hold is said once, not at each batch.
func (e *Controller) push(ctx context.Context, mo Machine) {
	view := mo.View()
	e.pushLines(mo, view)
	e.pushVolts(view)
	cycled := false
	for i, x := range e.c.Parts() {
		switch part := x.Device.(type) {
		case *i2c.Sensor:
			v, ok := view.Value(statekey.Quantity(x.Signal))
			c, err := strconv.ParseFloat(v.Text, 64)
			dark := !ok || v.Validity != machine.Valid || err != nil || math.IsNaN(c)
			show(part, dark, func() bool { part.Set(c); return true })
		case *i2c.EEPROM:
			e.pushFRU(ctx, mo, part, x.RecipeI2C, &e.given[i])
		case *i2c.Registers:
			var regs [256]byte
			for _, g := range x.Registers {
				regs[g.At] = registerOf(g, view)
			}
			show(part, x.Of != "" && e.silent(x.Of, view), func() bool { part.Set(regs); return true })
		case *i2c.PMBus:
			state, present := powerOf(x.RecipeI2C, view)
			show(part, !present, func() bool { part.Set(state); return true })
		case *pldm.Device:
			part.Changed()
		case *cpld.Port:
			cycled = e.pushCPLD(part, x.RecipeI2C, mo, &e.given[i]) || cycled
		}
	}
	if cycled {
		e.report()
	}
	partsFed(view.Seq())
}

// show gives a part its values by set, and has it answer the firmware or be silent. The firmware reads at any moment, so a part
// that is to be silent is so before set, and one that is to answer does so after it. One that cannot hold its values, for which
// set gives false, is silent. It returns what set does.
func show(part interface{ SetSilent(silent bool) }, silent bool, set func() bool) bool {
	if silent {
		part.SetSilent(true)
	}
	fits := set()
	if !silent {
		part.SetSilent(!fits)
	}
	return fits
}

// powerOf is what a PMBus part shows of the component it is, and whether it is there: present and powered as the registers of a
// CPLD read it, and each reading its signal.
func powerOf(x platform.RecipeI2C, view machine.Instant) (i2c.PMBusState, bool) {
	s := i2c.PMBusState{
		On: registerOf(platform.RecipeRegister{Reads: platform.ReadsPower, Of: x.Of}, view) == 1,
	}
	for r, key := range emulated.Readings {
		v, ok := view.Value(statekey.Quantity(x.Signals[key]))
		n, err := strconv.ParseFloat(v.Text, 64)
		s.Value[r], s.Valid[r] = n, ok && v.Validity == machine.Valid && err == nil
	}
	return s, registerOf(platform.RecipeRegister{Reads: platform.ReadsPresence, Of: x.Of}, view) == 1
}

// pushFRU gives an EEPROM the FRU device it holds where it changed. The controller goes on with its recipe at a level whose set
// may serve no device of the id, or one the part cannot hold: the part is not there then.
func (e *Controller) pushFRU(ctx context.Context, mo Machine, part *i2c.EEPROM, x platform.RecipeI2C, was *image) {
	if !mo.Platform.Sets[string(answerer.BMC)].IPMI.ServesFRU(*x.FRU) {
		if !was.unserved {
			*was = image{unserved: true}
			part.SetSilent(true)
			e.node.Log("the FRU device %d of the BMC's EEPROM is not served at this level: the part is not there", *x.FRU)
		}
		return
	}
	got := e.node.Sim().IPMITable(ctx, nil).Device(*x.FRU)
	if !was.unserved && bytes.Equal(got, was.bytes) {
		return
	}
	*was = image{bytes: got}
	if !show(part, got == nil, func() bool { return part.Set(got) }) {
		e.node.Log("the FRU device %d of the BMC is of %d bytes, which its EEPROM of %d bytes cannot hold", *x.FRU, len(got),
			x.Size)
	}
}

// absentOrDark says whether the machine holds the component as out, or without its light.
func absentOrDark(view machine.Instant, component string) bool {
	_, absent := view.Value(statekey.Faulted(component, statekey.FaultAbsent))
	_, dark := view.Value(statekey.Faulted(component, statekey.FaultDark))
	return absent || dark
}

// registerOf is the byte a register of a CPLD reads: of the part, its presence; of a part or computer, 1 where it has power; of
// firmware, a number of its version.
func registerOf(g platform.RecipeRegister, view machine.Instant) byte {
	switch g.Reads {
	case platform.ReadsPresence:
		if absentOrDark(view, g.Of) {
			return 0
		}
		return 1
	case platform.ReadsPower:
		if v, ok := view.Value(statekey.Region(g.Of, statekey.PowerRegion)); ok && v.Validity == machine.Valid &&
			(v.Text == statekey.PowerOn || v.Text == statekey.PoweringOff) {
			return 1
		}
		return 0
	}
	v, ok := view.Value(statekey.Slot(g.Of, g.Firmware, statekey.Active))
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
