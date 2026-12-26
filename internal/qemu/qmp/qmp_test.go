// SPDX-License-Identifier: BSD-3-Clause

package qmp

import (
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sineferro/roost/clock"
)

func TestNegotiation(t *testing.T) {
	t.Run("opens", func(t *testing.T) {
		open(t, clock.NewDriven(epoch), nil)
	})
	for _, c := range []struct {
		name   string
		script func(p *remote)
	}{
		{"an event for a greeting", func(p *remote) {
			_ = p.send(`{"event": "RESET", "data": {"guest": false}}`)
		}},
		{"a greeting without a version", func(p *remote) { _ = p.send(`{"QMP": {"capabilities": []}}`) }},
		{"a version without a micro", func(p *remote) {
			_ = p.send(`{"QMP": {"version": {"qemu": {"minor": 1, "major": 11}}}}`)
		}},
		{"a refusal of the capabilities", func(p *remote) {
			_ = p.send(greetLine)
			_, _ = p.r.ReadBytes('\n')
			_ = p.send(`{"error": {"class": "GenericError", "desc": "no"}, "id": 1}`)
		}},
		{"an answer to another command", func(p *remote) {
			_ = p.send(greetLine)
			_, _ = p.r.ReadBytes('\n')
			_ = p.send(`{"return": {}, "id": 7}`)
		}},
		{"a monitor that goes", func(p *remote) { p.conn.Close() }},
		{"a monitor that goes after greeting", func(p *remote) {
			_ = p.send(greetLine)
			_, _ = p.r.ReadBytes('\n')
			p.conn.Close()
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, b := net.Pipe()
			defer b.Close()
			p := newRemote(t, b)
			go c.script(p)
			if cl, err := New(a, clock.NewDriven(epoch), nil); !isBroken(err) || cl != nil {
				t.Fatalf("New gave %v, %v", cl, err)
			}
			if !p.ended() {
				t.Error("the stream was left open")
			}
		})
	}
	t.Run("a monitor that says nothing", func(t *testing.T) {
		a, b := net.Pipe()
		defer b.Close()
		p := newRemote(t, b)
		clk := clock.NewDriven(epoch)
		out := make(chan error, 1)
		go func() { _, err := New(a, clk, nil); out <- err }()
		if err := clk.BlockUntil(1, time.Minute); err != nil {
			t.Fatal(err)
		}
		clk.Advance(greetTime - 1)
		select {
		case err := <-out:
			t.Fatalf("New gave up early: %v", err)
		default:
		}
		clk.Advance(1)
		if err := <-out; !errors.Is(err, ErrLate) {
			t.Fatalf("New gave %v", err)
		}
		if !p.ended() {
			t.Error("the stream was left open")
		}
	})
}

func TestExecute(t *testing.T) {
	t.Run("sends the command and takes its answer", func(t *testing.T) {
		c, p := open(t, clock.NewDriven(epoch), nil)
		for i, name := range []string{"query-status", "cont"} {
			out := ask(c, name)
			s := p.recv()
			if s.Execute != name || s.Arguments != nil || s.ID != i+2 {
				t.Fatalf("sent %+v", s)
			}
			p.reply(s.ID, `{"status": "running", "other": [1]}`)
			p.mustSend(`{"event": "A", "data": "` + strings.Repeat("z", 200) + `"}`)
			if err := <-out; err != nil {
				t.Fatal(err)
			}
		}
	})
	t.Run("sends the arguments of a command as a JSON object, and none where it has none", func(t *testing.T) {
		c, p := open(t, clock.NewDriven(epoch), nil)
		out := make(chan error, 1)
		go func() { out <- c.Run("device_add", map[string]any{"id": "usb1", "port": "1", "read-only": true}) }()
		s := p.recv()
		if s.Execute != "device_add" || string(s.Arguments) != `{"id":"usb1","port":"1","read-only":true}` || s.ID != 2 {
			t.Fatalf("sent %+v", s)
		}
		p.reply(s.ID, `{}`)
		if err := <-out; err != nil {
			t.Fatal(err)
		}
		go func() { out <- c.Run("cont", nil) }()
		if s := p.recv(); s.Arguments != nil || s.Execute != "cont" {
			t.Fatalf("sent %+v", s)
		}
	})
	t.Run("a refusal leaves the stream as it was", func(t *testing.T) {
		c, p := open(t, clock.NewDriven(epoch), nil)
		out := ask(c, "nope")
		s := p.recv()
		p.mustSend(`{"id": 2, "error": {"class": "CommandNotFound", "desc": "secret words"}}`)
		err := <-out
		if no, ok := errors.AsType[*Refusal](err); !ok || *no != (Refusal{"CommandNotFound", "secret words"}) ||
			!errors.Is(err, ErrRefused) || strings.Contains(err.Error(), "secret") {
			t.Fatalf("got %v", err)
		}
		out = ask(c, "nope")
		p.recv()
		p.mustSend(`{"id": 3, "error": "secret"}`)
		if no, ok := errors.AsType[*Refusal](<-out); !ok || *no != (Refusal{}) {
			t.Fatalf("a refusal of another shape: %+v", no)
		}
		out = ask(c, "cont")
		p.reply(p.recv().ID, `{}`)
		if err := <-out; err != nil || s.ID != 2 {
			t.Fatal(err)
		}
	})
	t.Run("one at a time", func(t *testing.T) {
		c, p := open(t, clock.NewDriven(epoch), nil)
		a, b := ask(c, "a"), ask(c, "b")
		for range 2 {
			p.reply(p.recv().ID, `{}`)
		}
		if err := errors.Join(<-a, <-b); err != nil {
			t.Fatal(err)
		}
	})
}

