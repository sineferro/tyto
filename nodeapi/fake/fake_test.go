// SPDX-License-Identifier: BSD-3-Clause

package fake_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform/statekey"

	"github.com/sineferro/tyto/nodeapi"
	"github.com/sineferro/tyto/nodeapi/bodies"
	"github.com/sineferro/tyto/nodeapi/fake"
	"github.com/sineferro/tyto/nodeapi/nodetest"
)

var epoch = time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)

func tray() fake.Config {
	return fake.Config{Feed: "feed-a", Links: map[string]int{"nv0": 4, "nv1": 1}, Detectors: []string{"leak0"},
		Load: "q:chassis.power"}
}

func TestBehaves(t *testing.T) {
	t.Run("on a driven clock", func(t *testing.T) {
		nodetest.Behaves(t, func(*testing.T) nodetest.Rig {
			d := clock.NewDriven(epoch)
			return nodetest.Rig{Node: fake.New(d, tray()), Pass: d.Advance, Feed: "feed-a", Link: "nv0", Other: "nv1"}
		})
	})
	t.Run("on the wall's", func(t *testing.T) {
		nodetest.Behaves(t, func(*testing.T) nodetest.Rig {
			return nodetest.Rig{Node: fake.New(clock.Real(), tray()), Pass: time.Sleep, Feed: "feed-a", Link: "nv0",
				Other: "nv1"}
		})
	})
}

func TestInputs(t *testing.T) {
	cfg := tray()
	cfg.Inputs = []string{"shelf.load", "shelf.inlet"}
	d := clock.NewDriven(epoch)
	nodetest.TakesInputs(t, nodetest.Rig{Node: fake.New(d, cfg), Pass: d.Advance, Feed: "feed-a"}, "shelf.load", "shelf.inlet")
}

func TestAReaderIsToldLess(t *testing.T) {
	d := clock.NewDriven(epoch)
	nodetest.TellsAReaderLess(t, nodetest.Rig{Node: fake.New(d, tray()), Pass: d.Advance, Feed: "feed-a"})
}

func TestChoice(t *testing.T) {
	cfg := tray()
	cfg.Choice = "slot.perst"
	d := clock.NewDriven(epoch)
	nodetest.TakesChoice(t, nodetest.Rig{Node: fake.New(d, cfg), Pass: d.Advance, Feed: "feed-a"}, cfg.Choice)
}

// outAlarm waits for a supply that is out.
func outAlarm() fake.Config {
	cfg := tray()
	cfg.Alarms = []bodies.SetAlarm{{Name: "out", AlarmRule: bodies.AlarmRule{When: bodies.AlarmCause{Key: "f:psu1.absent"},
		Health: &bodies.AlarmHealth{Of: "host", Is: "critical"}}}}
	cfg.Limits = map[string]bodies.AlarmLimit{"psu1.temp0.upper-critical": {Number: "90"}}
	return cfg
}

func TestAlarms(t *testing.T) {
	d := clock.NewDriven(epoch)
	nodetest.TakesAlarms(t, nodetest.Rig{Node: fake.New(d, outAlarm()), Pass: d.Advance, Feed: "feed-a"}, "out")
}

// An alarm stands where a test says so, until it is turned off.
func TestAnAlarmStandsBySet(t *testing.T) {
	m := start(t, outAlarm())
	const stands = "a:out:f:psu1.absent"
	m.Set(stands, nodeapi.Value{Text: statekey.SinceText(epoch, "")})
	if got := need(m, m.Alarms)[0].Parts; len(got) != 1 || got[0].Key != "f:psu1.absent" || !got[0].Stands ||
		!got[0].Since.Equal(epoch) || got[0].Value != nil || got[0].Worsens != "host" {
		t.Errorf("it stands by %+v", got)
	}
	m.Set("l:psu1.temp0.upper-critical", nodeapi.Value{Text: statekey.SinceText(epoch, "95")})
	if a := need(m, m.Alarms)[1]; len(a.Parts) != 1 || !a.Parts[0].Stands || !a.Parts[0].Since.Equal(epoch) ||
		*a.Parts[0].Value != "95" {
		t.Errorf("past its limit the signal has %+v", a)
	}
	m.do(act(nodeapi.AlarmsEnable, map[string]any{"all": true, "enabled": false}))
	if a := need(m, m.Alarms)[0]; len(a.Parts) != 0 || need(m, m.Machine).State[stands].Text != "" {
		t.Errorf("turned off it is %+v", a)
	}
}

