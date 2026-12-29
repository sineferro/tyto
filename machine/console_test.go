// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

func say(computer, text string) machine.Command {
	return cmd(operator, machine.ConsoleWrite{Computer: computer, Text: text})
}

// wantOutput requires a read of host's output after a position to give text, starting at from.
func wantOutput(t testing.TB, m *machine.Core, after uint64, text string, from uint64, why string) {
	t.Helper()
	if b, at, _ := m.Output("host", after); string(b) != text || at != from {
		t.Errorf("%s: the output after %d is %q from %d, want %q from %d", why, after, b, at, text, from)
	}
}

// wantTyped requires the host to read text of what was typed to it.
func wantTyped(t testing.TB, m *machine.Core, text, why string) {
	t.Helper()
	if b, ok := m.Typed("host"); string(b) != text || !ok {
		t.Errorf("%s: the host reads %q, %v, want %q", why, b, ok, text)
	}
}

// mustType types text to the host and requires all of it to be taken.
func mustType(t testing.TB, m *machine.Core, text string) {
	t.Helper()
	b := []byte(text)
	if took, running := m.Type("host", b); !took || !running {
		t.Fatalf("typing %q: taken %v, running %v, want it taken by a host that runs", text, took, running)
	}
	clear(b) // the caller's to use again
}

// wantType types text to computer and requires it to say whether it took that and whether it runs.
func wantType(t testing.TB, m *machine.Core, computer, text string, took, running bool) {
	t.Helper()
	if got, runs := m.Type(computer, []byte(text)); got != took || runs != running {
		t.Errorf("typing %d bytes to %s: taken %v, running %v, want %v, %v", len(text), computer, got, runs, took, running)
	}
}

// twins is two computers that are on.
func twins() rigOpts {
	return rigOpts{hw: twinHardware(), state: map[statekey.Key]machine.Value{nodePower: valid(statekey.Main),
		hostPower: valid(statekey.PowerOn), armPower: valid(statekey.PowerOn)}}
}

func woken(more <-chan struct{}) bool {
	select {
	case <-more:
		return true
	default:
		return false
	}
}

