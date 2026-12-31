// SPDX-License-Identifier: BSD-3-Clause

package board

import (
	"slices"
	"testing"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

func TestVersionNumber(t *testing.T) {
	for _, c := range []struct {
		version string
		field   int
		want    byte
	}{{"1.2.3", 0, 1}, {"1.2.3", 2, 3}, {"1.2", 2, 0}, {"v1.2", 0, 0}, {"2.10-rc1", 1, 10}, {"257.1", 0, 0}, {"255.1", 0, 255},
		{"", 0, 0}, {"1..3", 1, 0}, {"0x10", 0, 0}} {
		if got := versionNumber(c.version, c.field); got != c.want {
			t.Errorf("versionNumber(%q, %d) = %d, want %d", c.version, c.field, got, c.want)
		}
	}
}

type fakeView map[statekey.Key]machine.Value

func (fakeView) Now() time.Time           { return time.Time{} }
func (fakeView) Seq() uint64              { return 0 }
func (fakeView) Alarms() []machine.Alarm  { return nil }
func (fakeView) Standing() []statekey.Key { return nil }
func (v fakeView) Value(k statekey.Key) (machine.Value, bool) {
	x, ok := v[k]
	return x, ok
}

func TestRegisterOf(t *testing.T) {
	valid := func(text string) machine.Value { return machine.Value{Text: text, Validity: machine.Valid} }
	version := platform.RecipeRegister{Reads: platform.ReadsVersion, Of: "bmc", Firmware: "image", Field: 1}
	for _, c := range []struct {
		name string
		reg  platform.RecipeRegister
		view fakeView
		want byte
	}{
		{"a version is the active slot's", version, fakeView{statekey.Slot("bmc", "image", statekey.Active): valid("1.7.3")}, 7},
		{"a version of another slot is not", version, fakeView{statekey.Slot("bmc", "image", statekey.Pending): valid("1.7.3")},
			0},
		{"a version that cannot be read is 0", version, fakeView{statekey.Slot("bmc", "image", statekey.Active): {
			Text: "1.7.3", Validity: machine.Unpowered}}, 0},
		{"presence of a dark part is 0", platform.RecipeRegister{Reads: platform.ReadsPresence, Of: "card1"},
			fakeView{statekey.Faulted("card1", statekey.FaultDark): valid("")}, 0},
		{"presence of a part nothing is said of is 1", platform.RecipeRegister{Reads: platform.ReadsPresence, Of: "card1"},
			fakeView{}, 1},
		{"power of a part that is turning off is 1", platform.RecipeRegister{Reads: platform.ReadsPower, Of: "host"},
			fakeView{statekey.Region("host", statekey.PowerRegion): valid(statekey.PoweringOff)}, 1},
		{"power of a part that is off is 0", platform.RecipeRegister{Reads: platform.ReadsPower, Of: "host"},
			fakeView{statekey.Region("host", statekey.PowerRegion): valid("off")}, 0},
	} {
		if got := registerOf(c.reg, c.view); got != c.want {
			t.Errorf("%s: read %d, want %d", c.name, got, c.want)
		}
	}
}

// toldPart records what it is told, in order.
type toldPart []string

func (p *toldPart) SetSilent(silent bool) {
	*p = append(*p, map[bool]string{true: "silent", false: "answers"}[silent])
}

// The firmware reads at any moment: a part that goes is silent before its values change, one that comes back has them first, and
// one that cannot hold them never answers.
func TestShowOrder(t *testing.T) {
	for name, c := range map[string]struct {
		silent, holds bool
		want          []string
	}{
		"goes":                {true, true, []string{"silent", "set"}},
		"comes back":          {false, true, []string{"set", "answers"}},
		"cannot hold the set": {false, false, []string{"set", "silent"}},
	} {
		var p toldPart
		show(&p, c.silent, func() bool { p = append(p, "set"); return c.holds })
		if !slices.Equal(p, c.want) {
			t.Errorf("a part that %s is told %q, want %q", name, p, c.want)
		}
	}
}