// A tyto of before has no alarms, and neither has a node with no machine.
func TestANodeWithoutAlarms(t *testing.T) {
	for _, cfg := range []fake.Config{{Old: true}, {Bare: true}} {
		n := start(t, cfg)
		if _, err := n.Alarms(t.Context()); !reflect.DeepEqual(err, &nodeapi.Refusal{Status: 404}) {
			t.Errorf("the read = %v", err)
		}
		if err := n.Do(t.Context(), act(nodeapi.AlarmsClear, map[string]any{"name": "out"})); !errors.Is(err, nodeapi.ErrNoAct) {
			t.Errorf("an act = %v", err)
		}
	}
}

func TestReplacement(t *testing.T) {
	for _, takes := range []func(*testing.T, nodetest.Rig, string, string){nodetest.TakesReplacement, nodetest.GUIDFollows,
		nodetest.JudgesNumbers} {
		cfg := tray()
		cfg.Links["card"], cfg.Seats = 2, true
		cfg.Numbers = map[string]string{"q:card.serial": "C-1", "q:card.part-number": "M-1", "q:card.mac.P1": "02:00:5E:00:20:01",
			"q:card.guid.P1": "02005e0300002001"}
		d := clock.NewDriven(epoch)
		takes(t, nodetest.Rig{Node: fake.New(d, cfg), Pass: d.Advance, Feed: "feed-a"}, "card", "P1")
	}
}

func TestNumbers(t *testing.T) {
	cfg := tray()
	cfg.Links["card"], cfg.Seats = 2, true
	cfg.Numbers = map[string]string{"q:card.serial": "C-1", "q:card.part-number": "M-1", "q:card.mac.P1": "02:00:5E:00:20:01",
		"q:card.guid.P1": "02005e0300002001"}
	cfg.Shows = map[string]string{"/redfish/v1/Card#/SerialNumber": "q:card.serial"}
	d := clock.NewDriven(epoch)
	nodetest.TakesNumbers(t, nodetest.Rig{Node: fake.New(d, cfg), Pass: d.Advance, Feed: "feed-a"}, "card", "P1",
		"/redfish/v1/Card")
}

// A tyto of before knows none of it.
func TestAnOldNodeHasNoNumbers(t *testing.T) {
	cfg := tray()
	cfg.Old = true
	n := start(t, cfg)
	for _, name := range []string{"machine-identity", "machine-baseline"} {
		if err := n.Do(t.Context(), act(name, map[string]any{})); !errors.Is(err, nodeapi.ErrNoAct) {
			t.Errorf("%s = %v", name, err)
		}
	}
	if _, err := n.Read(t.Context(), "machine-identity-read", ""); !errors.Is(err, nodeapi.ErrNoAct) {
		t.Errorf("the read = %v", err)
	}
}

// A GUID that was never made from the address has nothing to follow, and is another for each part.
func TestAGUIDOfItsOwnFollowsNoAddress(t *testing.T) {
	cfg := tray()
	cfg.Numbers = map[string]string{"q:card.serial": "C-1", "q:card.mac.P1": "02:00:5E:00:20:01",
		"q:card.guid.P1": "8c3f2a7710b4d5e6"}
	n := start(t, cfg)
	if err := n.Do(t.Context(), nodeapi.Act{Name: "machine-replace", Body: map[string]any{"component": "card", "serial": "C-2",
		"identity": map[string]string{"mac.P1": "02:00:5E:00:30:01"}}}); err != nil {
		t.Fatal(err)
	}
	m, err := n.Machine(t.Context())
	if got := m.State["q:card.guid.P1"].Text; err != nil || got != "C-2 in place of 8c3f2a7710b4d5e6" {
		t.Errorf("it is %q, %v", got, err)
	}
}

type made struct {
	*testing.T
	*fake.Node
	clk *clock.Driven
}

func start(t *testing.T, cfg fake.Config) made {
	d := clock.NewDriven(epoch)
	return made{t, fake.New(d, cfg), d}
}

func need[T any](m made, call func(context.Context) (T, error)) T {
	m.Helper()
	v, err := call(m.Context())
	if err != nil {
		m.Fatal(err)
	}
	return v
}

