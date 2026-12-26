// SPDX-License-Identifier: BSD-3-Clause

// Package qmp is a client of the machine protocol of a virtual machine monitor: one JSON message a line over a stream the
// caller opened.
//
// A client runs one command at a time and bounds each by a timeout on the clock it is given. A stream that breaks stays
// broken: it ends on a read or write that fails, a line that is overlong or not a greeting, an answer or an event, an
// event whose data is over 4 KiB, an answer of any command whose returned value is over 4 KiB, an answer to a command not
// asked, more events waiting than the handler has taken, a command that went unanswered past its timeout, and Close. An
// answer that would come after a timeout never does, since the timeout breaks the stream and closes it. Every command asked
// of a broken client fails with ErrBroken, and none of the monitor's words is in an error.
//
// Query gives the value of an answer, bounded as the data of an event is, and Seen counts the events of the names given to New
// in the order of the stream, apart from the handler, which lags the stream: a caller that must know whether an event came
// before an answer reads it from the answer's own count. Only those names are counted, so no other event a monitor sends
// can take the place of one.
//
// Events reach the handler one at a time, in the order they were read, on a goroutine of the client's own, so a handler
// that is slow holds up no command. The handler may call Execute and Close. Once the stream breaks, the handler is still
// given every event read before it, and Done closes after it returns from the last: a caller that has seen Done has seen
// every event that came before the end. Close instead drops the events that wait. No handler call starts once Close has
// returned, and none runs once Done is closed.
package qmp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"sync"
	"time"

	"github.com/sineferro/roost/clock"
)

var (
	// ErrBroken is the failure of every use of a stream that has broken, and of one that never opened.
	ErrBroken = errors.New("qmp: stream broken")
	// ErrLate is the failure of New where the monitor did not greet and negotiate in time.
	ErrLate = errors.New("qmp: no greeting in time")
	// ErrRefused is the monitor's answer that a command failed.
	ErrRefused = errors.New("qmp: command refused")
)

// Refusal is the ErrRefused of a command that the monitor answered so, with the words of the answer, "" for those that it lacks.
// They are not in the error's text.
type Refusal struct{ Class, Desc string }

func (*Refusal) Error() string { return ErrRefused.Error() }
func (*Refusal) Unwrap() error { return ErrRefused }

const (
	timeout   = 10 * time.Second // a command
	greetTime = time.Minute      // the greeting with its negotiation: a program on a loaded computer is slow to start
	maxLine   = 1 << 20
	maxEvents = 1024 // waiting for the handler
)

// Event is something the monitor said happened. Data is the event's data as written, nil if it had none.
type Event struct {
	Name string
	Data json.RawMessage
}

// Client is a monitor's stream. Its methods are safe to call from any goroutine.
type Client struct {
	conn    io.ReadWriteCloser
	clk     clock.Clock
	handler func(Event)
	r       *bufio.Reader
	buf     []byte

	exec sync.Mutex // one command at a time; holds next
	next int

	mu      sync.Mutex
	cond    *sync.Cond // the handler's goroutine waits on it for events and for the end
	pending *call
	counts  map[string]uint64 // the events read so far of each name that is counted
	queue   []Event
	broken  bool
	closed  bool

	unanswered bool // it broke for a command that ran out of time

	dead       chan struct{} // closed when the stream breaks
	readerDone chan struct{}
	done       chan struct{}
}

type call struct {
	id    int
	event string // whose count the answer is to be stamped with
	ans   chan message
	seen  uint64 // the events of that name read before the answer, set as it is read
}

// New reads the greeting from conn, negotiates, and returns a client of it.
// The handler, which may be nil, is given the events. The events named in counted are counted for Seen and Query. Close of
// conn must end a read and a write that wait on it. New closes conn if it fails, as Close does when it succeeds.
func New(conn io.ReadWriteCloser, clk clock.Clock, handler func(Event), counted ...string) (*Client, error) {
	if handler == nil {
		handler = func(Event) {}
	}
	counts := make(map[string]uint64, len(counted))
	for _, name := range counted {
		counts[name] = 0
	}
	c := &Client{conn: conn, clk: clk, handler: handler, r: bufio.NewReaderSize(conn, 4096),
		counts: counts, dead: make(chan struct{}), readerDone: make(chan struct{}), done: make(chan struct{})}
	c.cond = sync.NewCond(&c.mu)
	t := clk.AfterFunc(greetTime, c.fail)
	err := c.negotiate()
	inTime := t.Stop()
	if err != nil {
		c.fail()
		if !inTime {
			return nil, ErrLate
		}
		return nil, ErrBroken
	}
	go c.read()
	go c.dispatch()
	return c, nil
}

func (c *Client) negotiate() error {
	if m, err := c.message(); err != nil || m.kind != greeting {
		return ErrBroken
	}
	if err := c.ask("qmp_capabilities", nil); err != nil {
		return err
	}
	if a, err := c.message(); err != nil || a.kind != answer || a.id != c.next || a.refused {
		return ErrBroken
	}
	return nil
}

// ask writes the command name with its arguments, which are a JSON object or empty, as the next there is.
func (c *Client) ask(name string, args []byte) error {
	c.next++
	line := `{"execute":` + strconv.Quote(name) + `,"id":` + strconv.Itoa(c.next)
	if args != nil {
		line += `,"arguments":` + string(args)
	}
	_, err := io.WriteString(c.conn, line+"}\n")
	return err
}