// A stream that breaks answers every command, the one in flight and each after it, with ErrBroken, and is closed.
func TestBreaks(t *testing.T) {
	long := strings.Repeat(" ", maxLine+1) + `{"event": "X"}`
	for _, c := range []struct {
		name string
		do   func(p *remote)
	}{
		{"an answer to another command", func(p *remote) { p.reply(9, `{}`) }},
		{"a malformed line", func(p *remote) { p.mustSend(`{"return": `) }},
		{"a line that is nothing", func(p *remote) { p.mustSend(`{"timestamp": {}}`) }},
		{"a second greeting", func(p *remote) { p.mustSend(greetLine) }},
		{"an overlong line", func(p *remote) { _ = p.send(long) }},
		{"the end of the stream", func(p *remote) { p.conn.Close() }},
		{"a line cut short by the end", func(p *remote) { _, _ = p.conn.Write([]byte(`{"event"`)); p.conn.Close() }},
	} {
		t.Run(c.name+" with a command in flight", func(t *testing.T) {
			cl, p := open(t, clock.NewDriven(epoch), nil)
			out := ask(cl, "cont")
			p.recv()
			c.do(p)
			if err := <-out; !isBroken(err) {
				t.Fatalf("the command in flight gave %v", err)
			}
			if err := cl.Execute("cont"); !isBroken(err) {
				t.Fatalf("the next gave %v", err)
			}
			if cl.Unanswered() {
				t.Error("the command is told as one that ran out of time")
			}
			if !p.ended() {
				t.Error("the stream was left open")
			}
		})
	}
	t.Run("an answer when none is asked for", func(t *testing.T) {
		cl, p := open(t, clock.NewDriven(epoch), nil)
		p.reply(2, `{}`)
		<-cl.Done()
		if err := cl.Execute("cont"); !isBroken(err) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("a write that fails", func(t *testing.T) {
		a, b := net.Pipe()
		p := newRemote(t, b)
		played := make(chan bool, 1)
		go func() { played <- p.greet() }()
		f := &failing{Conn: a}
		cl, err := New(f, clock.NewDriven(epoch), nil)
		if err != nil || !<-played {
			t.Fatal("did not open", err)
		}
		defer cl.Close()
		f.armed.Store(true)
		if err := cl.Execute("cont"); !isBroken(err) {
			t.Fatalf("got %v", err)
		}
		<-cl.Done()
		if !p.ended() {
			t.Error("the stream was left open")
		}
	})
	t.Run("a line one byte too long, ended by a bare newline", func(t *testing.T) {
		cl, p := open(t, clock.NewDriven(epoch), nil)
		go p.conn.Write([]byte(`{"event": "X"}` + strings.Repeat(" ", maxLine-len(`{"event": "X"}`)+1) + "\n"))
		<-cl.Done()
		if !p.ended() {
			t.Error("the stream was left open")
		}
	})
	t.Run("a line of the longest length is read", func(t *testing.T) {
		h, got := events()
		_, p := open(t, clock.NewDriven(epoch), h)
		const head, tail = `{"event": "BIG", "data": {"k": 1}, "x": "`, `"}`
		pad := maxLine - len(head) - len(tail)
		p.mustSend(head + strings.Repeat("x", pad) + tail)
		if e := <-got; e.Name != "BIG" || string(e.Data) != `{"k": 1}` {
			t.Fatalf("got %q with %q", e.Name, e.Data)
		}
	})
}

func TestTimeout(t *testing.T) {
	t.Run("a command left unanswered breaks the stream", func(t *testing.T) {
		clk := clock.NewDriven(epoch)
		h, got := events()
		c, p := open(t, clk, h)
		out := ask(c, "cont")
		id := p.recv().ID
		if err := clk.BlockUntil(1, time.Minute); err != nil {
			t.Fatal(err)
		}
		clk.Advance(timeout)
		if err := <-out; !isBroken(err) {
			t.Fatalf("got %v", err)
		}
		if !p.ended() {
			t.Error("the stream was left open")
		}
		if p.send(`{"return": {}, "id": `+strconv.Itoa(id)+`}`) == nil {
			t.Error("a late answer was taken")
		}
		if err := c.Execute("cont"); !isBroken(err) {
			t.Fatalf("the next gave %v", err)
		}
		<-c.Done()
		if !c.Unanswered() {
			t.Error("the command is not told as unanswered")
		}
		if len(got) != 0 {
			t.Error("an event came from nowhere")
		}
	})
	t.Run("a command that is answered stops its timer", func(t *testing.T) {
		clk := clock.NewDriven(epoch)
		c, p := open(t, clk, nil)
		out := ask(c, "cont")
		p.reply(p.recv().ID, `{}`)
		if err := <-out; err != nil {
			t.Fatal(err)
		}
		if n := clk.Waiters(); n != 0 {
			t.Fatalf("%d timers left", n)
		}
	})
	t.Run("a writer the monitor does not read", func(t *testing.T) {
		clk := clock.NewDriven(epoch)
		c, p := open(t, clk, nil)
		out := ask(c, "cont")
		if err := clk.BlockUntil(1, time.Minute); err != nil {
			t.Fatal(err)
		}
		clk.Advance(timeout)
		if err := <-out; !isBroken(err) {
			t.Fatalf("got %v", err)
		}
		if !p.ended() {
			t.Error("the stream was left open")
		}
	})
}

func TestClose(t *testing.T) {
	t.Run("ends a command in flight and every later one", func(t *testing.T) {
		c, p := open(t, clock.NewDriven(epoch), nil)
		out := ask(c, "cont")
		p.recv()
		c.Close()
		if err := <-out; !isBroken(err) {
			t.Fatalf("got %v", err)
		}
		if err := c.Execute("cont"); !isBroken(err) {
			t.Fatalf("the next gave %v", err)
		}
		if !p.ended() {
			t.Error("the stream was left open")
		}
		<-c.Done()
		c.Close()
	})
	t.Run("from many goroutines at once", func(t *testing.T) {
		c, p := open(t, clock.NewDriven(epoch), nil)
		out := ask(c, "cont")
		p.recv()
		var wg sync.WaitGroup
		for range 8 {
			wg.Add(2)
			go func() { defer wg.Done(); c.Close() }()
			go func() { defer wg.Done(); _ = c.Execute("cont") }()
		}
		wg.Wait()
		if err := <-out; !isBroken(err) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("returns once the reader has stopped", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			a, b := net.Pipe()
			defer b.Close()
			p := newRemote(t, b)
			played := make(chan bool, 1)
			go func() { played <- p.greet() }()
			slow := &lagging{Conn: a}
			c, err := New(slow, clock.NewDriven(epoch), nil)
			if err != nil || !<-played {
				t.Fatal("did not open", err)
			}
			slow.mu.Lock()
			slow.lag = true
			slow.mu.Unlock()
			c.Close()
			slow.mu.Lock()
			defer slow.mu.Unlock()
			if !slow.stopped {
				t.Error("Close returned with the reader still running")
			}
		})
	})
	t.Run("leaves no goroutine", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h, got := events()
			c, p := open(t, clock.NewDriven(epoch), h)
			p.mustSend(`{"event": "RESET"}`)
			out := ask(c, "cont")
			p.reply(p.recv().ID, `{}`)
			if err := <-out; err != nil {
				t.Fatal(err)
			}
			<-got
			c.Close()
			<-c.Done()
		})
	})
	t.Run("leaves no goroutine when the stream ended on its own", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c, p := open(t, clock.NewDriven(epoch), nil)
			p.conn.Close()
			<-c.Done()
		})
	})
}