func act(name string, body map[string]any) nodeapi.Act { return nodeapi.Act{Name: name, Body: body} }

func link(width int) nodeapi.Act {
	return act("machine-link", map[string]any{"component": "nv0", "width": width})
}

func scale(f float64) nodeapi.Act { return act("clock-scale", map[string]any{"scale": f}) }

func condition(component, health string) nodeapi.Act {
	return act("machine-condition", map[string]any{"component": component, "health": health})
}

func (m made) do(acts ...nodeapi.Act) {
	m.Helper()
	for _, a := range acts {
		if err := m.Do(m.Context(), a); err != nil {
			m.Fatalf("%s: %v", a.Name, err)
		}
	}
}

func (m made) schedule(after time.Duration, a nodeapi.Act) {
	m.Helper()
	if _, err := m.Schedule(m.Context(), need(m, m.Clock).Now.Add(after), a); err != nil {
		m.Fatal(err)
	}
}

func (m made) wantText(key, text string) {
	m.Helper()
	if got := need(m, m.Machine).State[key]; got != (nodeapi.Value{Text: text}) {
		m.Errorf("%s is %+v, want %q", key, got, text)
	}
}

func (m made) wantRefused(err error, status int, reason string) {
	m.Helper()
	var no *nodeapi.Refusal
	if !errors.As(err, &no) || *no != (nodeapi.Refusal{Status: status, Reason: reason}) {
		m.Errorf("%v, want the refusal %d %q", err, status, reason)
	}
}

func (m made) wantValidity(want string) {
	m.Helper()
	if got := string(need(m, m.Status).Validity); got != want {
		m.Errorf("the validity is %s, want %s", got, want)
	}
}

func (m made) changesAfter(seq uint64) nodeapi.Changes {
	m.Helper()
	return need(m, func(ctx context.Context) (nodeapi.Changes, error) { return m.Changes(ctx, seq) })
}

func TestClock(t *testing.T) {
	t.Run("it starts ahead of the base and runs at the scale", func(t *testing.T) {
		m := start(t, fake.Config{Ahead: time.Hour})
		m.do(scale(60))
		m.clk.Advance(time.Second)
		if got, want := need(m, m.Clock).Now, epoch.Add(time.Hour+time.Minute); !got.Equal(want) {
			t.Errorf("reads %v, want %v", got, want)
		}
	})
	for _, c := range []struct {
		scale float64
		ahead time.Duration
		base  time.Duration
	}{{0.001, 3 * time.Millisecond, 3 * time.Second}, {0.7, 2100 * time.Millisecond, 3 * time.Second},
		{1, time.Second, time.Second}, {60, time.Minute, time.Second}, {1000, 7 * time.Second, 7 * time.Millisecond}} {
		t.Run(fmt.Sprintf("at %v an entry is done in the advance that reaches it", c.scale), func(t *testing.T) {
			m := start(t, tray())
			m.do(scale(c.scale))
			m.schedule(c.ahead, link(0))
			m.clk.Advance(c.base - 2*time.Microsecond)
			m.wantText("nv0.link-width", "4")
			m.clk.Advance(2 * time.Microsecond)
			m.wantText("nv0.link-width", "0")
		})
	}
	t.Run("it holds one timer while an entry is pending and it runs", func(t *testing.T) {
		m := start(t, tray())
		for _, c := range []struct {
			do   func()
			want int
		}{
			{func() {}, 0},
			{func() { m.schedule(time.Second, link(0)); m.schedule(2*time.Second, link(4)) }, 1},
			{func() { m.do(scale(0)) }, 0},
			{func() { m.do(scale(1)) }, 1},
			{func() { m.clk.Advance(2 * time.Second) }, 0},
		} {
			c.do()
			if got := m.clk.Waiters(); got != c.want {
				t.Errorf("holds %d timers, want %d", got, c.want)
			}
		}
	})
	t.Run("one that runs a guest refuses every scale", func(t *testing.T) {
		m := start(t, fake.Config{Guest: true})
		m.wantRefused(m.Do(m.Context(), scale(1)), 409, "host-vm-clock")
		_, err := m.Schedule(m.Context(), epoch, scale(1))
		m.wantRefused(err, 409, "host-vm-clock")
	})
}

