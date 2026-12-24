// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/fw"
)

const (
	gpuApplying = machine.Key("gpu1.fw.applying")
	gpuDark     = machine.Key("f:gpu1.dark")
	gpuFallback = machine.Key("f:gpu1.fallback")
	fruApplying = machine.Key("fru1.fw.applying")
)

var (
	gpuVBIOSActive   = machine.Slot("gpu1", "vbios", machine.Active)
	gpuVBIOSPending  = machine.Slot("gpu1", "vbios", machine.Pending)
	gpuVBIOSApplying = machine.Slot("gpu1", "vbios", machine.Applying)
	gpuSerialKey     = machine.Serial("gpu1")
)

// flashRules are the rules of the flash rig's gpu: its firmware fw and vbios both stated, with the outcome o. The gpu
// takes its power from the host, so the host's power-off and resets reach it.
func flashRules(o platform.FirmwareRule) *platform.Hardware {
	hw := slotHardware()
	const p = "propagate"
	hw.Statechart["gpu1"] = chart("host", nil, map[string]string{"power-off": p, "host-reset": p, "dc-cycle": p}, nil)
	gpu := hw.Components["gpu1"]
	gpu.Firmware = []string{"fw", "vbios"}
	hw.Components["gpu1"] = gpu
	o.RealisedBy = fw.ACCycle
	hw.FirmwareRules["gpu.fw"] = o
	hw.FirmwareRules["gpu.vbios"] = platform.FirmwareRule{RealisedBy: fw.ACCycle}
	return hw
}

func flashState() map[machine.Key]machine.Value {
	s := slotState()
	s[gpuVBIOSActive] = valid("v1")
	s[gpuSerialKey] = valid("S1")
	return s
}

func flashRig(t testing.TB, o platform.FirmwareRule) (*machine.Core, *clock.Driven) {
	t.Helper()
	return driven(t, rigOpts{hw: flashRules(o), state: flashState()})
}

func flash(from machine.Source, part, version string, d time.Duration) machine.Command {
	return flashes(from, image(part, "fw", version, d))
}

func image(part, firmware, version string, d time.Duration) machine.FlashImage {
	return machine.FlashImage{Component: part, Firmware: firmware, Version: version, For: d}
}

func flashes(from machine.Source, images ...machine.FlashImage) machine.Command {
	return cmd(from, machine.Flash{Images: images})
}

func finishes(part string) machine.Command {
	return cmd(sched, machine.Flash{Images: []machine.FlashImage{{Component: part}}})
}

func cutAC() machine.Command { return cmd(operator, machine.Feed{Feed: "feed-a"}) }

func restoreAC() machine.Command { return cmd(operator, machine.Feed{Feed: "feed-a", On: true}) }

func gone(k machine.Key) machine.Change { return machine.Change{Key: k, Gone: true} }

// wantNo requires every key to be held by no one.
func wantNo(t testing.TB, m machine.Machine, keys ...machine.Key) {
	t.Helper()
	for k := range read(m.View(), keys...) {
		t.Errorf("%s is held", k)
	}
}

