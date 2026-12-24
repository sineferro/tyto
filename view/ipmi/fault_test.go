// SPDX-License-Identifier: BSD-3-Clause

package ipmi_test

import (
	"errors"
	"math"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/internal/rmcp"
	"github.com/sineferro/tyto/testing/ipmiclient"
	"github.com/sineferro/tyto/view/fault"
	view "github.com/sineferro/tyto/view/ipmi"
)

// four answers with four bytes of data, and none with none.
const (
	four = 0x60
	none = 0x61
)

// held is what a FaultLatency holds back.
type held struct {
	delay  time.Duration
	answer func(bool) []byte
}

// faulty is a rig whose requests of the commands of faults meet them, and what the engine told of.
type faulty struct {
	*rig
	faults map[view.Command]view.Fault
	barred map[view.Command]bool // which are not served
	onCame func()
	asked  []view.Command
	ran    []view.Ran
	later  chan held
}

func faulted(t *testing.T, cfg view.Config) *faulty {
	f := &faulty{faults: map[view.Command]view.Fault{}, barred: map[view.Command]bool{}, later: make(chan held, 8)}
	cfg.Came = func(c view.Command, inSession bool) (view.Fault, bool) {
		f.asked = append(f.asked, c)
		f.engine.Counts() // it holds no lock of the engine's
		if f.onCame != nil {
			f.onCame()
		}
		if with := f.faults[c]; with.Matches(c, inSession) {
			return with, !f.barred[c]
		}
		return view.Fault{}, !f.barred[c]
	}
	cfg.Later = func(d time.Duration, answer func(bool) []byte) { f.later <- held{d, answer} }
	cfg.Ran = func(r view.Ran) { f.ran = append(f.ran, r) }
	probe := func(level uint8, data ...byte) view.Handler {
		return view.Handler{Run: func(q view.Request) (uint8, []byte) {
			f.seen = append(f.seen, view.Request{Channel: q.Channel, Session: q.Session, Data: slices.Clone(q.Data)})
			return 0, data
		}, Level: ipmi.Privilege(level)}
	}
	cfg.Handlers = map[view.Command]view.Handler{{NetFn: probes, Number: four}: probe(0, 1, 2, 3, 4),
		{NetFn: probes, Number: none}: probe(0), {NetFn: probes, Number: 1}: probe(1, 1), {NetFn: probes, Number: 4}: probe(4)}
	f.rig = serving(t, cfg)
	return f
}

func (f *faulty) on(command uint8, with view.Fault) {
	f.faults[view.Command{NetFn: probes, Number: command}] = with
}

// wantRan checks how many times the handlers ran, and what the last request was told of as, its time and session aside.
func (f *faulty) wantRan(what string, runs int, want view.Ran) {
	f.t.Helper()
	if len(f.seen) != runs {
		f.t.Errorf("%s: the commands ran %d times, want %d", what, len(f.seen), runs)
	}
	if len(f.ran) == 0 {
		f.t.Errorf("%s: no request is told of, want %+v", what, want)
		return
	}
	got := f.ran[len(f.ran)-1]
	got.At, got.Session, got.Level, got.Channel = time.Time{}, 0, 0, 0
	if got != want {
		f.t.Errorf("%s: told of %+v, want %+v", what, got, want)
	}
}