func TestConsoleOutput(t *testing.T) {
	t.Run("a reader is given what is kept after its position, and told by where it starts what was dropped", func(t *testing.T) {
		const bound = 10
		defer machine.SetConsole(bound, bound)()
		m := build(t, rigOpts{})
		var all string
		for i, n := range []int{3, 7, 1, 4, 9, 10, 11, 25, 2} {
			text := strings.Repeat(string(rune('a'+i)), n)
			applied(t, m, say("host", text))
			all += text
			kept := max(len(all)-bound, 0)
			for after := 0; after <= len(all); after++ {
				from := max(after, kept)
				wantOutput(t, m, uint64(after), all[from:], uint64(from), fmt.Sprintf("write %d", i))
			}
			wantOutput(t, m, ^uint64(0), "", uint64(len(all)), "a position past the end")
		}
	})
	t.Run("what a reader is given is its own", func(t *testing.T) {
		m := build(t, rigOpts{})
		applied(t, m, say("host", "abc"))
		b, _, _ := m.Output("host", 0)
		b[0] = 'X'
		_ = append(b, '!')
		applied(t, m, say("host", "def"))
		wantOutput(t, m, 0, "abcdef", 0, "after the reader changed its bytes")
	})
	t.Run("a write wakes every reader of its computer's console, and none of another's", func(t *testing.T) {
		m := build(t, twins())
		_, _, one := m.Output("host", 0)
		_, _, two := m.Output("host", 7)
		_, _, other := m.Output("arm", 0)
		if woken(one) {
			t.Fatal("a reader is woken before any write")
		}
		applied(t, m, say("host", "x"))
		if !woken(one) || !woken(two) || woken(other) || other == nil {
			t.Error("want both readers of the host's console woken, and the other computer's waiting")
		}
		if b, _, _ := m.Output("arm", 0); len(b) != 0 {
			t.Errorf("the other computer's console holds %q", b)
		}
	})
	t.Run("a write publishes no event, and wakes no reader of them", func(t *testing.T) {
		m := build(t, rigOpts{})
		seq := m.View().Seq()
		_, more, _ := m.Events(seq)
		applied(t, m, say("host", "x"))
		nothingPublished(t, m, seq, "a console write")
		if woken(more) {
			t.Error("it woke a reader of the events")
		}
	})
	t.Run("a stop wakes a waiting reader, which still reads what was written and then has nothing to wait on",
		func(t *testing.T) {
			m := build(t, rigOpts{})
			applied(t, m, say("host", "last words"))
			_, _, more := m.Output("host", 10)
			m.Stop()
			waitMore(t, more)
			wantOutput(t, m, 0, "last words", 0, "after the stop")
			if _, _, more := m.Output("host", 10); more != nil {
				t.Error("a stopped machine gives a reader a channel to wait on")
			}
			mustDo(t, m, say("host", "x"), machine.Invalid)
			if _, ok := m.Typed("host"); ok {
				t.Error("a stopped machine's host reads what was typed")
			}
			wantType(t, m, "host", "x", false, false)
		})
	t.Run("a computer the machine has not, and a text out of bounds, are invalid; only the operator writes", func(t *testing.T) {
		m := build(t, rigOpts{})
		for _, c := range []machine.Command{say("gpu1", "x"), say("host", ""), say("host", strings.Repeat("x", 4<<10+1))} {
			mustDo(t, m, c, machine.Invalid)
		}
		applied(t, m, say("host", strings.Repeat("x", 4<<10)))
		mustDo(t, m, cmd(bmc, machine.ConsoleWrite{Computer: "host", Text: "x"}), machine.Unreachable)
		if b, _, more := m.Output("gpu1", 0); b != nil || more != nil {
			t.Error("a part that is no computer has a console")
		}
		if _, ok := m.Typed("gpu1"); ok {
			t.Error("a part that is no computer reads what was typed")
		}
		wantType(t, m, "gpu1", "x", false, false)
	})
}

func TestConsoleBounds(t *testing.T) {
	m := build(t, rigOpts{})
	for range 17 {
		applied(t, m, say("host", strings.Repeat("x", 4<<10)))
	}
	if b, from, _ := m.Output("host", 0); len(b) != 64<<10 || from != 4<<10 {
		t.Errorf("of 68 KiB the console keeps %d bytes from %d, want the last 64 KiB", len(b), from)
	}
	wantType(t, m, "host", strings.Repeat("x", 4<<10+1), false, true)
	wantType(t, m, "host", strings.Repeat("x", 4<<10), true, true)
}

func TestConsoleTyped(t *testing.T) {
	t.Run("the host reads what was typed once, in order and byte for byte", func(t *testing.T) {
		m := build(t, rigOpts{})
		wantTyped(t, m, "", "before anything is typed")
		for _, s := range []string{"ls", "\r", "\xff\x00\x1b"} {
			mustType(t, m, s)
		}
		wantTyped(t, m, "ls\r\xff\x00\x1b", "the first read")
		wantTyped(t, m, "", "the second read")
		wantOutput(t, m, 0, "", 0, "what was typed is no output")
	})
	t.Run("the host takes what fits whole and no part of what does not, and more once it has read", func(t *testing.T) {
		defer machine.SetConsole(10, 10)()
		m := build(t, rigOpts{})
		mustType(t, m, "1234567")
		wantType(t, m, "host", "abcd", false, true)
		mustType(t, m, "abc")
		wantType(t, m, "host", "d", false, true)
		mustType(t, m, "")
		wantTyped(t, m, "1234567abc", "at the bound")
		mustType(t, m, "de")
		wantTyped(t, m, "de", "once read")
	})
}

