// SPDX-License-Identifier: BSD-3-Clause

package qmp

import (
	"bufio"
	"encoding/json"
	"errors"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
)

const greetLine = `{"QMP": {"version": {"qemu": {"micro": 3, "minor": 1, "major": 11}, "package": ""}, "capabilities": ["oob"]}}`

var epoch = time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)

// remote is the monitor's end of a stream, played by a test.
type remote struct {
	t    *testing.T
	conn net.Conn
	r    *bufio.Reader
}

type sent struct {
	Execute   string          `json:"execute"`
	Arguments json.RawMessage `json:"arguments"`
	ID        int             `json:"id"`
}

func newRemote(t *testing.T, conn net.Conn) *remote {
	return &remote{t: t, conn: conn, r: bufio.NewReader(conn)}
}

func (p *remote) send(line string) error {
	_, err := p.conn.Write([]byte(line + "\r\n"))
	return err
}

func (p *remote) mustSend(line string) {
	p.t.Helper()
	if err := p.send(line); err != nil {
		p.t.Fatalf("the monitor could not send: %v", err)
	}
}

// recv is the next command the client sent.
func (p *remote) recv() sent {
	p.t.Helper()
	line, err := p.r.ReadBytes('\n')
	if err != nil {
		p.t.Fatalf("the monitor read nothing: %v", err)
	}
	var s sent
	if err := json.Unmarshal(line, &s); err != nil {
		p.t.Fatalf("the client sent %q: %v", line, err)
	}
	return s
}

// ended says whether the client has closed the stream, which is the only thing it can have left to say.
func (p *remote) ended() bool {
	_, err := p.r.ReadByte()
	return err != nil
}

func (p *remote) reply(id int, result string) {
	p.t.Helper()
	p.mustSend(`{"return": ` + result + `, "id": ` + strconv.Itoa(id) + `}`)
}

// greet plays the monitor's part of the opening, and reports whether it was played to the end.
func (p *remote) greet() bool {
	if p.send(greetLine) != nil {
		return false
	}
	s, err := p.r.ReadBytes('\n')
	if err != nil || string(s) != `{"execute":"qmp_capabilities","id":1}`+"\n" {
		return false
	}
	return p.send(`{"return": {}, "id": 1}`) == nil
}

// open is a client of a monitor that has greeted, counting the events named in counted, and the monitor's end. Neither is
// closed by the test.
func open(t *testing.T, clk clock.Clock, handler func(Event), counted ...string) (*Client, *remote) {
	t.Helper()
	a, b := net.Pipe()
	p := newRemote(t, b)
	played := make(chan bool, 1)
	go func() { played <- p.greet() }()
	c, err := New(a, clk, handler, counted...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if !<-played {
		t.Fatal("the client did not negotiate as expected")
	}
	t.Cleanup(func() { c.Close(); b.Close() })
	return c, p
}

// ask runs a command with no arguments on a goroutine and gives its result on the channel.
func ask(c *Client, name string) <-chan error {
	out := make(chan error, 1)
	go func() { out <- c.Execute(name) }()
	return out
}

func isBroken(err error) bool { return errors.Is(err, ErrBroken) }

// events is a handler that hands each event to the test, which takes them as it likes.
func events() (func(Event), chan Event) {
	ch := make(chan Event, 4096)
	return func(e Event) { ch <- e }, ch
}