func TestFaults(t *testing.T) {
	told := func(command uint8, r view.Ran) view.Ran {
		r.Command = view.Command{NetFn: probes, Number: command}
		return r
	}
	t.Run("a code stands in the place of the command", func(t *testing.T) {
		f := faulted(t, view.Config{})
		c := f.console(1)
		s := f.login(c, as("root"))
		f.on(four, view.Fault{Kind: view.FaultCode, Code: 0xc0})
		f.on(uint8(administrator), view.Fault{Kind: view.FaultCode, Code: 0})
		f.faults[view.Command{NetFn: app, Number: closeSession}] = view.Fault{Kind: view.FaultCode, Code: 0xc3}
		for what, call := range map[string]func() (rmcp.Message, error){
			"in a session": func() (rmcp.Message, error) { return s.Command(f.ctx, probes, four, 1) },
			"outside one":  func() (rmcp.Message, error) { return c.Command(f.ctx, probes, four, 1) },
			"of IPMI 1.5":  func() (rmcp.Message, error) { return c.LegacyCommand(f.ctx, probes, four, 1) },
		} {
			m, err := call()
			wantErr(t, what, err, code(0xc0))
			if len(m.Data) != 0 {
				t.Errorf("%s: %d bytes of data beside the code", what, len(m.Data))
			}
			f.wantRan(what, 0, told(four, view.Ran{Code: 0xc0, Length: 1, Fault: view.FaultCode}))
		}
		if m, err := s.Command(f.ctx, probes, uint8(administrator)); err != nil || len(m.Data) != 0 || len(f.seen) != 0 {
			t.Errorf("a code of success for a command over the level: %d bytes, %v, run %d times", len(m.Data), err, len(f.seen))
		}
		wantErr(t, "Close Session", s.Close(f.ctx), code(0xc3))
		f.holds(1, 0)
	})
	t.Run("an answer of a group begins with it under a fault too", func(t *testing.T) {
		f := faulted(t, view.Config{})
		s := f.login(f.console(1), as("root"))
		of := view.Command{NetFn: ipmi.NetFnOEMGroup, Number: 1}
		for _, c := range []struct {
			name string
			view.Fault
			data []byte
			code uint8
			out  []byte
		}{
			{"a code", view.Fault{Kind: view.FaultCode, Code: 0xc0}, []byte{1, 2, 3, 4}, 0xc0, []byte{1, 2, 3}},
			{"a code for less than a group", view.Fault{Kind: view.FaultCode, Code: 0xc0}, []byte{1, 2}, 0xc0, nil},
			{"a cut within the group", view.Fault{Kind: view.FaultTruncate, Bytes: 1}, []byte{1, 2, 3, 4}, 0xc1, []byte{1}},
		} {
			f.faults[of] = c.Fault
			m, err := s.Command(f.ctx, of.NetFn, of.Number, c.data...)
			wantErr(t, c.name, err, code(c.code))
			if !slices.Equal(m.Data, c.out) {
				t.Errorf("%s: the data is % x, want % x", c.name, m.Data, c.out)
			}
		}
	})
	t.Run("a dropped answer is lost after the work", func(t *testing.T) {
		f := faulted(t, view.Config{})
		c := f.console(1)
		s := f.login(c, as("root"))
		f.on(four, view.Fault{Kind: view.FaultDrop})
		f.on(uint8(administrator), view.Fault{Kind: view.FaultDrop})
		_, err := s.Command(f.ctx, probes, four, 7, 8)
		wantErr(t, "in a session", err, ipmiclient.ErrSilent)
		f.wantRan("in a session", 1, told(four, view.Ran{Length: 2, Fault: view.FaultDrop}))
		_, err = c.Command(f.ctx, probes, four)
		wantErr(t, "outside one", err, ipmiclient.ErrSilent)
		_, err = s.Command(f.ctx, probes, uint8(administrator))
		wantErr(t, "over the level", err, ipmiclient.ErrSilent)
		f.wantRan("over the level", 2, told(uint8(administrator), view.Ran{Code: 0xd4, Fault: view.FaultDrop}))
		var sequence uint32
		c.Incoming = func(b []byte) {
			if d, err := rmcp.Decode(b, len(b)); err == nil {
				if p, ok := d.(rmcp.Packet); ok {
					sequence = p.Sequence
				}
			}
		}
		if _, err := s.Command(f.ctx, probes, 1); err != nil || sequence != 3 {
			t.Errorf("the next command of the session: %v, answered as number %d, want 3", err, sequence)
		}
		f.wantRan("the next command", 3, told(1, view.Ran{}))
		f.dropped(view.Dropped{})
	})
	t.Run("a truncated answer is short, in a packet that holds", func(t *testing.T) {
		f := faulted(t, view.Config{})
		c := f.console(1)
		s := f.login(c, as("root"))
		for _, cut := range []struct{ bytes, left int }{{0, 0}, {1, 1}, {3, 3}, {4, 3}, {200, 3}} {
			f.on(four, view.Fault{Kind: view.FaultTruncate, Bytes: cut.bytes})
			for what, call := range map[string]func() (rmcp.Message, error){
				"in a session": func() (rmcp.Message, error) { return s.Command(f.ctx, probes, four) },
				"of IPMI 1.5":  func() (rmcp.Message, error) { return c.LegacyCommand(f.ctx, probes, four) },
			} {
				if m, err := call(); err != nil || !slices.Equal(m.Data, []byte{1, 2, 3, 4}[:cut.left]) {
					t.Errorf("%s, cut after %d: %x, %v, want %d bytes", what, cut.bytes, m.Data, err, cut.left)
				}
			}
		}
		f.wantRan("cut", 10, told(four, view.Ran{Fault: view.FaultTruncate}))
		f.on(none, view.Fault{Kind: view.FaultTruncate, Bytes: 5})
		_, err := s.Command(f.ctx, probes, none)
		wantErr(t, "an answer without data", err, ipmi.ErrMalformed)
		b := f.engine.Handle(address(2), sealed(rmcp.Encode(rmcp.Packet{Payload: message(probes, none)})))
		want := []byte{0x81, (probes | 1) << 2, 0xbb, 0x20, 0x14, none, 0x6b}
		if got := payloadOf(t, rmcp.PayloadIPMI, b); !slices.Equal(got, want) {
			t.Errorf("an answer without data is cut to %x, want it whole but for its code", got)
		}
	})
	t.Run("an expiry ends the session before the command", func(t *testing.T) {
		f := faulted(t, view.Config{})
		c := f.console(1)
		s, other := f.login(c, as("root")), f.login(c, as("oper"))
		f.on(four, view.Fault{Kind: view.FaultExpire})
		_, err := s.Command(f.ctx, probes, four, 1, 2, 3)
		wantErr(t, "the command that met it", err, ipmiclient.ErrSilent)
		f.wantRan("in a session", 0, told(four, view.Ran{Length: 3, Fault: view.FaultExpire, Lost: true}))
		f.holds(1, 0)
		f.dropped(view.Dropped{Session: 1})
		_, err = s.Command(f.ctx, probes, 1)
		wantErr(t, "the next of the session", err, ipmiclient.ErrSilent)
		if _, err := other.Command(f.ctx, probes, 1); err != nil {
			t.Errorf("another session: %v", err)
		}
		if m, err := c.Command(f.ctx, probes, four); err != nil || len(m.Data) != 4 {
			t.Errorf("outside a session: %x, %v", m.Data, err)
		}
		f.wantRan("outside a session", 2, told(four, view.Ran{}))
	})
	t.Run("what is no request is not asked of, and one that is not served is neither run nor told of", func(t *testing.T) {
		f := faulted(t, view.Config{})
		c := f.console(1)
		s := f.login(c, as("root"))
		_, err := c.Ping(f.ctx)
		wantErr(t, "a ping", err, nil)
		f.engine.Handle(address(1), []byte("noise"))
		if len(f.asked) != 0 {
			t.Errorf("a login, a ping and noise are asked of as %v", f.asked)
		}
		f.barred[view.Command{NetFn: probes, Number: four}] = true
		_, err = s.Command(f.ctx, probes, four)
		wantErr(t, "a request not served", err, ipmiclient.ErrSilent)
		if len(f.asked) != 1 || len(f.seen)+len(f.ran) != 0 {
			t.Errorf("asked of %v, run %d times and told of %+v, want one, none and none", f.asked, len(f.seen), f.ran)
		}
		f.onCame = f.engine.End
		_, err = s.Command(f.ctx, probes, 1)
		wantErr(t, "a request whose session ends as it is asked of", err, ipmiclient.ErrSilent)
		if len(f.seen)+len(f.ran) != 0 {
			t.Errorf("a request of a session that ended first is run %d times and told of as %+v", len(f.seen), f.ran)
		}
	})
}