func TestFlashRuns(t *testing.T) {
	t.Run("T-MODEL-359", func(t *testing.T) {
		t.Run("an image is applying for its time, then pending, and the realising reset activates it", func(t *testing.T) {
			m, clk := flashRig(t, platform.FirmwareRule{})
			seq := m.View().Seq()
			mustDo(t, m, flash(bmc, "gpu1", "2", 10*time.Second), machine.Applied)
			wantBatches(t, since(t, m, seq), batch(flash(bmc, "gpu1", "2", 10*time.Second), epoch, set(gpuApplying, "2")))
			wantSlot(t, m.View(), "gpu1", "1", "")
			clk.Advance(9 * time.Second)
			if b := since(t, m, seq); len(b) != 1 {
				t.Fatalf("batches %+v before the apply is done, want the flash alone", b)
			}
			clk.Advance(time.Second)
			wantBatches(t, since(t, m, seq)[1:], batch(finishes("gpu1"), epoch.Add(10*time.Second),
				gone(gpuApplying), set(gpuStaged, "2")))
			wantSlot(t, m.View(), "gpu1", "1", "2")
			mustDo(t, m, reset(operator, machine.ACCycle), machine.Applied)
			wantSlot(t, m.View(), "gpu1", "2", "")
			wantNo(t, m, gpuApplying, gpuFallback)
		})
		t.Run("an image of a kind no reset realises lands in its active slot", func(t *testing.T) {
			m, clk := flashRig(t, platform.FirmwareRule{})
			mustDo(t, m, flash(bmc, "fru1", "2", 5*time.Second), machine.Applied)
			wantValue(t, m, fruApplying, "2", "while applying")
			clk.Advance(5 * time.Second)
			wantSlot(t, m.View(), "fru1", "2", "")
			wantNo(t, m, fruApplying)
		})
		t.Run("a flash of no time lands at once, with no applying slot", func(t *testing.T) {
			m, _ := flashRig(t, platform.FirmwareRule{})
			seq := m.View().Seq()
			mustDo(t, m, flash(bmc, "gpu1", "2", 0), machine.Applied)
			wantBatches(t, since(t, m, seq), batch(flash(bmc, "gpu1", "2", 0), epoch, set(gpuStaged, "2")))
			mustDo(t, m, flash(bmc, "fru1", "3", 0), machine.Applied)
			wantSlot(t, m.View(), "fru1", "3", "")
		})
		t.Run("a flash rewrites the slot's pending image, so it drops what was pending", func(t *testing.T) {
			m, _ := flashRig(t, platform.FirmwareRule{})
			mustDo(t, m, stageImage("gpu1", "9"), machine.Applied)
			seq := m.View().Seq()
			mustDo(t, m, flash(bmc, "gpu1", "2", time.Second), machine.Applied)
			wantBatches(t, since(t, m, seq), batch(flash(bmc, "gpu1", "2", time.Second), epoch, gone(gpuStaged),
				set(gpuApplying, "2")))
		})
		t.Run("a second flash of a slot applying is refused, and changes nothing", func(t *testing.T) {
			m, _ := flashRig(t, platform.FirmwareRule{})
			mustDo(t, m, flash(bmc, "gpu1", "2", time.Minute), machine.Applied)
			seq := m.View().Seq()
			if r := m.Do(flash(bmc, "gpu1", "3", time.Minute)); r.Outcome != machine.Refused || r.Constraint != "applying" {
				t.Errorf("Do = %+v, want refused by applying", r)
			}
			if len(since(t, m, seq)) != 0 {
				t.Error("a refused flash published")
			}
			wantValue(t, m, gpuApplying, "2", "after the refusal")
		})
		t.Run("another firmware of the part joins the apply under way, which ends at the later of their ends",
			func(t *testing.T) {
				for _, c := range []struct {
					name     string
					join, at time.Duration
				}{
					{"a longer one puts the end off", time.Minute, 4*time.Second + time.Minute},
					{"a shorter one keeps it", time.Second, 10 * time.Second},
				} {
					t.Run(c.name, func(t *testing.T) {
						m, clk := flashRig(t, platform.FirmwareRule{})
						mustDo(t, m, flash(bmc, "gpu1", "2", 10*time.Second), machine.Applied)
						clk.Advance(4 * time.Second)
						mustDo(t, m, flashes(bmc, image("gpu1", "vbios", "v2", c.join)), machine.Applied)
						wantValue(t, m, gpuVBIOSApplying, "v2", "joined")
						seq := m.View().Seq()
						clk.Advance(c.at - 4*time.Second - time.Nanosecond)
						if b := since(t, m, seq); len(b) != 0 {
							t.Fatalf("the apply ended early: %+v", b)
						}
						clk.Advance(time.Nanosecond)
						oneBatch(t, m, seq, gone(gpuApplying), gone(gpuVBIOSApplying), set(gpuStaged, "2"),
							set(gpuVBIOSPending, "v2"))
					})
				}
			})
		t.Run("the images of one flash are written together, each part's apply ending at its own time", func(t *testing.T) {
			m, clk := flashRig(t, platform.FirmwareRule{})
			seq := m.View().Seq()
			both := flashes(bmc, image("gpu1", "fw", "2", 10*time.Second), image("fru1", "fw", "3", 20*time.Second))
			mustDo(t, m, both, machine.Applied)
			wantBatches(t, since(t, m, seq), batch(both, epoch, set(gpuApplying, "2"), set(fruApplying, "3")))
			clk.Advance(10 * time.Second)
			wantNo(t, m, gpuApplying)
			wantValue(t, m, fruApplying, "3", "before its own end")
			clk.Advance(10 * time.Second)
			wantSlot(t, m.View(), "fru1", "3", "")
		})
		t.Run("a flash with one image refused writes none of them", func(t *testing.T) {
			for _, c := range []struct {
				name       string
				constraint string
				prepare    func(*testing.T, *machine.Core)
			}{
				{"by a part applying", machine.Applying, func(t *testing.T, m *machine.Core) {
					mustDo(t, m, flash(bmc, "fru1", "9", time.Minute), machine.Applied)
				}},
				{"by a dark part", machine.FaultDark, func(t *testing.T, m *machine.Core) {
					applied(t, m, flash(bmc, "fru1", "9", time.Minute), cutAC(), restoreAC())
				}},
			} {
				t.Run(c.name, func(t *testing.T) {
					hw := flashRules(platform.FirmwareRule{})
					hw.FirmwareRules["fru.fw"] = platform.FirmwareRule{RealisedBy: fw.None, Interrupted: platform.Dark}
					state := flashState()
					state[machine.Serial("fru1")] = valid("F1")
					m, _ := driven(t, rigOpts{hw: hw, state: state})
					c.prepare(t, m)
					mustDo(t, m, stageImage("gpu1", "8"), machine.Applied)
					seq := m.View().Seq()
					r := m.Do(flashes(bmc, image("gpu1", "fw", "2", time.Minute), image("fru1", "fw", "3", time.Minute)))
					if r.Outcome != machine.Refused || r.Constraint != c.constraint {
						t.Errorf("Do = %+v, want refused by %s", r, c.constraint)
					}
					if b := since(t, m, seq); len(b) != 0 {
						t.Errorf("a refused flash published %+v", b)
					}
					wantSlot(t, m.View(), "gpu1", "1", "8")
				})
			}
		})
	})
}

