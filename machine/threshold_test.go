// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"bytes"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

const (
	upCaution, upCritical, upFatal = statekey.UpperCaution, statekey.UpperCritical, statekey.UpperFatal
	upHysteresis                   = statekey.UpperHysteresis
)

func setThreshold(id, word, text string) machine.Command {
	return cmd(bmc, machine.SetThresholds{Signal: id, Numbers: map[string]string{word: text}})
}

// wantThresholds requires the numbers that m tells by, and the metal's that it holds, to be these, each as <key>=<text>, sorted.
func wantThresholds(t testing.TB, m *machine.Core, why string, want ...string) {
	t.Helper()
	first := maps.Collect(everything(build(t, rigOpts{hw: hotHardware(), state: hotOn()})))
	var got []string
	for k, v := range everything(m) {
		_, _, is := statekey.CutLimit(k.Name())
		is = is && k.Class() == statekey.QuantityKey || k.Class() == statekey.MetalLimitKey ||
			strings.HasSuffix(k.String(), "-hysteresis")
		if is && first[k] != v {
			got = append(got, k.String()+"="+v.Text)
		}
	}
	if slices.Sort(got); !slices.Equal(got, want) {
		t.Errorf("%s: the thresholds are %q, want %q", why, got, want)
	}
}

// What a limit does to the machine goes by the metal's number, and what is told by the threshold, whichever of the two is lower.
func TestThresholdAndMetal(t *testing.T) {
	const c = "l:gpu1.temp0.upper-critical="
	for _, s := range []struct {
		name, signal, limit, threshold, reading string
		told                                    []string
		host, draws                             string
	}{
		{"a protection whose threshold is raised", "bay.temp0", upFatal, "200", "65", []string{"l:bay.temp0.upper-caution=65"},
			statekey.PowerOff, ""},
		{"a protection whose threshold is taken out", "bay.temp0", upFatal, "", "65", []string{"l:bay.temp0.upper-caution=65"},
			statekey.PowerOff, ""},
		{"a protection whose threshold is lowered", "bay.temp0", upFatal, "41", "45",
			[]string{"l:bay.temp0.upper-caution=45", "l:bay.temp0.upper-fatal=45"}, statekey.PowerOn, "700"},
		{"a throttle whose threshold is raised", "gpu1.temp0", upCritical, "200", "95",
			[]string{"l:gpu1.temp0.upper-caution=95"}, statekey.PowerOn, "400"},
		{"a throttle whose threshold is lowered", "gpu1.temp0", upCritical, "86", "87",
			[]string{"l:gpu1.temp0.upper-caution=87", c + "87"}, statekey.PowerOn, "700"},
	} {
		t.Run(s.name, func(t *testing.T) {
			m, clk := driven(t, rigOpts{hw: hotHardware(), state: hotOn()})
			applied(t, m, setThreshold(s.signal, s.limit, s.threshold), hold(s.signal, s.reading))
			wantHeld(t, m, "as it is read", s.told...)
			clk.Advance(2 * time.Second)
			wantValue(t, m, hostPower, s.host, "2 s later")
			if s.draws != "" {
				wantValue(t, m, hotPower, s.draws, "2 s later")
			}
		})
	}
	t.Run("one that is raised while the metal is past its own, which stays past it", func(t *testing.T) {
		m, clk := driven(t, rigOpts{hw: hotHardware(), state: hotOn()})
		applied(t, m, hold("gpu1.temp0", "95"), setThreshold("gpu1.temp0", upCritical, "100"))
		clk.Advance(2 * time.Second)
		wantValue(t, m, hotPower, "400", "past the metal's number")
		applied(t, m, hold("gpu1.temp0", "87")) // back by no more than the metal's hysteresis
		clk.Advance(2 * time.Second)
		wantValue(t, m, hotPower, "400", "within the metal's hysteresis")
		applied(t, m, hold("gpu1.temp0", "86.9"))
		clk.Advance(2 * time.Second)
		wantValue(t, m, hotPower, "700", "back from the metal's number")
	})
}

// A change is judged at once, in its own batch, with no tick.
func TestThresholdBatches(t *testing.T) {
	m := build(t, rigOpts{hw: hotHardware(), state: hotOn()})
	number, metal := statekey.LimitNumber("gpu1.temp0", upCritical), statekey.MetalLimit("gpu1.temp0", upCritical)
	applied(t, m, hold("gpu1.temp0", "88"))
	seq := m.View().Seq()
	down, back := setThreshold("gpu1.temp0", upCritical, "86"), cmd(operator, machine.ClearThresholds{Signal: "gpu1.temp0",
		Limit: upCritical})
	applied(t, m, down, down, back, back)
	wantBatches(t, since(t, m, seq),
		batch(down, epoch, set(metal, "90"), set(number, "86"), set(critical, statekey.SinceText(epoch, "88"))),
		batch(back, epoch, gone(metal), over(critical, "88"), set(number, "90")))
	wantThresholds(t, m, "given back")
}