// waiting is a command of a console under way, whose answer is held back.
type waiting struct {
	f    *faulty
	link *link
	held held
	done chan error
	m    rmcp.Message
}

// waits sends a command that a FaultLatency meets, on a console that waits for as long as it takes, in a session or, where
// user is empty, outside one.
func (f *faulty) waits(user string, data ...byte) *waiting {
	f.t.Helper()
	f.on(four, view.Fault{Kind: view.FaultLatency, Delay: 3 * time.Second})
	l := &link{engine: f.engine, from: address(9), came: make(chan []byte, 16), closed: make(chan struct{})}
	c := ipmiclient.New(l, clock.NewDriven(time.Unix(0, 0)), []byte("waits"))
	f.t.Cleanup(func() { c.Close() })
	call := func() (rmcp.Message, error) { return c.Command(f.ctx, probes, four, data...) }
	if user != "" {
		s := f.login(c, as(user))
		call = func() (rmcp.Message, error) { return s.Command(f.ctx, probes, four, data...) }
	}
	w := &waiting{f: f, link: l, done: make(chan error, 1)}
	go func() {
		var err error
		w.m, err = call()
		w.done <- err
	}()
	select {
	case w.held = <-f.later:
	case <-f.ctx.Done():
		f.t.Fatal("no request was held back")
	}
	return w
}