// A host writes and is typed to only while it runs.
func TestConsoleRunning(t *testing.T) {
	const transition = 10 * time.Second
	opts := func(state map[statekey.Key]machine.Value) rigOpts {
		return rigOpts{state: state, hosts: none(machine.OSDelays), delays: map[string]machine.Delays{"host": {
			On: transition, Off: transition,
			Resets: map[machine.ResetClass]time.Duration{machine.HostReset: transition, machine.DCCycle: transition}}}}
	}
	for _, c := range []struct {
		name          string
		state         map[statekey.Key]machine.Value
		do            []machine.Command
		wait          time.Duration
		during, after bool // whether it runs at wait after do, and once all that do started has ended
	}{
		{"on", powered(), nil, 0, true, true},
		{"off", standby(), nil, 0, false, false},
		{"without AC", dark(), nil, 0, false, false},
		{"powering on", standby(), []machine.Command{hostOn}, 0, false, true},
		{"in POST", standby(), []machine.Command{hostOn}, transition, true, true},
		{"powering off", powered(), []machine.Command{hostOff}, 0, true, false},
		{"in a shutdown its OS delays", powered(), []machine.Command{shutdown}, 0, true, false},
		{"in a restart its OS delays", powered(), []machine.Command{restart}, 0, true, true},
		{"in a reset", powered(), []machine.Command{reset(bmc, machine.HostReset)}, 0, false, true},
		{"in a DC cycle", powered(), []machine.Command{reset(bmc, machine.DCCycle)}, 0, false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, clk := driven(t, opts(c.state))
			applied(t, m, c.do...)
			clk.Advance(c.wait)
			for _, runs := range []bool{c.during, c.after} {
				want := machine.Applied
				if !runs {
					want = machine.Refused
				}
				wantRunning(t, m, "host", runs, "before anything is asked of it")
				mustDo(t, m, say("host", "x"), want)
				wantType(t, m, "host", "x", runs, runs)
				clk.Advance(time.Hour)
			}
		})
	}
	t.Run("a transition due by now has ended, though its timer has not fired", func(t *testing.T) {
		l := &laggard{now: epoch}
		o := opts(standby())
		o.clk = l
		m := build(t, o)
		applied(t, m, hostOn)
		l.set(epoch.Add(transition))
		mustType(t, m, "x")
		wantRunning(t, m, "host", true, "once it was typed to")
		applied(t, m, hostOff)
		l.set(epoch.Add(2 * transition))
		wantTyped(t, m, "", "once its power-off is due")
	})
}

// wantRunning requires m to say whether computer's host runs, and gives what wakes a reader once that changes.
func wantRunning(t testing.TB, m *machine.Core, computer string, want bool, why string) <-chan struct{} {
	t.Helper()
	on, changed := m.Running(computer)
	if on != want {
		t.Errorf("%s: %s runs: %v, want %v", why, computer, on, want)
	}
	return changed
}