func TestThresholdHysteresis(t *testing.T) {
	m := build(t, rigOpts{hw: hotHardware(), state: hotOn()})
	applied(t, m, setThreshold("gpu1.temp0", upHysteresis, "10"), hold("gpu1.temp0", "95"), hold("gpu1.temp0", "80"))
	wantHeld(t, m, "back by as much as the hysteresis", "l:gpu1.temp0.upper-caution=95", "l:gpu1.temp0.upper-critical=95")
	wantThresholds(t, m, "one side's", "m:gpu1.temp0.upper-caution=85", "m:gpu1.temp0.upper-critical=90",
		"q:gpu1.temp0.upper-hysteresis=10")
	applied(t, m, setThreshold("gpu1.temp0", upHysteresis, "3.0"))
	wantHeld(t, m, "the first hysteresis again")
	wantThresholds(t, m, "the first hysteresis again")
}

func TestThresholdsRefused(t *testing.T) {
	m := build(t, rigOpts{hw: hotHardware(), state: hotOn()})
	seq := m.View().Seq()
	refusedBy(t, m, setThreshold("gpu1.temp0", upCritical, "84"), machine.LimitOrder)
	refusedBy(t, m, setThreshold("gpu1.temp0", upHysteresis, "80"), machine.LimitOrder)
	refusedAll(t, m, machine.Invalid, setThreshold("gpu1.power", upCritical, "84"), setThreshold("gpu1.temp0", upFatal, "120"),
		setThreshold("gpu1.temp0", upCritical, "hot"), setThreshold("gpu1.temp0", upCritical, "90.0000001"),
		setThreshold("gpu1.temp0", upHysteresis, "-1"), setThreshold("gpu1.temp0", upHysteresis, ""),
		cmd(bmc, machine.SetThresholds{Signal: "gpu1.temp0"}), cmd(bmc, machine.ClearThresholds{Limit: upCritical}),
		cmd(bmc, machine.ClearThresholds{Signal: "gpu1.temp0", Limit: upFatal}))
	nothingPublished(t, m, seq, "what is refused")
	applied(t, m, cmd(bmc, machine.SetThresholds{Signal: "gpu1.temp0",
		Numbers: map[string]string{upCaution: "95", upCritical: "99"}}))
	wantThresholds(t, m, "both at once", "m:gpu1.temp0.upper-caution=85", "m:gpu1.temp0.upper-critical=90",
		"q:gpu1.temp0.upper-caution=95", "q:gpu1.temp0.upper-critical=99")
	refusedBy(t, m, cmd(bmc, machine.ClearThresholds{Signal: "gpu1.temp0", Limit: upCritical}), machine.LimitOrder)
}