func TestMachine(t *testing.T) {
	t.Run("the load follows the computer", func(t *testing.T) {
		m := start(t, tray())
		button := act("machine-button", map[string]any{"computer": "host"})
		m.wantText("q:chassis.power", fake.LoadOn)
		m.do(button)
		m.wantText(fake.HostPower, "off")
		m.wantText(fake.NodePower, "standby")
		m.wantText("q:chassis.power", fake.LoadOff)
		m.do(button)
		m.wantText("q:chassis.power", fake.LoadOn)
		m.do(act("machine-ac-loss", map[string]any{"feed": "feed-a"}))
		m.wantText("q:chassis.power", fake.LoadOff)
	})
	for _, c := range []struct {
		name   string
		act    nodeapi.Act
		status int
		reason string
	}{
		{"a condition of no detector", condition("nv0", "ok"), 400, "invalid"},
		{"a link of no component", act("machine-link", map[string]any{"component": "leak0", "width": 0}), 400, "invalid"},
	} {
		t.Run(c.name+" is refused", func(t *testing.T) {
			m := start(t, tray())
			m.wantRefused(m.Do(m.Context(), c.act), c.status, c.reason)
			if seq := need(m, m.Machine).Seq; seq != 0 {
				t.Errorf("made %d changes", seq)
			}
		})
	}
	t.Run("the validity block holds the entries that failed", func(t *testing.T) {
		m := start(t, tray())
		m.schedule(0, act("machine-ac-loss", map[string]any{"feed": "feed-b"}))
		m.wantValidity(`{"scheduleFailed":1}`)
	})
	t.Run("a test sets any key", func(t *testing.T) {
		m := start(t, tray())
		m.Set("psu1.health", nodeapi.Value{Validity: "stale"})
		m.Set(fake.HostPower, nodeapi.Value{Text: "off"})
		if got := need(m, m.Machine).State["psu1.health"]; got != (nodeapi.Value{Validity: "stale"}) {
			t.Errorf("holds %+v, want what was set", got)
		}
		m.wantText("q:chassis.power", fake.LoadOff)
		if got := m.changesAfter(0); got.Seq != 3 {
			t.Errorf("the changes are %+v, want one for each key", got)
		}
	})
}

func TestLosses(t *testing.T) {
	t.Run("a new process has all of it afresh", func(t *testing.T) {
		m := start(t, tray())
		fresh, seed := need(m, m.Machine), need(m, m.Status).Seed
		m.do(link(0), scale(10))
		m.NewLife()
		m.do(act("machine-ac-loss", map[string]any{"feed": "feed-a"}))
		m.schedule(0, act("machine-ac-loss", map[string]any{"feed": "feed-b"}))
		m.schedule(time.Minute, link(1))
		m.Restart()
		if held := m.clk.Waiters(); held != 0 {
			t.Errorf("holds %d timers of the process before", held)
		}
		if got := need(m, m.Machine); got.Life != 0 || got.Seq != 0 || !maps.Equal(got.State, fresh.State) {
			t.Errorf("starts with %+v, want %+v", got, fresh)
		}
		m.wantValidity("{}")
		if again := need(m, m.Status).Seed; again == seed {
			t.Errorf("kept its seed")
		}
		m.clk.Advance(time.Hour)
		if c := need(m, m.Clock); c.Scale != 1 || !c.Now.Equal(epoch.Add(time.Hour)) {
			t.Errorf("its clock is %+v, want the base's", c)
		}
		if all := need(m, m.Entries); len(all) != 0 {
			t.Errorf("its schedule holds %+v", all)
		}
	})
	t.Run("a restore takes away a key that the snapshot has not", func(t *testing.T) {
		m := start(t, tray())
		saved := need(m, m.Snapshot)
		m.Set("k", nodeapi.Value{Text: "new"})
		if err := m.Restore(m.Context(), saved); err != nil {
			t.Fatal(err)
		}
		got := m.changesAfter(1)
		if len(got.Changes) != 1 || got.Changes[0].Seq != 2 || got.Changes[0].Key != "k" || !got.Changes[0].Gone {
			t.Errorf("the changes are %+v, want k gone", got)
		}
		if _, held := need(m, m.Machine).State["k"]; held {
			t.Errorf("still holds k")
		}
	})
	t.Run("changes that were dropped are not whole", func(t *testing.T) {
		m := start(t, tray())
		m.do(link(0), link(1))
		m.DropChanges()
		m.do(link(2))
		if got := m.changesAfter(0); got.Whole {
			t.Errorf("whole after 0, and 1 was dropped")
		}
		if got := m.changesAfter(1); !got.Whole || len(got.Changes) != 2 {
			t.Errorf("after 1 gives %+v, want the last two and whole", got)
		}
	})
}

