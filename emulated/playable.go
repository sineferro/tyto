// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"fmt"
	"math"
	"regexp"

	"github.com/sineferro/libhootl/qemu/devices/i2c"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/emulated/cpld"
	"github.com/sineferro/tyto/emulated/ffs"
)

// RecipeError is what a recipe asks and tyto cannot do: its place, and why in fixed words.
type RecipeError struct{ At, Why string }

func (e *RecipeError) Error() string { return e.At + ": " + e.Why }

// Unwrap is ErrSettings.
func (e *RecipeError) Unwrap() error { return ErrSettings }

const (
	formatFFS = "ffs" // the layout of a part's flash that is written

	// The layout of a real-time clock that clockWords writes and parseRTC reads, and the bytes its registers take.
	layoutTwoCounter = "two-counter"
	clockSpan        = 20
)

// Readings are the names that a recipe has for what a PMBus part measures.
var Readings = [i2c.Readings]string{i2c.VIN: "vin", i2c.VOUT: "vout", i2c.IOUT: "iout", i2c.PIN: "pin", i2c.TEMP: "temp"}

// linePin is the name of a pin of the GPIO controller at gpioPath.
var linePin = regexp.MustCompile(`^gpio([A-Z]|A[A-C])[0-7]$`)

// Playable refuses the first thing of the recipe r, whose place in its file is at, that tyto cannot do. The recipe holds to
// the rules of its file already.
func Playable(at string, r *platform.Recipe) error {
	for i, s := range r.Storage {
		if s.Holds == nil {
			continue
		}
		if key, why := unheld(*s.Holds, s.Size); key != "" {
			return &RecipeError{fmt.Sprintf("%s/storage/%d/%s", at, i, key), why}
		}
	}
	if r.ESPI != nil && r.ESPI.Flash != nil {
		if key, why := unheld(r.ESPI.Flash.Holds, r.ESPI.Flash.Size); key != "" {
			return &RecipeError{at + "/espi/flash/" + key, why}
		}
	}
	for _, k := range r.LineKeys() {
		if !linePin.MatchString(r.Lines[k].Pin) {
			return &RecipeError{at + "/lines/" + k + "/pin", "a pin that tyto does not drive"}
		}
	}
	if _, ok := uartSerial(r); !ok && r.Console != "" {
		return &RecipeError{at + "/console", "a port that tyto does not join, or that of the firmware's own console"}
	}
	for i, x := range r.I2C {
		if key, why := unplayed(x); why != "" {
			return &RecipeError{fmt.Sprintf("%s/i2c/%d/%s", at, i, key), why}
		}
	}
	switch k := r.Clock; {
	case k == nil:
	case k.RTC != layoutTwoCounter:
		return &RecipeError{at + "/clock/rtc", "a layout of registers that tyto does not write"}
	case k.At > math.MaxUint32-clockSpan+1:
		return &RecipeError{at + "/clock/at", "an address without room for the layout's registers after it"}
	}
	return nil
}

// unheld is the first key of a part's flash that tyto cannot write an image for, and why, none where it can.
func unheld(h platform.RecipeHolds, size platform.Size) (key, why string) {
	switch {
	case h.Format != formatFFS:
		return "holds/format", "a format that tyto does not write"
	case !ffs.Fits(int64(size)):
		return "size", "a size that no image of the format fits"
	}
	return "", ""
}

// unplayed is the first key of the part x that tyto cannot play, and why, none where it can.
func unplayed(x platform.RecipeI2C) (key, why string) {
	switch x.Kind {
	case platform.PartClock:
		if !i2c.HasClock(x.Chip) {
			return "chip", "a clock chip that tyto does not play"
		}
	case platform.PartCPLDConfig:
		if !cpld.Has(x.Chip) {
			return "chip", "a CPLD that tyto does not play"
		}
	case platform.PartPMBus:
		shunt, ok := i2c.HasPMBus(x.Chip)
		switch {
		case !ok:
			return "chip", "a power part that tyto does not play"
		case shunt && x.Shunt == 0:
			return "shunt", "a chip that takes the board's shunt, without it"
		case !shunt && x.Shunt != 0:
			return "shunt", "a key that the chip does not take"
		}
		for _, r := range Readings {
			if _, ok := x.Signals[r]; !ok {
				return "signals/" + r, "a reading of the chip without its signal"
			}
		}
		if len(x.Signals) != len(Readings) {
			return "signals", "a reading that the chip does not have"
		}
	}
	return "", ""
}