// ranged is a machine of hotHardware, the sensors of whose GPU tell what is in r.
func ranged(t *testing.T, r machine.Range) *machine.Core {
	t.Helper()
	m, err := machine.New(machine.Config{SKU: "rig", Hardware: hotHardware(), State: hotOn(), Clock: clock.NewDriven(epoch),
		History: 8, Ranges: map[string]machine.Range{"gpu1.temp0": r}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Stop)
	return m
}

// A threshold is one that the sensors of the signal can tell, whatever the metal's number is.
func TestThresholdRange(t *testing.T) {
	m := ranged(t, machine.Range{Low: 0, High: 88_500_000})
	refusedBy(t, m, setThreshold("gpu1.temp0", upCritical, "88.500001"), machine.LimitRange)
	refusedBy(t, m, setThreshold("gpu1.temp0", statekey.LowerCaution, "-0.000001"), machine.LimitRange)
	applied(t, m, setThreshold("gpu1.temp0", upCritical, "88.5"), setThreshold("gpu1.temp0", statekey.LowerCaution, "0"),
		cmd(bmc, machine.ClearThresholds{Signal: "gpu1.temp0"}), setThreshold("bay.temp0", upFatal, "999"))
	wantThresholds(t, m, "of a signal with no range", "m:bay.temp0.upper-fatal=60", "q:bay.temp0.upper-fatal=999")
}

// Thresholds are kept without power and over a reset, but where the hardware says otherwise.
func TestThresholdsKept(t *testing.T) {
	events := map[string][]machine.Command{
		"a reset of the controller": {cmd(operator, machine.Reset{Target: "bmc", Class: machine.ControllerReset})},
		"a loss of AC":              {cmd(operator, machine.Feed{Feed: "feed-a"})},
	}
	for name, acts := range events {
		for volatile, want := range map[bool][]string{false: {"m:gpu1.temp0.upper-critical=90", "q:gpu1.temp0.upper-critical=99"},
			true: nil} {
			hw := hotHardware()
			hw.Thresholds = &platform.Thresholds{Volatile: volatile}
			m := build(t, rigOpts{hw: hw, state: hotOn()})
			applied(t, m, setThreshold("gpu1.temp0", upCritical, "99"))
			applied(t, m, acts...)
			wantThresholds(t, m, fmt.Sprintf("%s, volatile %v", name, volatile), want...)
		}
	}
}

func TestThresholdSnapshot(t *testing.T) {
	level := func(critical string, edit func(*platform.LimitRule)) *machine.Core {
		hw := ratedHardware()
		r := hw.Limits["gpu-hot"]
		r.UpperCritical = limitOf(critical)
		if edit != nil {
			edit(&r)
		}
		hw.Limits["gpu-hot"] = r
		return build(t, rigOpts{hw: hw, state: hotOn()})
	}
	from := level("90", nil)
	applied(t, from, setThreshold("gpu1.temp0", upCritical, "100"), setThreshold("gpu1.temp0", upHysteresis, "4"),
		hold("gpu1.temp0", "95"))
	blob := saved(t, from)
	for _, c := range []struct {
		name  string
		to    *machine.Core
		want  []string
		power string // of the GPU, by the metal's number
	}{
		{"the same level", level("90", nil), []string{"m:gpu1.temp0.upper-caution=85 past", "m:gpu1.temp0.upper-critical=90 past",
			"q:gpu1.temp0.upper-critical=100", "q:gpu1.temp0.upper-hysteresis=4"}, "400"},
		{"a level whose metal has another number", level("96", nil), []string{"m:gpu1.temp0.upper-caution=85 past",
			"m:gpu1.temp0.upper-critical=96", "q:gpu1.temp0.upper-critical=100", "q:gpu1.temp0.upper-hysteresis=4"}, "700"},
		{"a level that they are out of order at", level("120", func(r *platform.LimitRule) { r.UpperCaution = limitOf("110") }),
			[]string{"q:gpu1.temp0.upper-caution=110", "q:gpu1.temp0.upper-critical=120"}, "700"},
	} {
		mustRestore(t, c.to, blob)
		wantThresholds(t, c.to, c.name, c.want...)
		applied(t, c.to, cmd(operator, machine.SetInput{Quantity: "bay.temp0", Text: "26"}))
		if again := saved(t, c.to); c.name == "the same level" {
			mustRestore(t, c.to, again)
			wantThresholds(t, c.to, "saved once more", c.want...)
		}
	}
	t.Run("a level with no such limit has none of its threshold", func(t *testing.T) {
		hw := hotHardware()
		delete(hw.Limits, "gpu-hot")
		hw.Signals = maps.Clone(hw.Signals)
		hw.Signals["gpu1.power"] = platform.Signal{From: "700"}
		plain := build(t, rigOpts{hw: hotHardware(), state: hotOn()})
		applied(t, plain, setThreshold("gpu1.temp0", upCritical, "100"), setThreshold("gpu1.temp0", upHysteresis, "4"))
		to := build(t, rigOpts{hw: hw, state: hotOn()})
		if err := to.Restore(bytes.NewReader(saved(t, plain))); err != nil {
			t.Fatal(err)
		}
		for k := range everything(to) {
			if k.Class() == statekey.MetalLimitKey || k == statekey.LimitNumber("gpu1.temp0", upCritical) ||
				strings.HasSuffix(k.String(), "-hysteresis") {
				t.Errorf("it holds %s", k)
			}
		}
	})
}

// A number is held in one form, whatever form it was given in, by an act and by a snapshot.
func TestThresholdForm(t *testing.T) {
	numbers := map[string]string{upCaution: "0084.250000", upCritical: "085.50", upHysteresis: "05", statekey.LowerCaution: "-0"}
	want := []string{"m:gpu1.temp0.lower-caution=5", "m:gpu1.temp0.upper-caution=85", "m:gpu1.temp0.upper-critical=90",
		"q:gpu1.temp0.lower-caution=0", "q:gpu1.temp0.upper-caution=84.25", "q:gpu1.temp0.upper-critical=85.5",
		"q:gpu1.temp0.upper-hysteresis=5"}
	m := build(t, rigOpts{hw: hotHardware(), state: hotOn()})
	applied(t, m, cmd(bmc, machine.SetThresholds{Signal: "gpu1.temp0", Numbers: numbers}))
	wantThresholds(t, m, "as they were set", want...)

	blob := saved(t, m)
	for word, was := range map[string]string{upCaution: "84.25", upCritical: "85.5", upHysteresis: "5",
		statekey.LowerCaution: "0"} {
		k := string(statekey.LimitNumber("gpu1.temp0", word))
		old := fmt.Sprintf(`"%s":{"text":"%s"`, k, was)
		if !bytes.Contains(blob, []byte(old)) {
			t.Fatalf("the snapshot has no %s:\n%s", old, blob)
		}
		blob = bytes.ReplaceAll(blob, []byte(old), []byte(fmt.Sprintf(`"%s":{"text":"%s"`, k, numbers[word])))
	}
	to := build(t, rigOpts{hw: hotHardware(), state: hotOn()})
	mustRestore(t, to, blob)
	wantThresholds(t, to, "as they were restored", want...)

	first := saved(t, build(t, rigOpts{hw: hotHardware(), state: hotOn()}))
	was, now := []byte(`"q:gpu1.temp0.upper-critical":{"text":"90"`), []byte(`"q:gpu1.temp0.upper-critical":{"text":"090.0"`)
	if !bytes.Contains(first, was) {
		t.Fatalf("the snapshot has no %s:\n%s", was, first)
	}
	mustRestore(t, to, bytes.Replace(first, was, now, 1))
	wantThresholds(t, to, "unchanged, in another form")
}

// A hysteresis is one that a sensor can tell, and that lets a reading be back from each limit of its side.
func TestThresholdHysteresisRange(t *testing.T) {
	low := statekey.LowerHysteresis
	m := ranged(t, machine.Range{Low: 0, High: 200_000_000, Hysteresis: 40_000_000})
	refusedAt(t, m, setThreshold("gpu1.temp0", upHysteresis, "40.000001"), machine.LimitRange, upHysteresis)
	refusedAt(t, m, setThreshold("gpu1.temp0", low, "40.5"), machine.LimitRange, low)
	applied(t, m, setThreshold("gpu1.temp0", upHysteresis, "40"), setThreshold("gpu1.temp0", low, "40"))
	refusedAt(t, m, setThreshold("gpu1.temp0", upCaution, "40"), machine.LimitRange, upCaution)
	wantThresholds(t, m, "the widest", "m:gpu1.temp0.lower-caution=5", "m:gpu1.temp0.upper-caution=85",
		"m:gpu1.temp0.upper-critical=90", "q:gpu1.temp0.lower-hysteresis=40", "q:gpu1.temp0.upper-hysteresis=40")
	applied(t, m, cmd(bmc, machine.ClearThresholds{Signal: "gpu1.temp0"}))
	wantThresholds(t, m, "given back")

	m = ranged(t, machine.Range{Low: 20_000_000, High: 95_000_000})
	refusedAt(t, m, setThreshold("gpu1.temp0", upHysteresis, "65"), machine.LimitRange, upHysteresis)
	refusedAt(t, m, setThreshold("gpu1.temp0", low, "90"), machine.LimitRange, low)
	applied(t, m, setThreshold("gpu1.temp0", upHysteresis, "64.999999"))

	// Of a signal that no sensor of IPMI tells, a limit above zero is over at zero at the latest.
	m = build(t, rigOpts{hw: hotHardware(), state: hotOn()})
	refusedAt(t, m, setThreshold("bay.temp0", upHysteresis, "40"), machine.LimitRange, upHysteresis)
	applied(t, m, setThreshold("bay.temp0", upHysteresis, "39.5"))
}

// The metal's own number is taken where no sensor can tell it, and the one beside it is judged as ever.
func TestThresholdOfTheMetalPastTheRange(t *testing.T) {
	m := ranged(t, machine.Range{Low: 0, High: 88_500_000})
	applied(t, m, cmd(bmc, machine.SetThresholds{Signal: "gpu1.temp0",
		Numbers: map[string]string{upCaution: "80", upCritical: "90.0"}}))
	wantThresholds(t, m, "with the metal's own", "m:gpu1.temp0.upper-caution=85", "q:gpu1.temp0.upper-caution=80")
	refusedAt(t, m, cmd(bmc, machine.SetThresholds{Signal: "gpu1.temp0",
		Numbers: map[string]string{upCaution: "81", upCritical: "91"}}), machine.LimitRange, upCritical)
}

// Which of the numbers of an act is at fault is told by the act alone.
func TestThresholdAtFault(t *testing.T) {
	m := build(t, rigOpts{hw: hotHardware(), state: hotOn()})
	set := func(numbers map[string]string) machine.Command {
		return cmd(bmc, machine.SetThresholds{Signal: "gpu1.temp0", Numbers: numbers})
	}
	refusedAt(t, m, set(map[string]string{upCaution: "95"}), machine.LimitOrder, upCaution)
	refusedAt(t, m, set(map[string]string{statekey.LowerCaution: "6", upCritical: "80"}), machine.LimitOrder, upCritical)
	refusedAt(t, m, set(map[string]string{upCaution: "86", upHysteresis: "82"}), machine.LimitOrder, upHysteresis)
}

// The wider hysteresis of the two sides is what a reading has to be back by from both.
func TestThresholdWiderHysteresis(t *testing.T) {
	m := build(t, rigOpts{hw: hotHardware(), state: hotOn()})
	for _, side := range []string{statekey.LowerHysteresis, upHysteresis} {
		refusedBy(t, m, setThreshold("gpu1.temp0", side, "80"), machine.LimitOrder)
		applied(t, m, setThreshold("gpu1.temp0", side, "79"), cmd(bmc, machine.ClearThresholds{Signal: "gpu1.temp0"}))
	}
}

// A limit that is given back is passed where the metal is past it by its hysteresis alone.
func TestThresholdGivenBackWithinHysteresis(t *testing.T) {
	m := build(t, rigOpts{hw: hotHardware(), state: hotOn()})
	applied(t, m, hold("gpu1.temp0", "95"), setThreshold("gpu1.temp0", upCritical, "100"), hold("gpu1.temp0", "88"))
	wantHeld(t, m, "told by the threshold", "l:gpu1.temp0.upper-caution=95")
	applied(t, m, cmd(operator, machine.ClearThresholds{Signal: "gpu1.temp0", Limit: upCritical}))
	wantHeld(t, m, "given back", "l:gpu1.temp0.upper-caution=95", "l:gpu1.temp0.upper-critical=88")
}

// At a level that has none of a changed threshold, what was passed of it is forgotten and judged anew.
func TestThresholdRestoredToAnotherNumber(t *testing.T) {
	from := build(t, rigOpts{hw: hotHardware(), state: hotOn()})
	applied(t, from, setThreshold("gpu1.temp0", upCritical, "86"), hold("gpu1.temp0", "95"), hold("gpu1.temp0", "88"))
	hw := hotHardware()
	r := hw.Limits["gpu-hot"]
	r.UpperCaution, r.UpperCritical = limitOf("87"), limitOf("90")
	hw.Limits["gpu-hot"] = r // whose caution is past the threshold, so that this machine's own numbers hold
	to := build(t, rigOpts{hw: hw, state: hotOn()})
	mustRestore(t, to, saved(t, from))
	wantValue(t, to, statekey.LimitNumber("gpu1.temp0", upCritical), "90", "restored")
	wantHeld(t, to, "by the numbers of this level", "l:gpu1.temp0.upper-caution=88")
}

// The thresholds are of one controller, whatever another powers: its reset alone forgets them, and it alone gives all back.
func TestThresholdsOfOneController(t *testing.T) {
	hw := hotHardware()
	hw.Thresholds = &platform.Thresholds{Volatile: true}
	hw.Wiring = map[string]platform.Wiring{"bmc": {Power: "host"}, "satellite": {Power: "host"}, "plain": {}}
	m := build(t, rigOpts{hw: hw, state: hotOn()})
	kept := []string{"m:gpu1.temp0.upper-critical=90", "q:gpu1.temp0.upper-critical=99"}
	reset := func(id string) machine.Command {
		return cmd(operator, machine.Reset{Target: id, Class: machine.ControllerReset})
	}
	applied(t, m, setThreshold("gpu1.temp0", upCritical, "99"), reset("satellite"), reset("plain"))
	wantThresholds(t, m, "after a reset of the others", kept...)
	for _, id := range []string{"satellite", "plain"} {
		mustDo(t, m, cmd(machine.Source{Kind: machine.Controller, ID: id}, machine.ClearThresholds{}), machine.Unreachable)
	}
	wantThresholds(t, m, "after the others gave all back", kept...)
	applied(t, m, reset("bmc"))
	wantThresholds(t, m, "after its own reset")
}