func TestFlashGate(t *testing.T) {
	gated := func(m machine.Machine, c machine.Command, want machine.Outcome) {
		t.Helper()
		seq := m.View().Seq()
		mustDo(t, m, c, want)
		if len(since(t, m, seq)) != 0 {
			t.Errorf("%+v answered %s and published", c, want)
		}
	}
	m, _ := flashRig(t, platform.FirmwareRule{})
	for _, c := range []struct {
		name string
		cmd  machine.Command
		want machine.Outcome
	}{
		{"the operator", flash(operator, "gpu1", "2", time.Second), machine.Invalid},
		{"a computer", flash(machine.Source{Kind: machine.Computer, ID: "host"}, "gpu1", "2", time.Second), machine.Unreachable},
		{"a controller wired to nothing", flash(armBMC, "gpu1", "2", time.Second), machine.Unreachable},
		{"a controller flashing another part", flash(satellite, "gpu1", "2", time.Second), machine.Unreachable},
		{"a part that is none", flash(bmc, "nic9", "2", time.Second), machine.Invalid},
		{"a firmware the part lacks", flashes(bmc, image("gpu1", "oprom", "2", 0)), machine.Invalid},
		{"no image", flashes(bmc), machine.Invalid},
		{"an image twice", flashes(bmc, image("gpu1", "fw", "2", 0), image("gpu1", "fw", "3", 0)), machine.Invalid},
		{"one image of a part the controller does not flash", flashes(bmc, image("gpu1", "fw", "2", 0),
			image("satellite0", "fw", "2", 0)), machine.Unreachable},
		{"no version", flash(bmc, "gpu1", "", time.Second), machine.Invalid},
		{"a version no snapshot holds", flash(bmc, "gpu1", string([]byte{0xff}), time.Second), machine.Invalid},
		{"a time below none", flash(bmc, "gpu1", "2", -time.Second), machine.Invalid},
		{"a time past an hour", flash(bmc, "gpu1", "2", time.Hour+1), machine.Invalid},
	} {
		t.Run(c.name, func(t *testing.T) { gated(m, c.cmd, c.want) })
	}
	t.Run("a part of a flasher with no AC", func(t *testing.T) {
		m, _ := flashRig(t, platform.FirmwareRule{})
		mustDo(t, m, cutAC(), machine.Applied)
		if r := m.Do(flash(bmc, "gpu1", "2", time.Second)); r.Outcome != machine.Refused || r.Constraint != machine.ACOff {
			t.Errorf("Do = %+v, want refused with no AC", r)
		}
	})
	t.Run("a dark part", func(t *testing.T) {
		m, _ := flashRig(t, platform.FirmwareRule{Interrupted: platform.Dark})
		applied(t, m, flash(bmc, "gpu1", "2", time.Minute), cutAC(), restoreAC())
		if r := m.Do(flash(bmc, "gpu1", "3", time.Minute)); r.Outcome != machine.Refused || r.Constraint != "dark" {
			t.Errorf("Do = %+v, want refused by dark", r)
		}
	})
}

// What a write of an image finds: a part that is out or dark, or an image of the same firmware being applied.
func TestWriteSlotGate(t *testing.T) {
	stage := func(from machine.Source, slot string) machine.Command {
		return cmd(from, machine.WriteSlot{Component: "gpu1", Firmware: "fw", Slot: slot, Version: "3"})
	}
	applying := flashes(bmc, image("gpu1", "fw", "2", time.Minute))
	for _, c := range []struct {
		name       string
		before     []machine.Command
		constraint string // of a controller's, "" where it is taken
	}{
		{"a part that is in", nil, ""},
		{"a part applying another firmware", []machine.Command{flashes(bmc, image("gpu1", "vbios", "2", time.Minute))}, ""},
		{"a part applying the firmware", []machine.Command{applying}, machine.Applying},
		{"a part that is out", []machine.Command{gpu1Gone}, machine.FaultAbsent},
		{"a dark part", []machine.Command{applying, cutAC(), restoreAC()}, machine.FaultDark},
	} {
		t.Run(c.name, func(t *testing.T) {
			o := rigOpts{hw: flashRules(platform.FirmwareRule{Interrupted: platform.Dark}), state: flashState()}
			m, _ := driven(t, o)
			applied(t, m, c.before...)
			want := machine.Result{Outcome: machine.Refused, Constraint: c.constraint}
			if c.constraint == "" {
				want = machine.Result{Outcome: machine.Applied}
			}
			if r := m.Do(stage(bmc, machine.Pending)); r != want {
				t.Errorf("a controller's write = %+v, want %+v", r, want)
			}
			if r := m.Do(flash(bmc, "gpu1", "3", time.Minute)); r != want {
				t.Errorf("a flash = %+v, want %+v", r, want)
			}
			applied(t, m, stage(operator, machine.Active), stage(operator, machine.Pending))
			wantSlot(t, m.View(), "gpu1", "3", "3")
			restoresInto(t, m, o, "the state the operator's write left")
		})
	}
	t.Run("the operator's pending image takes the place of the one applied, and leaves the part's others", func(t *testing.T) {
		m, clk := flashRig(t, platform.FirmwareRule{})
		mustDo(t, m, flashes(bmc, image("gpu1", "fw", "2", time.Minute), image("gpu1", "vbios", "v2", time.Minute)),
			machine.Applied)
		mustDo(t, m, stage(operator, machine.Pending), machine.Applied)
		wantNo(t, m, gpuApplying, gpuFallback)
		clk.Advance(time.Minute)
		wantSlot(t, m.View(), "gpu1", "1", "3")
		wantValue(t, m, gpuVBIOSPending, "v2", "once its apply ended")
	})
}

// A part that is taken out takes its images with it: a flash of it is cut, no reset realises what it holds pending, and the
// part put in its place has none of them.
func TestFlashOfPartOut(t *testing.T) {
	back := cmd(operator, machine.Fault{Target: "gpu1", Name: machine.FaultAbsent, Clear: true})
	t.Run("a flash under way is cut", func(t *testing.T) {
		m, clk := flashRig(t, platform.FirmwareRule{})
		applied(t, m, flash(bmc, "gpu1", "2", time.Minute), gpu1Gone)
		clk.Advance(time.Hour)
		wantSlot(t, m.View(), "gpu1", "1", "")
		wantValue(t, m, gpuFallback, "fallback", "after the part was taken out")
	})
	for _, c := range []struct {
		name string
		act  machine.Command
		want string
	}{
		{"the part put back has been without power", back, "2"},
		{"another part has none", cmd(operator, machine.Replace{Component: "gpu1", Serial: "S2"}), "1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, _ := flashRig(t, platform.FirmwareRule{})
			applied(t, m, flash(bmc, "gpu1", "2", 0), gpu1Gone, reset(operator, machine.ACCycle))
			wantSlot(t, m.View(), "gpu1", "1", "2")
			mustDo(t, m, c.act, machine.Applied)
			wantSlot(t, m.View(), "gpu1", c.want, "")
		})
	}
}