// ends has the engine answer, and checks that it gives an answer only where it is to.
func (w *waiting) ends(what string, served, want bool) {
	w.f.t.Helper()
	b := w.held.answer(served)
	if (b != nil) != want {
		w.f.t.Errorf("%s: an answer of %d bytes, want one: %v", what, len(b), want)
	}
	if b == nil {
		w.f.wantRan(what, 0, view.Ran{Command: view.Command{NetFn: probes, Number: four}, Length: 2,
			Fault: view.FaultLatency, Lost: true})
		return
	}
	w.link.came <- b
	if err := <-w.done; err != nil {
		w.f.t.Errorf("%s: %v", what, err)
	}
}

func TestLatency(t *testing.T) {
	for _, name := range []string{"root", ""} {
		t.Run("a request waits before it is carried out, and nothing else does: "+name, func(t *testing.T) {
			f := faulted(t, view.Config{})
			c := f.console(1)
			other := f.login(c, as("oper"))
			w := f.waits(name, 7, 8)
			if w.held.delay != 3*time.Second || len(f.seen)+len(f.ran) != 0 {
				t.Errorf("held for %v, run %d times and told of %+v", w.held.delay, len(f.seen), f.ran)
			}
			if _, err := other.Command(f.ctx, probes, 1); err != nil {
				t.Errorf("another session meanwhile: %v", err)
			}
			f.clk.Advance(3 * time.Second)
			w.ends("after the wait", true, true)
			if !slices.Equal(w.m.Data, []byte{1, 2, 3, 4}) || !slices.Equal(f.seen[1].Data, []byte{7, 8}) ||
				f.seen[1].Session.User != name {
				t.Errorf("answered %x to what ran as %+v", w.m.Data, f.seen[1])
			}
			got := f.ran[1]
			if got.Fault != view.FaultLatency || got.Lost || got.At != f.clk.Now() || got.Length != 2 {
				t.Errorf("told of as %+v, want it at the end of its wait", got)
			}
		})
	}
	t.Run("a request whose session is over by then is lost", func(t *testing.T) {
		for what, end := range map[string]func(f *faulty, c *ipmiclient.Client, ended *uint64){
			"ended by the engine's End": func(f *faulty, _ *ipmiclient.Client, _ *uint64) { f.engine.End() },
			"ended with every session":  func(_ *faulty, _ *ipmiclient.Client, ended *uint64) { *ended++ },
			"idle too long":             func(f *faulty, _ *ipmiclient.Client, _ *uint64) { f.clk.Advance(time.Minute) },
			"its account gone":          func(f *faulty, _ *ipmiclient.Client, _ *uint64) { f.users.limit("root", 0) },
		} {
			var ended uint64
			f := faulted(t, view.Config{Ended: func() uint64 { return ended }})
			w := f.waits("root", 1, 2)
			end(f, nil, &ended)
			w.ends(what, true, false)
			f.dropped(view.Dropped{Session: 1})
		}
	})
	t.Run("a request that is no longer served is lost", func(t *testing.T) {
		for _, user := range []string{"root", ""} {
			faulted(t, view.Config{}).waits(user, 1, 2).ends("not served", false, false)
		}
		var ended uint64
		w := faulted(t, view.Config{Ended: func() uint64 { return ended }}).waits("", 1, 2)
		ended++
		w.ends("outside a session, of a process that is gone", true, false)
		d := deskOf()
		w = faulted(t, view.Config{Table: d.table}).waits("", 1, 2)
		d.active.Mode = ipmitable.ModeDisabled
		w.ends("outside a session, on a channel disabled since", true, false)
		d = deskOf()
		w = faulted(t, view.Config{Table: d.table}).waits("root", 1, 2)
		d.active.Mode = ipmitable.ModeDisabled
		w.held.answer(true)
		w.f.wantRan("in a session, on a channel disabled since", 1, view.Ran{Length: 2, Fault: view.FaultLatency,
			Command: view.Command{NetFn: probes, Number: four}})
	})
	t.Run("a request is judged by the level of its session after the wait", func(t *testing.T) {
		f := faulted(t, view.Config{Levels: map[view.Command]ipmi.Privilege{{NetFn: probes, Number: four}: operator}})
		c := f.console(1)
		s := f.raised(c, as("root"), operator)
		f.on(four, view.Fault{Kind: view.FaultLatency, Delay: time.Second})
		_, err := s.Command(f.ctx, probes, four)
		wantErr(t, "held back", err, ipmiclient.ErrSilent)
		f.users.limit("root", user)
		(<-f.later).answer(true)
		f.wantRan("lowered meanwhile", 0, view.Ran{Command: view.Command{NetFn: probes, Number: four}, Code: 0xd4,
			Fault: view.FaultLatency})
	})
}