// failing is a stream whose writes fail once armed.
type failing struct {
	net.Conn
	armed atomic.Bool
}

func (f *failing) Write(b []byte) (int, error) {
	if f.armed.Load() {
		return 0, io.ErrClosedPipe
	}
	return f.Conn.Write(b)
}

// lagging is a stream whose reads, once lag is set, end only some time after they are interrupted.
type lagging struct {
	net.Conn
	mu      sync.Mutex
	lag     bool
	stopped bool
}

func (l *lagging) Read(b []byte) (int, error) {
	n, err := l.Conn.Read(b)
	l.mu.Lock()
	lag := l.lag
	l.mu.Unlock()
	if err != nil && lag {
		time.Sleep(time.Second)
		l.mu.Lock()
		l.stopped = true
		l.mu.Unlock()
	}
	return n, err
}

func TestQuery(t *testing.T) {
	t.Run("an answer gives its value", func(t *testing.T) {
		c, p := open(t, clock.NewDriven(epoch), nil)
		type result struct {
			value string
			err   error
		}
		got := make(chan result, 1)
		go func() {
			v, _, err := c.Query("qom-get", map[string]any{"property": "x"}, "")
			got <- result{string(v), err}
		}()
		s := p.recv()
		if s.Execute != "qom-get" || string(s.Arguments) != `{"property":"x"}` {
			t.Fatalf("the monitor was sent %+v", s)
		}
		p.reply(s.ID, `true`)
		if r := <-got; r.err != nil || r.value != "true" {
			t.Errorf("Query gave %q, %v, want true", r.value, r.err)
		}
	})
	t.Run("a refusal is a refusal and leaves the client as it was", func(t *testing.T) {
		c, p := open(t, clock.NewDriven(epoch), nil)
		out := make(chan error, 1)
		go func() { _, _, err := c.Query("qom-get", nil, ""); out <- err }()
		p.mustSend(`{"error": {"class": "GenericError", "desc": "no"}, "id": ` + strconv.Itoa(p.recv().ID) + `}`)
		if err := <-out; !errors.Is(err, ErrRefused) {
			t.Fatalf("Query = %v, want ErrRefused", err)
		}
		next := ask(c, "cont")
		p.reply(p.recv().ID, `{}`)
		if err := <-next; err != nil {
			t.Errorf("the next command = %v after a refusal, want it to run", err)
		}
	})
	t.Run("a value past the bound breaks the stream", func(t *testing.T) {
		c, p := open(t, clock.NewDriven(epoch), nil)
		out := make(chan error, 1)
		go func() { _, _, err := c.Query("qom-get", nil, ""); out <- err }()
		p.reply(p.recv().ID, `"`+strings.Repeat("d", maxData)+`"`)
		if err := <-out; !isBroken(err) {
			t.Fatalf("Query = %v, want the stream broken", err)
		}
	})
	t.Run("an answer counts the events read before it, in the stream's order", func(t *testing.T) {
		c, p := open(t, clock.NewDriven(epoch), func(Event) {}, "RESET", "STOP")
		type result struct {
			seen uint64
			err  error
		}
		got := make(chan result, 1)
		go func() { _, n, err := c.Query("qom-get", nil, "RESET"); got <- result{n, err} }()
		s := p.recv()
		p.mustSend(`{"event": "STOP"}`)
		p.mustSend(`{"event": "RESET", "data": {"guest": true}}`)
		p.mustSend(`{"event": "RESET", "data": {"guest": false}}`)
		p.reply(s.ID, `false`)
		p.mustSend(`{"event": "RESET", "data": {"guest": true}}`)
		if r := <-got; r.err != nil || r.seen != 2 {
			t.Fatalf("Query counted %d, %v, want the 2 that came before the answer", r.seen, r.err)
		}
		next := make(chan uint64, 1)
		go func() { _, n, _ := c.Query("qom-get", nil, "RESET"); next <- n }()
		p.reply(p.recv().ID, `false`)
		if n := <-next; n != 3 || c.Seen("RESET") != 3 || c.Seen("STOP") != 1 || c.Seen("OTHER") != 0 {
			t.Errorf("the next answer counted %d, Seen RESET %d STOP %d, want 3, 3 and 1", n, c.Seen("RESET"), c.Seen("STOP"))
		}
	})
	t.Run("only the names given are counted, however many others come first", func(t *testing.T) {
		c, p := open(t, clock.NewDriven(epoch), func(Event) {}, "RESET")
		for i := range 64 {
			p.mustSend(`{"event": "E` + strconv.Itoa(i) + `"}`)
		}
		p.mustSend(`{"event": "RESET"}`)
		out := make(chan uint64, 1)
		go func() { _, n, _ := c.Query("x", nil, "RESET"); out <- n }()
		p.reply(p.recv().ID, `{}`)
		if n := <-out; n != 1 || c.Seen("E0") != 0 {
			t.Errorf("the reset after the others counted %d and the first other %d, want 1 and 0", n, c.Seen("E0"))
		}
	})
}