func (m made) wantNoAnswer(err error) {
	m.Helper()
	if !errors.Is(err, nodeapi.ErrNoAnswer) {
		m.Errorf("%v, want no answer", err)
	}
}

// travels makes a request on a goroutine and returns once it waits on the clock.
func (m made) travels(ctx context.Context, a nodeapi.Act) <-chan error {
	m.Helper()
	got := make(chan error, 1)
	go func() { got <- m.Do(ctx, a) }()
	m.wantWaiter()
	return got
}

func (m made) wantWaiter() {
	m.Helper()
	if err := m.clk.BlockUntil(1, 10*time.Second); err != nil {
		m.Fatal(err)
	}
}

func TestAnswers(t *testing.T) {
	t.Run("a silent node does nothing asked of it and runs on", func(t *testing.T) {
		m := start(t, tray())
		m.schedule(time.Second, link(2))
		m.Silence()
		m.wantNoAnswer(m.Do(m.Context(), act("machine-ac-loss", map[string]any{"feed": "feed-a"})))
		m.clk.Advance(time.Second)
		m.Answer()
		m.wantText(fake.NodePower, "main")
		m.wantText("nv0.link-width", "2")
	})
	t.Run("a delayed request is done after the one delay and answered after the other", func(t *testing.T) {
		m := start(t, tray())
		m.Delay(time.Second, 2*time.Second)
		answered := m.travels(t.Context(), link(0))
		if seq := m.seqNow(); seq != 0 {
			t.Errorf("done before it arrived")
		}
		m.clk.Advance(time.Second)
		m.wantWaiter()
		if seq := m.seqNow(); seq != 1 {
			t.Errorf("not done when it arrived")
		}
		m.clk.Advance(2*time.Second - 1)
		select {
		case <-answered:
			t.Error("answered early")
		default:
		}
		m.clk.Advance(1)
		if err := <-answered; err != nil {
			t.Error(err)
		}
	})
	t.Run("a caller that gives up is told so", func(t *testing.T) {
		m := start(t, tray())
		m.Delay(time.Second, 0)
		ctx, giveUp := context.WithCancel(t.Context())
		answered := m.travels(ctx, link(0))
		giveUp()
		err := <-answered
		if err := err; !errors.Is(err, context.Canceled) {
			t.Errorf("%v, want that it was cancelled", err)
		}
	})
	for _, c := range []struct {
		name string
		do   func(*fake.Node)
	}{{"a silence", (*fake.Node).Silence}, {"a new process", (*fake.Node).Restart}} {
		for _, leg := range []struct {
			name          string
			before, after time.Duration
		}{{"a request", time.Second, 0}, {"an answer", 0, time.Second}} {
			t.Run(leg.name+" under way is lost to "+c.name, func(t *testing.T) {
				m := start(t, tray())
				m.Delay(leg.before, leg.after)
				answered := m.travels(t.Context(), link(0))
				c.do(m.Node)
				m.clk.Advance(time.Second)
				m.wantNoAnswer(<-answered)
			})
		}
	}
}

// seqNow reads past the delay, which holds up requests and not what a test does.
func (m made) seqNow() uint64 {
	m.Delay(0, 0)
	return need(m, m.Machine).Seq
}

// An act and its answer are one request.
func TestDoAnswered(t *testing.T) {
	stall := act(fake.Stall, map[string]any{"phase": "apply"})
	synctest.Test(t, func(t *testing.T) {
		m := start(t, tray())
		m.Delay(0, time.Second)
		type came struct {
			answer string
			err    error
		}
		answers := make(chan came, 2)
		for range 2 {
			go func() { b, err := m.DoAnswered(t.Context(), stall); answers <- came{string(b), err} }()
		}
		synctest.Wait()
		m.clk.Advance(time.Second)
		synctest.Wait()
		if len(answers) != 2 {
			t.Fatalf("%d are answered after the one delay", len(answers))
		}
		first, second := <-answers, <-answers
		if first.err != nil || second.err != nil || first.answer == second.answer {
			t.Errorf("two stalls gave %+v and %+v, want a number for each", first, second)
		}
	})
}