// Whoever waits is told once a host starts to run or stops, whether the machine's state changed with it or not.
func TestConsoleRunningTold(t *testing.T) {
	const transition = 10 * time.Second
	slow := map[string]machine.Delays{"host": {On: transition, Off: transition,
		Resets: map[machine.ResetClass]time.Duration{machine.HostReset: transition, machine.DCCycle: transition}}}
	for _, c := range []struct {
		name   string
		state  map[statekey.Key]machine.Value
		do     machine.Command
		at     bool // whether it runs as do is applied
		after  bool
		silent bool // the machine publishes nothing as what do started ends
	}{
		{"a power-on", standby(), hostOn, false, true, false},
		{"a power-off", powered(), hostOff, true, false, false},
		{"a reset of the host", powered(), reset(bmc, machine.HostReset), false, true, true},
		{"a DC cycle", powered(), reset(bmc, machine.DCCycle), false, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, clk := driven(t, rigOpts{state: c.state, delays: slow})
			mustDo(t, m, freezes, machine.Applied) // or its first boot would publish that
			on, changed := m.Running("host")
			step := func(what string, want bool) {
				t.Helper()
				if woken(changed) != (on != want) {
					t.Errorf("%s: a reader is told: %v, though it runs: %v, and did: %v", what, woken(changed), want, on)
				}
				on, changed = want, wantRunning(t, m, "host", want, what)
			}
			applied(t, m, c.do)
			step("as it is asked", c.at)
			clk.Advance(transition - 1)
			step("short of its end", c.at)
			_, published, _ := m.Events(m.View().Seq())
			clk.Advance(1)
			if woken(published) == c.silent {
				t.Errorf("at its end the machine published something: %v, want %v", woken(published), !c.silent)
			}
			step("at its end", c.after)
			applied(t, m, cmd(operator, machine.Reseat{Component: "gpu1"}))
			step("after what is none of the host's", c.after)
		})
	}
	t.Run("one computer's is not another's", func(t *testing.T) {
		m := build(t, twins())
		host := wantRunning(t, m, "host", true, "before")
		arm := wantRunning(t, m, "arm", true, "before")
		applied(t, m, cmd(armBMC, machine.Power{Computer: "arm", Op: machine.Off}))
		if woken(host) || !woken(arm) {
			t.Errorf("told of the host: %v, and of the other computer: %v; want the other's alone", woken(host), woken(arm))
		}
		wantRunning(t, m, "host", true, "after")
		wantRunning(t, m, "arm", false, "after")
	})
	t.Run("a restore", func(t *testing.T) {
		m := build(t, rigOpts{})
		snap := saved(t, m)
		applied(t, m, hostOff)
		changed := wantRunning(t, m, "host", false, "off")
		mustRestore(t, m, snap)
		if !woken(changed) {
			t.Error("a restore that has it run tells no one")
		}
		wantRunning(t, m, "host", true, "restored")
	})
	t.Run("a stop, after which there is nothing to wait on", func(t *testing.T) {
		m := build(t, rigOpts{})
		_, changed := m.Running("host")
		m.Stop()
		waitMore(t, changed)
		if wantRunning(t, m, "host", false, "stopped") != nil {
			t.Error("a stopped machine gives a reader a channel to wait on")
		}
	})
	t.Run("a part that is no computer never runs", func(t *testing.T) {
		if wantRunning(t, build(t, rigOpts{}), "gpu1", false, "a part") != nil {
			t.Error("there is a channel to wait on")
		}
	})
}

// What was typed and not read is the host's, so it goes when the host loses its state; what the host wrote has left it.
func TestConsoleLosses(t *testing.T) {
	off := cmd(operator, machine.Feed{Feed: "feed-a"})
	on := cmd(operator, machine.Feed{Feed: "feed-a", On: true})
	unchartedLoss := rigHardware()
	delete(unchartedLoss.Statechart["host"].ParentEvents, "ac-loss")
	for _, c := range []struct {
		name string
		do   []machine.Command
		opts rigOpts
		lost bool
	}{
		{"a power-off", []machine.Command{hostOff, hostOn}, rigOpts{}, true},
		{"a host reset", []machine.Command{reset(bmc, machine.HostReset)}, rigOpts{}, true},
		{"a DC cycle", []machine.Command{reset(bmc, machine.DCCycle)}, rigOpts{}, true},
		{"an AC cycle", []machine.Command{reset(operator, machine.ACCycle)}, rigOpts{}, true},
		{"an AC loss", []machine.Command{off, on, hostOn}, rigOpts{}, true},
		{"an AC loss the host's chart says nothing of", []machine.Command{off, on, hostOn}, rigOpts{hw: unchartedLoss}, true},
		{"its OS restarting it", []machine.Command{restart}, rigOpts{hosts: map[string]machine.Host{
			"host": {OS: machine.OSHonours}}}, true},
		{"a controller's reset", []machine.Command{cmd(bmc, machine.Reset{Target: "bmc", Class: machine.ControllerReset})},
			rigOpts{}, false},
		{"an NMI", []machine.Command{nmi}, rigOpts{}, false},
		{"a part's reseat", []machine.Command{cmd(operator, machine.Reseat{Component: "gpu1"})}, rigOpts{}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := build(t, c.opts)
			applied(t, m, say("host", "before "))
			mustType(t, m, "typed")
			_, _, more := m.Output("host", 7)
			applied(t, m, c.do...)
			want := "typed"
			if c.lost {
				want = ""
			}
			wantTyped(t, m, want, "after it")
			if woken(more) {
				t.Error("it woke a reader of the output, which has nothing new")
			}
			applied(t, m, say("host", "after"))
			waitMore(t, more)
			wantOutput(t, m, 0, "before after", 0, "after it")
		})
	}
	t.Run("a power-off its controller's hook withholds loses nothing", func(t *testing.T) {
		m := build(t, rigOpts{})
		m.Hook("bmc", &recorder{decline: func(machine.Command) bool { return true }})
		mustType(t, m, "typed")
		applied(t, m, hostOff)
		wantTyped(t, m, "typed", "after it")
	})
	t.Run("one computer's power-off leaves another's", func(t *testing.T) {
		m := build(t, twins())
		mustType(t, m, "typed")
		applied(t, m, cmd(armBMC, machine.Power{Computer: "arm", Op: machine.Off}))
		wantTyped(t, m, "typed", "after it")
	})
}