// Execute runs the command name, a word of the protocol's, with no arguments. It fails with ErrRefused if the monitor refused,
// which a Refusal says why and which leaves the client as it was, and with ErrBroken if the stream is broken or breaks, which
// a command left unanswered for the timeout does.
func (c *Client) Execute(name string) error { return c.Run(name, nil) }

// Run is Execute with the command's arguments, which marshal as a JSON object; nil sends none. A value that does not marshal
// is a refusal.
func (c *Client) Run(name string, args any) error {
	_, _, err := c.Query(name, args, "")
	return err
}

// Query is Run that gives the value the monitor returned, which is a JSON value of at most 4 KiB as written: a longer one
// breaks the stream, as it would for any command. It also gives how many events named event were read before the answer was,
// in the order the stream gave them: a handler runs apart from the answers and so cannot say. The count of a name not given
// to New is 0.
func (c *Client) Query(name string, args any, event string) (json.RawMessage, uint64, error) {
	var raw []byte
	if args != nil {
		var err error
		if raw, err = json.Marshal(args); err != nil {
			return nil, 0, ErrRefused
		}
	}
	c.exec.Lock()
	defer c.exec.Unlock()
	p := &call{id: c.next + 1, event: event, ans: make(chan message, 1)}
	c.mu.Lock()
	if c.broken {
		c.mu.Unlock()
		return nil, 0, ErrBroken
	}
	c.pending = p
	c.mu.Unlock()
	t := c.clk.AfterFunc(timeout, c.expire)
	defer t.Stop()
	if err := c.ask(name, raw); err != nil {
		c.fail()
		return nil, 0, ErrBroken
	}
	var a message
	select {
	case a = <-p.ans:
	case <-c.dead:
		select {
		case a = <-p.ans:
		default:
			return nil, 0, ErrBroken
		}
	}
	if a.refused {
		no := new(Refusal)
		_ = json.Unmarshal(a.why, no) // a refusal of another shape is one without words
		return nil, 0, no
	}
	return a.value, p.seen, nil
}

// Seen is how many events named event have been read so far, which an answer read after it may have followed; 0 for a name
// not given to New.
func (c *Client) Seen(event string) uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.counts[event]
}

// Broken says whether the stream has broken.
func (c *Client) Broken() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.broken
}

// Unanswered says whether the stream broke for a command that went unanswered past its timeout.
func (c *Client) Unanswered() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.unanswered
}

// expire breaks the stream for a command that has had its time.
func (c *Client) expire() {
	c.mu.Lock()
	c.unanswered = c.unanswered || !c.broken
	c.mu.Unlock()
	c.fail()
}

// Done is closed once the stream has broken and the handler has returned from the last event it will be given.
func (c *Client) Done() <-chan struct{} { return c.done }

// Close breaks the stream, closes it, and returns once the client's reader has stopped. It does not wait for the
// handler, which may be the caller: Done says when that has returned. It is safe to call again, and concurrently.
func (c *Client) Close() {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	c.fail()
	<-c.readerDone
}

func (c *Client) fail() {
	c.mu.Lock()
	first := !c.broken
	c.broken = true
	c.mu.Unlock()
	if first {
		close(c.dead)
		_ = c.conn.Close()
	}
	c.cond.Broadcast()
}

// message reads and decodes the next line.
func (c *Client) message() (message, error) {
	c.buf = c.buf[:0]
	for {
		part, err := c.r.ReadSlice('\n')
		c.buf = append(c.buf, part...)
		switch {
		case len(c.buf) > maxLine+2:
			return message{}, ErrBroken
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case err != nil:
			return message{}, err
		}
		line := bytes.TrimSuffix(bytes.TrimSuffix(c.buf, []byte("\n")), []byte("\r"))
		if len(line) > maxLine {
			return message{}, ErrBroken
		}
		return decode(line)
	}
}

func (c *Client) read() {
	defer close(c.readerDone)
	for {
		m, err := c.message()
		switch {
		case err != nil:
		case m.kind == event:
			err = c.push(Event{m.name, m.data})
		case m.kind == answer:
			err = c.deliver(m)
		default:
			err = ErrBroken
		}
		if err != nil {
			c.fail()
			return
		}
	}
}

// push queues an event for the handler. Past the bound the handler has fallen too far behind to keep faith with the
// order, so the stream breaks instead of dropping one.
func (c *Client) push(e Event) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.queue) == maxEvents {
		return ErrBroken
	}
	if _, counted := c.counts[e.Name]; counted {
		c.counts[e.Name]++
	}
	c.queue = append(c.queue, e)
	c.cond.Signal()
	return nil
}

func (c *Client) deliver(m message) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	p := c.pending
	if p == nil || p.id != m.id {
		return ErrBroken
	}
	c.pending = nil
	p.seen = c.counts[p.event]
	p.ans <- m
	return nil
}

func (c *Client) dispatch() {
	defer close(c.done)
	for {
		c.mu.Lock()
		for len(c.queue) == 0 && !c.broken {
			c.cond.Wait()
		}
		if len(c.queue) == 0 || c.closed {
			c.mu.Unlock()
			return
		}
		e := c.queue[0]
		c.queue[0] = Event{}
		c.queue = c.queue[1:]
		c.mu.Unlock()
		c.handler(e)
	}
}