func TestFlashInterrupted(t *testing.T) {
	cut := func(t *testing.T, o platform.FirmwareRule) (*machine.Core, *clock.Driven) {
		m, clk := flashRig(t, o)
		mustDo(t, m, flash(bmc, "gpu1", "2", time.Minute), machine.Applied)
		clk.Advance(20 * time.Second)
		return m, clk
	}
	t.Run("T-MODEL-355", func(t *testing.T) {
		m, clk := cut(t, platform.FirmwareRule{})
		seq := m.View().Seq()
		mustDo(t, m, cutAC(), machine.Applied)
		b := since(t, m, seq)
		if len(b) != 1 {
			t.Fatalf("batches %+v, want the cut alone", b)
		}
		holds(t, b[0], gone(gpuApplying), set(gpuFallback, "fallback"))
		wantSlot(t, m.View(), "gpu1", "1", "")
		wantNo(t, m, gpuApplying, gpuDark)
		mustDo(t, m, restoreAC(), machine.Applied)
		seq = m.View().Seq()
		clk.Advance(time.Hour)
		if b := since(t, m, seq); len(b) != 0 {
			t.Errorf("the apply went on after the cut: %+v", b)
		}
		wantSlot(t, m.View(), "gpu1", "1", "")
		restoresInto(t, m, rigOpts{hw: flashRules(platform.FirmwareRule{}), state: flashState()}, "the state after the cut")
	})
	t.Run("T-MODEL-356", func(t *testing.T) {
		m, _ := cut(t, platform.FirmwareRule{Interrupted: platform.Recovery, Recovery: "BOOT-1"})
		seq := m.View().Seq()
		mustDo(t, m, cutAC(), machine.Applied)
		b := since(t, m, seq)
		holds(t, b[0], gone(gpuApplying), set(gpuActive, "BOOT-1"))
		wantSlot(t, m.View(), "gpu1", "BOOT-1", "")
		wantNo(t, m, gpuApplying, gpuFallback, gpuDark)
	})
	t.Run("T-MODEL-357", func(t *testing.T) {
		m, _ := cut(t, platform.FirmwareRule{Interrupted: platform.Dark})
		mustDo(t, m, cutAC(), machine.Applied)
		mustDo(t, m, restoreAC(), machine.Applied)
		if _, ok := m.View().Value(gpuDark); !ok {
			t.Fatal("the part is not dark")
		}
		wantSlot(t, m.View(), "gpu1", "1", "")
		wantNo(t, m, gpuApplying, gpuFallback)
		mustDo(t, m, cmd(operator, machine.Reseat{Component: "gpu1"}), machine.Applied)
		if _, ok := m.View().Value(gpuDark); !ok {
			t.Error("a reseat brought the dark part back")
		}
		mustDo(t, m, cmd(operator, machine.Replace{Component: "gpu1", Serial: "S2"}), machine.Applied)
		wantNo(t, m, gpuDark)
		wantSlot(t, m.View(), "gpu1", "1", "")
	})
	t.Run("a reseat of the part while it applies is a cut to it", func(t *testing.T) {
		m, _ := cut(t, platform.FirmwareRule{Interrupted: platform.Dark})
		mustDo(t, m, cmd(operator, machine.Reseat{Component: "gpu1"}), machine.Applied)
		if _, ok := m.View().Value(gpuDark); !ok {
			t.Error("a reseat left the part as it was")
		}
		wantNo(t, m, gpuApplying)
	})
	t.Run("a replace of the part while it applies drops the apply with no outcome", func(t *testing.T) {
		m, clk := cut(t, platform.FirmwareRule{Interrupted: platform.Dark})
		seq := m.View().Seq()
		mustDo(t, m, cmd(operator, machine.Replace{Component: "gpu1", Serial: "S2"}), machine.Applied)
		holds(t, since(t, m, seq)[0], gone(gpuApplying), set(gpuSerialKey, "S2"))
		wantNo(t, m, gpuApplying, gpuDark, gpuFallback)
		wantSlot(t, m.View(), "gpu1", "1", "")
		seq = m.View().Seq()
		clk.Advance(time.Hour)
		if b := since(t, m, seq); len(b) != 0 {
			t.Errorf("the dropped apply ended: %+v", b)
		}
	})
	t.Run("T-MODEL-358", func(t *testing.T) {
		// gpu1 takes the host's power-off and DC cycle down the chart, and its warm reset, which takes no power.
		for _, c := range []struct {
			name      string
			c         machine.Command
			interrupt bool
		}{
			{"a host reset, which takes no power from the part", reset(operator, machine.HostReset), false},
			{"a dc cycle reaching the part", reset(bmc, machine.DCCycle), true},
			{"a power-off of the computer the part takes its power from", cmd(operator,
				machine.Power{Computer: "host", Op: machine.Off}), true},
			{"an ac cycle", reset(operator, machine.ACCycle), true},
			{"the flasher's own reset", ownReset(bmc, "bmc"), true},
			{"the flasher's own reset, by the operator", ownReset(operator, "bmc"), true},
			{"another controller's reset", ownReset(operator, "satellite"), false},
			{"a reseat of another part", cmd(operator, machine.Reseat{Component: "bios"}), false},
		} {
			t.Run(c.name, func(t *testing.T) {
				m, _ := cut(t, platform.FirmwareRule{})
				mustDo(t, m, c.c, machine.Applied)
				_, applying := m.View().Value(gpuApplying)
				_, marked := m.View().Value(gpuFallback)
				if applying == c.interrupt || marked != c.interrupt {
					t.Errorf("applying %v, marked %v after it, want an interrupt: %v", applying, marked, c.interrupt)
				}
			})
		}
		// No chart puts these parts under the host, so only what takes the power of the whole node, or the controller
		// that writes them going away, reaches them; never the class of the reset.
		for _, c := range []struct {
			part      string
			c         machine.Command
			interrupt bool
		}{
			{"bmc0", reset(operator, machine.HostReset), false},
			{"bmc0", reset(operator, machine.DCCycle), false},
			{"bmc0", cmd(operator, machine.Power{Computer: "host", Op: machine.Off}), false},
			{"bmc0", reset(operator, machine.ACCycle), true},
			{"bmc0", ownReset(operator, "bmc"), true},
			{"bmc0", cutAC(), true},
			{"fru1", reset(operator, machine.DCCycle), false},
			{"fru1", reset(operator, machine.ACCycle), true},
			{"bios", reset(operator, machine.HostReset), false},
			{"cpld1", reset(operator, machine.DCCycle), false},
		} {
			t.Run(fmt.Sprintf("%s of %s", c.c.Act, c.part), func(t *testing.T) {
				m, _ := flashRig(t, platform.FirmwareRule{})
				mustDo(t, m, flash(bmc, c.part, "2", time.Minute), machine.Applied)
				mustDo(t, m, c.c, machine.Applied)
				_, applying := m.View().Value(machine.Slot(c.part, "fw", machine.Applying))
				if applying == c.interrupt {
					t.Errorf("applying %v after it, want an interrupt: %v", applying, c.interrupt)
				}
			})
		}
		t.Run("an OS's restart or shutdown leaves the controller's own flash to its end", func(t *testing.T) {
			for _, op := range []machine.PowerOp{machine.Restart, machine.Shutdown} {
				t.Run(string(op), func(t *testing.T) {
					hw := flashRules(platform.FirmwareRule{})
					hw.Statechart["host"] = chart("", []string{machine.PowerRegion, machine.BootProgress},
						map[string]string{"ac-loss": "propagate"}, nil)
					state := flashState()
					state[hostBoot] = valid(complete)
					m, clk := driven(t, rigOpts{hw: hw, state: state, hosts: none(machine.OSHonours)})
					mustDo(t, m, flash(bmc, "bmc0", "2", time.Hour), machine.Applied)
					mustDo(t, m, cmd(bmc, machine.Power{Computer: "host", Op: op}), machine.Applied)
					clk.Advance(time.Hour - time.Second)
					if v := read(m.View(), hostPower); op == machine.Shutdown && v[hostPower] != valid(machine.PowerOff) {
						t.Fatalf("the host is %+v after its OS was asked to shut down, want off", v)
					}
					wantValue(t, m, machine.Slot("bmc0", "fw", machine.Applying), "2", "after the OS acted")
					clk.Advance(time.Second)
					wantSlot(t, m.View(), "bmc0", "1", "2")
				})
			}
		})
		t.Run("a dc cycle takes the power of a part that takes it, which sees no power-off", func(t *testing.T) {
			hw := flashRules(platform.FirmwareRule{})
			hw.Statechart["gpu1"] = chart("host", nil, map[string]string{"dc-cycle": "propagate"}, nil)
			m, _ := driven(t, rigOpts{hw: hw, state: flashState()})
			mustDo(t, m, flash(bmc, "gpu1", "2", time.Minute), machine.Applied)
			mustDo(t, m, reset(operator, machine.DCCycle), machine.Applied)
			wantValue(t, m, gpuFallback, "fallback", "after the cycle")
		})
		t.Run("a host reset that reaches the part leaves its apply to end at its time, through a save", func(t *testing.T) {
			o := rigOpts{hw: flashRules(platform.FirmwareRule{}), state: flashState()}
			m, clk := driven(t, o)
			mustDo(t, m, flash(bmc, "gpu1", "2", time.Minute), machine.Applied)
			clk.Advance(20 * time.Second)
			mustDo(t, m, reset(operator, machine.HostReset), machine.Applied)
			next, nclk := driven(t, o)
			nclk.Advance(20 * time.Second)
			mustRestore(t, next, saved(t, m))
			nclk.Advance(40*time.Second - time.Nanosecond)
			wantValue(t, next, gpuApplying, "2", "a moment before its end")
			nclk.Advance(time.Nanosecond)
			wantSlot(t, next.View(), "gpu1", "1", "2")
		})
		t.Run("a reset of a computer that is off reaches nothing", func(t *testing.T) {
			state := flashState()
			state[hostPower], state[nodePower] = valid(machine.PowerOff), valid(machine.Standby)
			m, _ := driven(t, rigOpts{hw: flashRules(platform.FirmwareRule{}), state: state})
			mustDo(t, m, flash(bmc, "gpu1", "2", time.Minute), machine.Applied)
			mustDo(t, m, reset(operator, machine.HostReset), machine.Applied)
			wantValue(t, m, gpuApplying, "2", "after a reset of a computer that is off")
		})
	})
}