func TestConsoleSnapshot(t *testing.T) {
	t.Run("a snapshot holds nothing of a console, and a restore drops what was typed and leaves the output", func(t *testing.T) {
		m := build(t, rigOpts{})
		snap := saved(t, m)
		applied(t, m, say("host", "written"))
		mustType(t, m, "typed")
		if !bytes.Equal(saved(t, m), snap) {
			t.Error("the console changed the snapshot")
		}
		wantTyped(t, m, "typed", "after a save")
		mustType(t, m, "more")
		mustRestore(t, m, snap)
		wantTyped(t, m, "", "after the restore")
		wantOutput(t, m, 0, "written", 0, "after the restore")
	})
	t.Run("a refused restore drops nothing", func(t *testing.T) {
		m := build(t, rigOpts{})
		mustType(t, m, "typed")
		if err := m.Restore(strings.NewReader("{}")); err == nil {
			t.Fatal("an empty snapshot restored")
		}
		wantTyped(t, m, "typed", "after it")
	})
}

func TestTakeConsoles(t *testing.T) {
	t.Run("a machine goes on with the consoles of the one it replaces, positions and all", func(t *testing.T) {
		defer machine.SetConsole(10, 10)()
		old, m := build(t, rigOpts{}), build(t, rigOpts{})
		applied(t, old, say("host", "0123456789abc"))
		mustType(t, old, "typed")
		_, _, more := m.Output("host", 0)
		m.TakeConsoles(old)
		waitMore(t, more)
		applied(t, old, say("host", "lost"))
		applied(t, m, say("host", "def"))
		wantOutput(t, m, 0, "6789abcdef", 6, "after it")
		wantTyped(t, m, "typed", "after it")
	})
	t.Run("a computer it lacks, or whose host does not run on it, is typed nothing", func(t *testing.T) {
		old := build(t, twins())
		m := build(t, rigOpts{state: standby()})
		mustType(t, old, "typed")
		m.TakeConsoles(old)
		wantTyped(t, m, "", "a host that is off")
		if _, _, more := m.Output("arm", 0); more != nil {
			t.Error("a computer the machine lacks has a console")
		}
	})
}

// A reader that keeps up with a running host loses no byte, or knows how many it lost, and the host never waits for it.
func TestConsoleStream(t *testing.T) {
	defer machine.SetConsole(64, 64)()
	m := build(t, rigOpts{})
	var all []byte
	var texts []string
	for i := range 500 {
		text := fmt.Sprintf("line %d\r\n", i)
		texts, all = append(texts, text), append(all, text...)
	}
	wrote := make(chan bool)
	go func() {
		ok := !slices.ContainsFunc(texts, func(s string) bool { return m.Do(say("host", s)).Outcome != machine.Applied })
		wrote <- ok
	}()
	for next := uint64(0); next < uint64(len(all)); {
		b, from, more := m.Output("host", next)
		if from < next || !bytes.HasPrefix(all[from:], b) {
			t.Fatalf("after %d a reader is given %q from %d, not what the host wrote there", next, b, from)
		}
		if next = from + uint64(len(b)); len(b) == 0 {
			waitMore(t, more)
		}
	}
	if !<-wrote {
		t.Error("a write was not applied")
	}
}
