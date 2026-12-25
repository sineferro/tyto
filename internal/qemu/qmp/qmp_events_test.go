// SPDX-License-Identifier: BSD-3-Clause

package qmp

import (
	"strconv"
	"testing"

	"github.com/sineferro/roost/clock"
)

// held is a handler that stops on each event until the test lets it go, saying so when it has started.
type held struct {
	got     chan Event
	entered chan struct{}
	release chan struct{}
}

func newHeld() *held {
	return &held{got: make(chan Event, 4096), entered: make(chan struct{}, 4096), release: make(chan struct{})}
}

func (h *held) handle(e Event) {
	h.entered <- struct{}{}
	<-h.release
	h.got <- e
}

func isDone(c *Client) bool {
	select {
	case <-c.Done():
		return true
	default:
		return false
	}
}

func TestEvents(t *testing.T) {
	t.Run("come in order, with their data", func(t *testing.T) {
		h, got := events()
		_, p := open(t, clock.NewDriven(epoch), h)
		p.mustSend(`{"timestamp": {"seconds": 1, "microseconds": 2}, "event": "RESET", "data": {"guest": false}, "extra": [1]}`)
		p.mustSend(`{"event": "STOP"}`)
		p.mustSend(`{"event": "SHUTDOWN", "data": {"guest": true, "reason": "guest-shutdown"}}`)
		for _, want := range []Event{{"RESET", []byte(`{"guest": false}`)}, {"STOP", nil},
			{"SHUTDOWN", []byte(`{"guest": true, "reason": "guest-shutdown"}`)}} {
			if e := <-got; e.Name != want.Name || string(e.Data) != string(want.Data) || (e.Data == nil) != (want.Data == nil) {
				t.Fatalf("got %s %q, want %s %q", e.Name, e.Data, want.Name, want.Data)
			}
		}
	})
	t.Run("a slow handler holds up no command", func(t *testing.T) {
		h := newHeld()
		c, p := open(t, clock.NewDriven(epoch), h.handle)
		p.mustSend(`{"event": "A"}`)
		<-h.entered
		out := ask(c, "cont")
		p.reply(p.recv().ID, `{}`)
		if err := <-out; err != nil {
			t.Fatal(err)
		}
		close(h.release)
	})
	t.Run("a handler may ask a command", func(t *testing.T) {
		var c *Client
		asked := make(chan error, 1)
		var p *remote
		c, p = open(t, clock.NewDriven(epoch), func(e Event) {
			if e.Name == "A" {
				asked <- c.Execute("cont")
			}
		})
		p.mustSend(`{"event": "A"}`)
		p.reply(p.recv().ID, `{}`)
		if err := <-asked; err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a handler may close the client", func(t *testing.T) {
		var c *Client
		var p *remote
		c, p = open(t, clock.NewDriven(epoch), func(Event) { c.Close() })
		p.mustSend(`{"event": "A"}`)
		<-c.Done()
		if !p.ended() {
			t.Error("the stream was left open")
		}
	})
	t.Run("all that came before the end are given, and Done follows the last", func(t *testing.T) {
		h := newHeld()
		c, p := open(t, clock.NewDriven(epoch), h.handle)
		for _, n := range []string{"1", "2", "3"} {
			p.mustSend(`{"event": "E` + n + `"}`)
		}
		<-h.entered
		p.conn.Close()
		if isDone(c) {
			t.Fatal("Done closed with events to give")
		}
		close(h.release)
		<-c.Done()
		close(h.got)
		var names []string
		for e := range h.got {
			names = append(names, e.Name)
		}
		if len(names) != 3 || names[0] != "E1" || names[1] != "E2" || names[2] != "E3" {
			t.Fatalf("got %v", names)
		}
		if len(h.entered) != 2 {
			t.Fatalf("handler started %d times", len(h.entered)+1)
		}
	})
	t.Run("more than wait is a break", func(t *testing.T) {
		h := newHeld()
		c, p := open(t, clock.NewDriven(epoch), h.handle)
		p.mustSend(`{"event": "E0"}`)
		<-h.entered
		for n := 1; p.send(`{"event": "E`+strconv.Itoa(n)+`"}`) == nil; n++ {
			if n > maxEvents+10 {
				t.Fatal("the stream did not break")
			}
		}
		close(h.release)
		<-c.Done()
		close(h.got)
		n := 0
		for e := range h.got {
			if e.Name != "E"+strconv.Itoa(n) {
				t.Fatalf("event %d is %s", n, e.Name)
			}
			n++
		}
		if n != 1+maxEvents {
			t.Fatalf("%d events given", n)
		}
		if err := c.Execute("cont"); !isBroken(err) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("Close drops what waits", func(t *testing.T) {
		h := newHeld()
		c, p := open(t, clock.NewDriven(epoch), h.handle)
		for _, n := range []string{"1", "2", "3", "4"} {
			p.mustSend(`{"event": "E` + n + `"}`)
		}
		<-h.entered
		c.Close()
		close(h.release)
		<-c.Done()
		close(h.got)
		var names []string
		for e := range h.got {
			names = append(names, e.Name)
		}
		if len(names) != 1 || names[0] != "E1" {
			t.Fatalf("got %v", names)
		}
	})
}