func TestFallbackMark(t *testing.T) {
	t.Run("T-MODEL-364", func(t *testing.T) {
		m, clk := flashRig(t, platform.FirmwareRule{})
		applied(t, m, flash(bmc, "gpu1", "2", time.Minute), cutAC(), restoreAC())
		wantValue(t, m, gpuFallback, "fallback", "set by the outcome")
		applied(t, m, flash(bmc, "gpu1", "3", time.Minute), cutAC(), restoreAC())
		wantValue(t, m, gpuFallback, "fallback", "kept by a second one")
		applied(t, m, cmd(operator, machine.Reseat{Component: "gpu1"}))
		wantValue(t, m, gpuFallback, "fallback", "after a reseat")
		mustDo(t, m, flash(bmc, "gpu1", "4", time.Minute), machine.Applied)
		seq := m.View().Seq()
		clk.Advance(time.Minute)
		oneBatch(t, m, seq, gone(gpuApplying), set(gpuStaged, "4"), gone(gpuFallback))
		wantNo(t, m, gpuFallback)
		applied(t, m, flash(bmc, "gpu1", "5", time.Minute), cutAC(), restoreAC())
		wantValue(t, m, gpuFallback, "fallback", "set again")
		applied(t, m, cmd(operator, machine.Replace{Component: "gpu1", Serial: "S2"}))
		wantNo(t, m, gpuFallback)
	})
}