func TestFaultValid(t *testing.T) {
	good := map[string]view.Fault{
		"latency":              {Kind: view.FaultLatency, Rule: fault.Rule{Probability: 1}, Delay: fault.MaxDelay},
		"a drop of a function": {Kind: view.FaultDrop, Rule: fault.Rule{Probability: 1}, NetFn: new(uint8)},
		"a drop of a command": {Kind: view.FaultDrop, Rule: fault.Rule{Probability: 1}, NetFn: new(uint8(0x3e)),
			Command: new(uint8(0xff))},
		"a code":            {Kind: view.FaultCode, Rule: fault.Rule{Probability: 1}, Code: 0xff},
		"a code of success": {Kind: view.FaultCode, Rule: fault.Rule{Probability: 1}},
		"a truncation":      {Kind: view.FaultTruncate, Rule: fault.Rule{Probability: 1}, Bytes: 247},
		"an expiry": {Kind: view.FaultExpire, Rule: fault.Rule{Probability: 0.5, Count: 3, After: time.Second,
			For: time.Second}},
	}
	for what, f := range good {
		if !f.Valid() {
			t.Errorf("%s: refused", what)
		}
	}
	for what, f := range map[string]view.Fault{
		"no kind":                       {Probability: 1},
		"a kind of another surface":     {Kind: "reset", Rule: fault.Rule{Probability: 1}},
		"no probability":                {Kind: view.FaultDrop},
		"a probability that is none":    {Kind: view.FaultDrop, Rule: fault.Rule{Probability: math.NaN()}},
		"a probability over one":        {Kind: view.FaultDrop, Rule: fault.Rule{Probability: 1.1}},
		"a count below zero":            {Kind: view.FaultDrop, Rule: fault.Rule{Probability: 1, Count: -1}},
		"a window that begins before":   {Kind: view.FaultDrop, Rule: fault.Rule{Probability: 1, After: -1}},
		"a window of less than nothing": {Kind: view.FaultDrop, Rule: fault.Rule{Probability: 1, For: -1}},
		"a function of responses":       {Kind: view.FaultDrop, Rule: fault.Rule{Probability: 1}, NetFn: new(uint8(7))},
		"a function over six bits":      {Kind: view.FaultDrop, Rule: fault.Rule{Probability: 1}, NetFn: new(uint8(0x40))},
		"a command of no function":      {Kind: view.FaultDrop, Rule: fault.Rule{Probability: 1}, Command: new(uint8(1))},
		"latency of none":               {Kind: view.FaultLatency, Rule: fault.Rule{Probability: 1}},
		"latency over the bound":        {Kind: view.FaultLatency, Rule: fault.Rule{Probability: 1}, Delay: fault.MaxDelay + 1},
		"a delay of another kind":       {Kind: view.FaultDrop, Rule: fault.Rule{Probability: 1}, Delay: 1},
		"a code of another kind":        {Kind: view.FaultDrop, Rule: fault.Rule{Probability: 1}, Code: 1},
		"bytes of another kind":         {Kind: view.FaultDrop, Rule: fault.Rule{Probability: 1}, Bytes: 1},
		"a truncation below none":       {Kind: view.FaultTruncate, Rule: fault.Rule{Probability: 1}, Bytes: -1},
		"a truncation over any answer":  {Kind: view.FaultTruncate, Rule: fault.Rule{Probability: 1}, Bytes: 248},
	} {
		if f.Valid() {
			t.Errorf("%s: taken", what)
		}
	}
	f := good["a drop of a command"]
	if c := f.Clone(); !reflect.DeepEqual(c, f) || c.(view.Fault).NetFn == f.NetFn || c.(view.Fault).Command == f.Command {
		t.Errorf("the clone is %+v, want one equal and apart", c)
	}
}