// waits runs f while a restore waits behind a request, and gives what the restore came to.
func (m made) waits(ctx context.Context, f func()) error {
	saved := need(m, m.Snapshot)
	m.do(link(0))
	m.Occupy(time.Minute)
	m.Delay(0, time.Second)
	restored := make(chan error, 1)
	go func() { restored <- m.Restore(ctx, saved) }()
	synctest.Wait()
	m.Delay(0, 0)
	m.wantText("nv0.link-width", "0")
	f()
	return <-restored
}

func TestRestoreWaitsForARequest(t *testing.T) {
	advance := act("clock-advance", map[string]any{"by": "1m"})
	for _, c := range []struct {
		name string
		then func(m made, leave func())
		want error
		text string // of the link's width in the end
	}{
		{"it is done though its caller left", func(m made, leave func()) { leave(); m.do(advance) }, context.Canceled, "4"},
		{"a new process knows nothing of it", func(m made, _ func()) { m.do(link(1)); m.Restart(); m.do(link(2)) },
			nodeapi.ErrNoAnswer, "2"},
		{"a node that fell silent does it and does not say so", func(m made, _ func()) {
			m.schedule(time.Second, advance)
			m.Silence()
			m.clk.Advance(time.Second)
			synctest.Wait()
			m.clk.Advance(time.Second)
			synctest.Wait()
			m.Answer()
		}, nodeapi.ErrNoAnswer, "4"},
		{"the answer takes its time after it", func(m made, _ func()) {
			m.do(advance)
			synctest.Wait()
			if m.clk.Waiters() != 1 {
				m.Error("it was answered at once")
			}
			m.clk.Advance(time.Second)
		}, nil, "4"},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m := start(t, tray())
				ctx, leave := context.WithCancel(t.Context())
				defer leave()
				if err := m.waits(ctx, func() { c.then(m, leave) }); !errors.Is(err, c.want) {
					t.Errorf("got %v, want %v", err, c.want)
				}
				m.wantText("nv0.link-width", c.text)
			})
		})
	}
}

func TestCable(t *testing.T) {
	cfg := tray()
	cfg.Cards = []string{"eth0"}
	d := clock.NewDriven(epoch)
	nodetest.TakesCable(t, nodetest.Rig{Node: fake.New(d, cfg), Pass: d.Advance, Feed: "feed-a"}, "eth0")
}

func TestPart(t *testing.T) {
	cfg := tray()
	cfg.Seats = true
	d := clock.NewDriven(epoch)
	nodetest.TakesPart(t, nodetest.Rig{Node: fake.New(d, cfg), Pass: d.Advance, Feed: "feed-a", Link: "nv0"})
}

func TestBMC(t *testing.T) {
	d := clock.NewDriven(epoch)
	n := fake.New(d, fake.Config{Feed: "feed-a", Seats: true})
	nodetest.TakesBMC(t, nodetest.Rig{Node: n, Pass: d.Advance, Feed: "feed-a"})
}

func TestCondition(t *testing.T) {
	d := clock.NewDriven(epoch)
	nodetest.TakesCondition(t, nodetest.Rig{Node: fake.New(d, tray()), Pass: d.Advance, Feed: "feed-a"}, "leak0")
}

func TestLevel(t *testing.T) {
	d := clock.NewDriven(epoch)
	nodetest.MovesLevel(t, nodetest.Rig{Node: fake.New(d, tray()), Pass: d.Advance, Feed: "feed-a"}, "b2")
}

func TestRestoreBehindARequest(t *testing.T) {
	d := clock.NewDriven(epoch)
	n := fake.New(d, tray())
	nodetest.RestoresBehindARequest(t, nodetest.Rig{Node: n, Pass: d.Advance, Feed: "feed-a", Link: "nv0"}, n.Occupy)
}

func TestFeeds(t *testing.T) {
	cfg := tray()
	cfg.Feeds = []string{"feed-b"}
	d := clock.NewDriven(epoch)
	nodetest.TakesFeeds(t, nodetest.Rig{Node: fake.New(d, cfg), Pass: d.Advance, Feed: "feed-a"},
		map[string]string{"feed-a": fake.Supply("feed-a"), "feed-b": fake.Supply("feed-b")})
}