func TestFlashSnapshot(t *testing.T) {
	o := rigOpts{hw: flashRules(platform.FirmwareRule{}), state: flashState()}
	mid := func(t *testing.T) []byte {
		m, clk := driven(t, o)
		mustDo(t, m, flash(bmc, "gpu1", "2", 10*time.Second), machine.Applied)
		clk.Advance(4 * time.Second)
		return saved(t, m)
	}
	t.Run("T-MODEL-361", func(t *testing.T) {
		blob := mid(t)
		m, clk := driven(t, o)
		mustRestore(t, m, blob)
		wantValue(t, m, gpuApplying, "2", "restored")
		clk.Advance(5 * time.Second)
		wantValue(t, m, gpuApplying, "2", "with a second left")
		seq := m.View().Seq()
		clk.Advance(time.Second)
		oneBatch(t, m, seq, gone(gpuApplying), set(gpuStaged, "2"))
		wantSlot(t, m.View(), "gpu1", "1", "2")
	})
	t.Run("a restored apply takes the rule's outcome on a cut", func(t *testing.T) {
		m, _ := driven(t, o)
		mustRestore(t, m, mid(t))
		mustDo(t, m, cutAC(), machine.Applied)
		wantValue(t, m, gpuFallback, "fallback", "after the cut")
	})
	t.Run("T-MODEL-363", func(t *testing.T) {
		for _, c := range []struct {
			name  string
			state map[machine.Key]machine.Value
		}{
			{"an applying slot", map[machine.Key]machine.Value{gpuApplying: valid("2")}},
			{"a dark part", map[machine.Key]machine.Value{gpuDark: {Validity: machine.Valid}}},
			{"a fallback mark", map[machine.Key]machine.Value{gpuFallback: valid("fallback")}},
		} {
			t.Run("the initial state names "+c.name, func(t *testing.T) {
				state := flashState()
				maps.Copy(state, c.state)
				tryNew(t, c.name, machine.Config{SKU: "rig", Hardware: flashRules(platform.FirmwareRule{}), State: state}, false)
			})
		}
		t.Run("the operator writes no applying slot", func(t *testing.T) {
			m, _ := flashRig(t, platform.FirmwareRule{})
			w := machine.WriteSlot{Component: "gpu1", Firmware: "fw", Slot: machine.Applying, Version: "2"}
			mustDo(t, m, cmd(operator, w), machine.Invalid)
			mustDo(t, m, cmd(bmc, w), machine.Invalid)
			wantNo(t, m, gpuApplying)
		})
		t.Run("the operator sets neither mark as a fault", func(t *testing.T) {
			m, _ := flashRig(t, platform.FirmwareRule{})
			for _, name := range []string{machine.FaultDark, machine.FaultFallback} {
				mustDo(t, m, cmd(operator, machine.Fault{Target: "gpu1", Name: name}), machine.Invalid)
			}
		})
		for _, c := range []struct {
			name string
			edit func(v map[string]any)
		}{
			{"an applying slot with no apply-done entry", func(v map[string]any) { v["scheduled"] = []any{} }},
			{"an entry with no applying slot", func(v map[string]any) {
				delete(v["state"].(map[string]any), string(gpuApplying))
			}},
			{"an entry twice", func(v map[string]any) {
				s := v["scheduled"].([]any)
				v["scheduled"] = append(s, s[0])
			}},
			{"an entry for a computer", func(v map[string]any) { v["scheduled"].([]any)[0].(map[string]any)["target"] = "host" }},
			{"an entry for a part that is none", func(v map[string]any) {
				v["scheduled"].([]any)[0].(map[string]any)["target"] = "nic9"
			}},
			{"an entry for a part with no applying slot", func(v map[string]any) {
				v["scheduled"].([]any)[0].(map[string]any)["target"] = "bios"
			}},
			{"an entry already due", func(v map[string]any) {
				v["scheduled"].([]any)[0].(map[string]any)["due"] = v["now"]
			}},
			{"an applying slot beside a pending one", func(v map[string]any) {
				v["state"].(map[string]any)[string(gpuStaged)] = map[string]any{"text": "9", "validity": "valid"}
			}},
			{"an applying slot with no AC", func(v map[string]any) {
				st := v["state"].(map[string]any)
				st[string(nodePower)] = map[string]any{"text": machine.ACOff, "validity": "valid"}
				st[string(hostPower)] = map[string]any{"text": machine.PowerOff, "validity": "valid"}
			}},
			{"a dark part applying", func(v map[string]any) {
				v["state"].(map[string]any)[string(gpuDark)] = map[string]any{"text": "", "validity": "valid"}
			}},
			{"a dark mark with a text", func(v map[string]any) {
				settled(v)[string(gpuDark)] = map[string]any{"text": "x", "validity": "valid"}
			}},
			{"a fallback mark with another text", func(v map[string]any) {
				settled(v)[string(gpuFallback)] = map[string]any{"text": "x", "validity": "valid"}
			}},
			{"an apply that ends past the longest", func(v map[string]any) {
				due := epoch.Add(4*time.Second + platform.MaxApply + 1)
				v["scheduled"].([]any)[0].(map[string]any)["due"] = due.Format(time.RFC3339Nano)
			}},
		} {
			t.Run("a snapshot with "+c.name, func(t *testing.T) {
				var v map[string]any
				if err := json.Unmarshal(mid(t), &v); err != nil {
					t.Fatal(err)
				}
				c.edit(v)
				blob, err := json.Marshal(v)
				if err != nil {
					t.Fatal(err)
				}
				m, _ := driven(t, o)
				before := saved(t, m)
				if err := m.Restore(bytes.NewReader(blob)); !errors.Is(err, machine.ErrSnapshot) {
					t.Errorf("Restore = %v, want a snapshot refused", err)
				}
				if !bytes.Equal(saved(t, m), before) {
					t.Error("a refused snapshot changed the machine")
				}
			})
		}
		t.Run("a snapshot holding the outcomes restores", func(t *testing.T) {
			m, _ := flashRig(t, platform.FirmwareRule{Interrupted: platform.Dark})
			applied(t, m, flash(bmc, "gpu1", "2", time.Minute), cutAC(), restoreAC())
			applied(t, m, flash(bmc, "fru1", "2", time.Minute))
			restoresInto(t, m, rigOpts{hw: flashRules(platform.FirmwareRule{Interrupted: platform.Dark}), state: flashState()},
				"a dark part and an apply under way")
		})
	})
}