func TestFaultMatches(t *testing.T) {
	chassis, one := new(uint8), new(uint8(1))
	for _, c := range []struct {
		of   view.Fault
		is   view.Command
		in   bool
		want bool
	}{
		{view.Fault{}, view.Command{NetFn: 6, Number: 9}, false, true},
		{view.Fault{NetFn: chassis}, view.Command{NetFn: 0, Number: 9}, false, true},
		{view.Fault{NetFn: chassis}, view.Command{NetFn: 6, Number: 9}, false, false},
		{view.Fault{NetFn: chassis, Command: one}, view.Command{NetFn: 0, Number: 1}, false, true},
		{view.Fault{NetFn: chassis, Command: one}, view.Command{NetFn: 0, Number: 0}, false, false},
		{view.Fault{NetFn: chassis, Command: one}, view.Command{NetFn: 6, Number: 1}, false, false},
		{view.Fault{Kind: view.FaultExpire}, view.Command{NetFn: 6, Number: 9}, false, false},
		{view.Fault{Kind: view.FaultExpire}, view.Command{NetFn: 6, Number: 9}, true, true},
		{view.Fault{Kind: view.FaultExpire, NetFn: chassis}, view.Command{NetFn: 6, Number: 9}, true, false},
	} {
		if got := c.of.Matches(c.is, c.in); got != c.want {
			t.Errorf("a fault %q of %v %v matches %+v, in a session %v: %v", c.of.Kind, c.of.NetFn, c.of.Command, c.is, c.in, got)
		}
	}
}

// A write that its table refuses, as its session ended before its turn, is told of only where it met a fault.
func TestFaultOfRefusedWrite(t *testing.T) {
	f := faulted(t, view.Config{Table: func(func() error) view.Table { return ended{deskOf()} }})
	s := f.raised(f.console(1), as("root"), administrator)
	write := view.Command{NetFn: app, Number: 0x45}
	f.ran = nil
	for _, kind := range []view.FaultKind{"", view.FaultDrop, view.FaultTruncate} {
		f.faults[write] = view.Fault{Kind: kind}
		_, err := s.Command(f.ctx, write.NetFn, write.Number, padded(16, "name", 5)...)
		wantErr(t, "the write", err, ipmiclient.ErrSilent)
		f.ran = slices.DeleteFunc(f.ran, func(r view.Ran) bool { return r.Command != write })
		if want := kind != ""; (len(f.ran) == 1) != want || want && (!f.ran[0].Lost || f.ran[0].Fault != kind) {
			t.Errorf("under %q: told of %+v", kind, f.ran)
		}
		f.ran = nil
	}
}

// ended is a table whose session is over by the turn of each write.
type ended struct{ *desk }

func (ended) SetName(uint8, string) error { return errors.Join(ipmitable.ErrEnded) }