// settled takes the apply out of a snapshot made part way through one, and gives its state.
func settled(v map[string]any) map[string]any {
	st := v["state"].(map[string]any)
	delete(st, string(gpuApplying))
	v["scheduled"] = []any{}
	return st
}

func TestFirmwareOutcomeWords(t *testing.T) {
	for _, c := range []struct {
		name string
		rule platform.FirmwareRule
		ok   bool
	}{
		{"a fallback", platform.FirmwareRule{Interrupted: platform.Fallback}, true},
		{"a recovery with its text", platform.FirmwareRule{Interrupted: platform.Recovery, Recovery: "R"}, true},
		{"an outcome that is none", platform.FirmwareRule{Interrupted: "brick"}, false},
		{"a recovery with no text", platform.FirmwareRule{Interrupted: platform.Recovery}, false},
		{"a text with no recovery", platform.FirmwareRule{Recovery: "R"}, false},
		{"an apply time below none", platform.FirmwareRule{ApplyFor: -1}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			tryNew(t, c.name, machine.Config{SKU: "rig", Hardware: flashRules(c.rule), State: flashState()}, c.ok)
		})
	}
}

// FuzzRestoreFlash holds, for any bytes, that a machine part way through a flash either refuses them with one of
// Restore's errors and stays as it was, or restores a state that saves again unchanged and whose flash runs to its end.
func FuzzRestoreFlash(f *testing.F) {
	rig := func(t testing.TB) (*machine.Core, *clock.Driven) {
		m, clk := flashRig(t, platform.FirmwareRule{Interrupted: platform.Recovery, Recovery: "BOOT-1"})
		mustDo(t, m, flash(bmc, "gpu1", "2", time.Minute), machine.Applied)
		return m, clk
	}
	m, _ := rig(f)
	blob := saved(f, m)
	f.Add(blob)
	f.Add(mutate(f, blob, func(v map[string]any) { transition(v)["event"] = "power-end" }))
	f.Add(mutate(f, blob, func(v map[string]any) { stateOf(v)[gpuFallback.String()] = entry(v, gpuApplying) }))
	f.Add(mutate(f, blob, func(v map[string]any) { stateOf(v)[gpuDark.String()] = entry(v, gpuApplying) }))
	f.Add(mutate(f, blob, func(v map[string]any) { delete(stateOf(v), gpuApplying.String()) }))
	f.Add(mutate(f, blob, func(v map[string]any) { stateOf(v)[gpuStaged.String()] = entry(v, gpuApplying) }))
	f.Add(mutate(f, blob, func(v map[string]any) { v["scheduled"] = append(v["scheduled"].([]any), transition(v)) }))
	f.Fuzz(func(t *testing.T, data []byte) {
		m, clk := rig(t)
		before, seq := saved(t, m), m.View().Seq()
		if err := m.Restore(bytes.NewReader(data)); err != nil {
			refused(t, m, err, before, seq, sentinels...)
			return
		}
		once := saved(t, m)
		again, _ := rig(t)
		if err := again.Restore(bytes.NewReader(once)); err != nil {
			t.Fatalf("a restored state does not restore once saved: %v", err)
		}
		if twice := saved(t, again); !bytes.Equal(twice, once) {
			t.Fatalf("saved, restored and saved again it changed:\n%s\n%s", once, twice)
		}
		clk.Advance(time.Hour)
		m.Do(cutAC())
		m.Do(restoreAC())
	})
}

func TestFlashEndsWithNothingLeft(t *testing.T) {
	o := rigOpts{hw: flashRules(platform.FirmwareRule{}), state: flashState()}
	for _, c := range []struct {
		name string
		ends []machine.Command
	}{
		{"a reset that interrupts it", []machine.Command{reset(operator, machine.DCCycle)}},
		{"a power-off that interrupts it", []machine.Command{cmd(operator, machine.Power{Computer: "host", Op: machine.Off}),
			cmd(operator, machine.Power{Computer: "host", Op: machine.On})}},
		{"the flasher's own reset", []machine.Command{ownReset(operator, "bmc")}},
		{"a replace", []machine.Command{cmd(operator, machine.Replace{Component: "gpu1", Serial: "S2"})}},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, clk := driven(t, o)
			mustDo(t, m, flash(bmc, "gpu1", "2", time.Minute), machine.Applied)
			clk.Advance(20 * time.Second)
			applied(t, m, c.ends...)
			wantNo(t, m, gpuApplying)
			restoresInto(t, m, o, "the state the apply left")
			mustDo(t, m, flash(bmc, "gpu1", "3", time.Minute), machine.Applied)
			seq := m.View().Seq()
			clk.Advance(time.Minute - time.Nanosecond)
			if b := since(t, m, seq); len(b) != 0 {
				t.Fatalf("a flash after it ended early: %+v", b)
			}
			clk.Advance(time.Nanosecond)
			wantSlot(t, m.View(), "gpu1", "1", "3")
		})
	}
	t.Run("a power-off that interrupts it leaves a state that runs on", func(t *testing.T) {
		m, clk := driven(t, o)
		mustDo(t, m, flash(bmc, "gpu1", "2", time.Minute), machine.Applied)
		mustDo(t, m, cmd(operator, machine.Power{Computer: "host", Op: machine.Off}), machine.Applied)
		clk.Advance(time.Hour)
		wantValue(t, m, gpuFallback, "fallback", "after the power-off")
		next, _ := driven(t, o)
		mustRestore(t, next, saved(t, m))
		wantSlot(t, next.View(), "gpu1", "1", "")
	})
}

func TestOutcomeMarks(t *testing.T) {
	for _, c := range []struct {
		name string
		rule platform.FirmwareRule
		mark machine.Key
	}{
		{"a recovery", platform.FirmwareRule{Interrupted: platform.Recovery, Recovery: "BOOT-1"}, ""},
		{"a dark part", platform.FirmwareRule{Interrupted: platform.Dark}, gpuDark},
	} {
		t.Run(c.name+" is no longer on its other image", func(t *testing.T) {
			hw := flashRules(platform.FirmwareRule{})
			m, _ := driven(t, rigOpts{hw: hw, state: flashState()})
			applied(t, m, flash(bmc, "gpu1", "2", time.Minute), cutAC(), restoreAC())
			blob := saved(t, m)
			hw = flashRules(c.rule)
			m, _ = driven(t, rigOpts{hw: hw, state: flashState()})
			mustRestore(t, m, blob)
			wantValue(t, m, gpuFallback, "fallback", "before")
			applied(t, m, flash(bmc, "gpu1", "3", time.Minute), cutAC())
			wantNo(t, m, gpuFallback)
			if c.mark != "" {
				wantValue(t, m, c.mark, "", "after")
			}
		})
	}
}

func TestDarkNeedsSerial(t *testing.T) {
	state := flashState()
	tryNew(t, "a part a flash may leave dark, with its serial", machine.Config{SKU: "rig",
		Hardware: flashRules(platform.FirmwareRule{Interrupted: platform.Dark}), State: state}, true)
	delete(state, gpuSerialKey)
	tryNew(t, "the part without its serial", machine.Config{SKU: "rig",
		Hardware: flashRules(platform.FirmwareRule{Interrupted: platform.Dark}), State: state}, false)
	tryNew(t, "a part without its serial that no flash leaves dark", machine.Config{SKU: "rig",
		Hardware: flashRules(platform.FirmwareRule{Interrupted: platform.Fallback}), State: state}, true)
	_, err := machine.New(machine.Config{SKU: "rig", Hardware: flashRules(platform.FirmwareRule{Interrupted: platform.Dark}),
		State: state, Clock: clock.NewDriven(epoch), History: 16})
	if !errors.Is(err, machine.ErrUnreplaceable) {
		t.Errorf("New = %v, want the part refused as one no replace brings back", err)
	}
}

func TestStandbyPower(t *testing.T) {
	for _, c := range []struct {
		name, part string
		events     map[string]string
		ok         bool
	}{
		{"a power-off down to the part holding the controller's image", "bmc0", map[string]string{"power-off": "propagate"},
			false},
		{"standby down to it", "bmc0", map[string]string{"standby": "propagate"}, false},
		{"a dc cycle down to it", "bmc0", map[string]string{"dc-cycle": "propagate"}, false},
		{"a host reset it takes as a power-off", "bmc0", map[string]string{"host-reset": "power-off"}, false},
		{"AC loss down to it", "bmc0", map[string]string{"ac-loss": "propagate"}, true},
		{"a host reset down to it", "bmc0", map[string]string{"host-reset": "propagate"}, true},
		{"a power-off it takes as a host reset", "bmc0", map[string]string{"power-off": "host-reset"}, true},
		{"a power-off down to a part with no controller's image", "fru1", map[string]string{"power-off": "propagate"}, true},
		{"a power-off it takes as AC loss", "bmc0", map[string]string{"power-off": "ac-loss"}, false},
		{"a power-off it takes as an AC cycle", "bmc0", map[string]string{"power-off": "ac-cycle"}, false},
		{"a dc cycle it takes as an AC cycle", "bmc0", map[string]string{"dc-cycle": "ac-cycle"}, false},
		{"a host reset it takes as AC loss", "bmc0", map[string]string{"host-reset": "ac-loss"}, false},
		{"a PERST it takes as standby", "bmc0", map[string]string{"perst": "standby"}, false},
		{"a power-on it takes as an AC cycle", "bmc0", map[string]string{"power-on": "ac-cycle"}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			hw := flashRules(platform.FirmwareRule{})
			hw.Statechart[c.part] = chart("host", nil, c.events, nil)
			_, err := machine.New(machine.Config{SKU: "rig", Hardware: hw, State: flashState(), Clock: clock.NewDriven(epoch),
				History: 16})
			if (err == nil) != c.ok || err != nil && !errors.Is(err, machine.ErrStandby) {
				t.Errorf("New = %v, want taken: %v", err, c.ok)
			}
		})
	}
	for _, c := range []struct {
		name   string
		parent map[string]string
		ok     bool
	}{
		{"a power-off the part above takes as AC loss, passed down", map[string]string{"power-off": "ac-loss"}, false},
		{"AC loss the part above passes down", map[string]string{"ac-loss": "propagate"}, true},
		{"a host reset the part above passes down, which takes no power", map[string]string{"host-reset": "propagate"}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			hw := flashRules(platform.FirmwareRule{})
			hw.Statechart["fru1"] = chart("host", nil, c.parent, nil)
			hw.Statechart["bmc0"] = chart("fru1", nil, map[string]string{"ac-loss": "propagate"}, nil)
			_, err := machine.New(machine.Config{SKU: "rig", Hardware: hw, State: flashState(), Clock: clock.NewDriven(epoch),
				History: 16})
			if (err == nil) != c.ok || err != nil && !errors.Is(err, machine.ErrStandby) {
				t.Errorf("New = %v, want taken: %v", err, c.ok)
			}
		})
	}
	t.Run("a chart whose parts are each other's parent is refused, not followed for ever", func(t *testing.T) {
		hw := flashRules(platform.FirmwareRule{})
		hw.Statechart["fru1"] = chart("bmc0", nil, map[string]string{"ac-loss": "propagate"}, nil)
		hw.Statechart["bmc0"] = chart("fru1", nil, map[string]string{"ac-loss": "propagate"}, nil)
		if _, err := machine.New(machine.Config{SKU: "rig", Hardware: hw, State: flashState(), Clock: clock.NewDriven(epoch),
			History: 16}); err == nil {
			t.Error("New took a chart with a cycle")
		}
	})
}
