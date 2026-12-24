// SPDX-License-Identifier: BSD-3-Clause

package ipmiclient

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/internal/rmcp"
)

var (
	// ErrSilent is that nothing at all came within the wait, or before the fence.
	ErrSilent = errors.New("ipmiclient: no answer")
	// ErrAnswer is that what came is not the one answer to what was sent: it belongs to another request, it says what an
	// answer to this one cannot say, or, before a fence, it is a second answer.
	ErrAnswer = errors.New("ipmiclient: not an answer to the request")
)

// StatusError is a status other than rmcp.StatusOK in the answer to a message of a session setup.
type StatusError struct {
	// Answer is the payload type of the answer: rmcp.PayloadOpenResponse, PayloadRAKP2 or PayloadRAKP4.
	Answer uint8
	Status rmcp.Status
}

func (e StatusError) Error() string {
	return fmt.Sprintf("ipmiclient: status %#02x in the answer of payload type %#02x", uint8(e.Status), e.Answer)
}

// CompletionError is a completion code other than zero.
type CompletionError uint8

func (e CompletionError) Error() string {
	return fmt.Sprintf("ipmiclient: completion code %#02x", uint8(e))
}

// Client is a remote console on one connection, which any number of sessions share. Its calls come one at a time; only
// Close may come during another, which it ends with net.ErrClosed.
type Client struct {
	// Wait is how long an answer is waited for, 10 seconds unless set.
	Wait time.Duration
	// Fence has each call send a ping after its datagrams, whose pong ends the wait: what was not answered by then will not
	// be. It needs a server that answers in the order of arrival. Where no pong comes, Wait still ends the call. A closed
	// port may refuse the ping once the call has ended, which fails the next call: ask such a port without a fence.
	Fence bool
	// Prompt has a fenced call end at its answer, as one with no fence does: a server that goes down as it answers sends no
	// pong. The call tells nothing of what comes after.
	Prompt bool
	// LUN is the logical unit that commands are for.
	LUN uint8
	// Outgoing, when set, gives what is sent in place of a datagram: nothing, the datagram changed, or several. It sees
	// each datagram that a call makes but the fence, and none that Send is given.
	Outgoing func(datagram []byte) [][]byte
	// Incoming, when set, is given each datagram that a call takes, as it came.
	Incoming func(datagram []byte)

	conn  net.Conn
	clock clock.Clock
	seed  []byte
	drawn uint64
	tags  uint8

	came   chan arrival
	kept   [][]byte        // what had come before the call under way
	sol    map[uint32]*SOL // the payload that each session activated last, by the console's id of it
	closed context.Context
	end    context.CancelFunc
	ended  chan struct{}
}

// arrival is a datagram, or the error of the read that failed in its place.
type arrival struct {
	datagram []byte
	err      error
}

// New is a console on conn, which it owns from then on. The connection keeps the bounds of a datagram, as a connected UDP
// socket does.
func New(conn net.Conn, clk clock.Clock, seed []byte) *Client {
	// The buffer keeps a server on a net.Pipe from waiting to answer while the client waits to send.
	c := &Client{Wait: 10 * time.Second, conn: conn, clock: clk, seed: slices.Clone(seed), came: make(chan arrival, 64),
		ended: make(chan struct{}), sol: map[uint32]*SOL{}}
	c.closed, c.end = context.WithCancel(context.Background())
	c.tags = c.draw()[0]
	go c.read()
	return c
}

// Close closes the connection, and returns once nothing reads it. It closes no session.
func (c *Client) Close() error {
	c.end()
	err := c.conn.Close()
	<-c.ended
	return err
}

// read hands over what comes until Close. A read that fails ends nothing, since a UDP socket tells of a closed port so and
// may be answered on the next datagram.
func (c *Client) read() {
	defer close(c.ended)
	b := make([]byte, 1<<16)
	for {
		n, err := c.conn.Read(b)
		if c.closed.Err() != nil {
			return
		}
		a := arrival{err: err}
		if err == nil {
			a.datagram = slices.Clone(b[:n])
		}
		select {
		case c.came <- a:
		case <-c.closed.Done():
			return
		}
	}
}

// draw is the next 16 bytes that the seed gives.
func (c *Client) draw() [16]byte {
	c.drawn++
	m := hmac.New(sha256.New, c.seed)
	m.Write(binary.BigEndian.AppendUint64(nil, c.drawn))
	return [16]byte(m.Sum(nil))
}

// tag is the next message tag. It is never FFh, which asks a Ping for no answer.
func (c *Client) tag() uint8 {
	c.tags = (c.tags + 1) % 0xff
	return c.tags
}

// Send sends the bytes as they are.
func (c *Client) Send(datagram []byte) error {
	_, err := c.conn.Write(datagram)
	return err
}

// write sends a datagram of a call, until ctx ends.
func (c *Client) write(ctx context.Context, datagram []byte) error {
	expired := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(expired)
		_ = c.conn.SetWriteDeadline(time.Unix(1, 0))
	})
	err := c.Send(datagram)
	if !stop() {
		<-expired
		_ = c.conn.SetWriteDeadline(time.Time{})
	}
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return ctx.Err()
	}
	return err
}

// Receive gives the next datagram to come, as it came.
func (c *Client) Receive(ctx context.Context) ([]byte, error) {
	w := wait{timer: c.clock.NewTimer(c.Wait)}
	defer w.timer.Stop()
	return c.next(ctx, &w)
}

// wait is the time a call has for an answer.
type wait struct {
	timer clock.Timer
	over  bool
}

// next is the next datagram. Once the wait is over it is one that has come already, or else ErrSilent.
func (c *Client) next(ctx context.Context, w *wait) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(c.kept) > 0 {
		b := c.kept[0]
		c.kept = c.kept[1:]
		return c.taken(b), nil
	}
	if !w.over {
		select {
		case a := <-c.came:
			return c.taken(a.datagram), a.err
		case <-w.timer.C():
			w.over = true
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-c.closed.Done():
			return nil, net.ErrClosed
		}
	}
	select {
	case a := <-c.came:
		return c.taken(a.datagram), a.err
	default:
		return nil, ErrSilent
	}
}

func (c *Client) taken(datagram []byte) []byte {
	if c.Incoming != nil && datagram != nil {
		c.Incoming(datagram)
	}
	return datagram
}

// keep sets aside the datagrams that have come, and forgets the refusals of those sent before.
func (c *Client) keep() {
	for {
		select {
		case a := <-c.came:
			if a.err == nil {
				c.kept = append(c.kept, a.datagram)
			}
		default:
			return
		}
	}
}

// outgoing is what goes out for a datagram that a call makes.
func (c *Client) outgoing(datagram []byte) [][]byte {
	if c.Outgoing != nil {
		return c.Outgoing(datagram)
	}
	return [][]byte{datagram}
}

// exchange sends a request and has take judge each datagram that comes, until one answers it or is wrong. take reports
// whether a datagram answers the request, and what is wrong with it or with the answer. With a fence all that comes before
// the pong is judged, and the first that is wrong is told.
func (c *Client) exchange(ctx context.Context, request []byte, take func(rmcp.Datagram) (bool, error)) error {
	out := c.outgoing(request)
	var fence rmcp.Ping
	if c.Fence {
		fence.Tag = c.tag()
		b, err := rmcp.Encode(fence)
		if err != nil {
			return err
		}
		out = append(slices.Clone(out), b)
	}
	c.keep()
	// Armed before the first datagram goes, so that a test may advance the clock once the server has it.
	w := wait{timer: c.clock.NewTimer(c.Wait)}
	defer w.timer.Stop()
	for _, b := range out {
		if err := c.write(ctx, b); err != nil {
			return err
		}
	}
	verdict, answered, wrong := ErrSilent, false, false
	for {
		b, err := c.next(ctx, &w)
		if errors.Is(err, ErrSilent) {
			return verdict
		}
		if err != nil {
			return err
		}
		d, err := rmcp.Decode(b, len(b))
		if p, ok := d.(rmcp.Pong); ok && c.Fence {
			if p.Tag == fence.Tag {
				return verdict
			}
			if c.Prompt { // that of a call which did not wait for it
				continue
			}
		}
		answers, serial := false, false
		if err == nil {
			serial, err = c.aside(d)
		}
		if serial && err == nil {
			continue
		}
		if err == nil {
			answers, err = take(d)
		}
		switch {
		case wrong:
		case answers && answered:
			verdict, wrong = ErrAnswer, true
		case answers:
			verdict, answered = err, true
		case err != nil:
			verdict, wrong = err, true
		case !answered:
			verdict = ErrAnswer
		}
		if (answered || wrong) && (!c.Fence || c.Prompt) {
			return verdict
		}
	}
}

// Ping sends an ASF Presence Ping and gives the Pong of its tag.
func (c *Client) Ping(ctx context.Context) (rmcp.Pong, error) {
	ping := rmcp.Ping{Tag: c.tag()}
	b, err := rmcp.Encode(ping)
	if err != nil {
		return rmcp.Pong{}, err
	}
	var pong rmcp.Pong
	err = c.exchange(ctx, b, func(d rmcp.Datagram) (bool, error) {
		p, ok := d.(rmcp.Pong)
		if !ok || p.Tag != ping.Tag {
			return false, nil
		}
		pong = p
		return true, nil
	})
	return pong, err
}

// The addresses of the managed system and of a remote console in a message.
const (
	systemAddress  = 0x20
	consoleAddress = 0x81
)

// command sends a request in what seal makes of it and gives its response. open gives the message of a datagram, or
// nil where the datagram is not one of seal's kind.
func (c *Client) command(ctx context.Context, netFn, command uint8, data []byte, seal func([]byte) ([]byte, error),
	open func(rmcp.Datagram) ([]byte, error)) (rmcp.Message, error) {
	m := rmcp.Message{To: systemAddress, ToLUN: c.LUN, From: consoleAddress, NetFn: netFn, Sequence: c.tag() & 0x3f,
		Command: command, Data: data}
	request, err := m.MarshalBinary()
	if err != nil {
		return rmcp.Message{}, err
	}
	sealed, err := seal(request)
	if err != nil {
		return rmcp.Message{}, err
	}
	var response rmcp.Message
	err = c.exchange(ctx, sealed, func(d rmcp.Datagram) (bool, error) {
		b, err := open(d)
		if b == nil || err != nil {
			return false, err
		}
		r, err := rmcp.ParseMessage(b)
		if err != nil {
			return false, err
		}
		// The addresses are left alone, since some servers answer one of their own choosing.
		if r.NetFn != m.NetFn|1 || r.Sequence != m.Sequence || r.Command != m.Command {
			return false, nil
		}
		response = r
		if r.Completion != 0 {
			return true, CompletionError(r.Completion)
		}
		return true, nil
	})
	return response, err
}

// Command runs a command outside a session, in RMCP+ framing. As in every command, the response comes beside a
// CompletionError when its code is not zero, and its addresses are the caller's to judge.
func (c *Client) Command(ctx context.Context, netFn, command uint8, data ...byte) (rmcp.Message, error) {
	return c.command(ctx, netFn, command, data,
		func(b []byte) ([]byte, error) { return rmcp.Encode(rmcp.Packet{Payload: b}) },
		func(d rmcp.Datagram) ([]byte, error) {
			if p, ok := d.(rmcp.Packet); ok && p.SessionID == 0 && p.Type == rmcp.PayloadIPMI {
				return p.Payload, nil
			}
			return nil, nil
		})
}

// LegacyCommand runs a command outside a session as Command does, in IPMI 1.5 framing.
func (c *Client) LegacyCommand(ctx context.Context, netFn, command uint8, data ...byte) (rmcp.Message, error) {
	return c.command(ctx, netFn, command, data,
		func(b []byte) ([]byte, error) { return rmcp.Encode(rmcp.Legacy{Payload: b}) },
		func(d rmcp.Datagram) ([]byte, error) {
			l, _ := d.(rmcp.Legacy)
			return l.Payload, nil
		})
}

// The commands of the application function that a console sends of its own accord, and the channel that means the one a
// request comes on.
const (
	netFnApp                   = 0x06
	getChannelAuthCapabilities = 0x38
	setSessionPrivilegeLevel   = 0x3b
	closeSession               = 0x3c
	getChannelCipherSuites     = 0x54

	thisChannel = 0x0e
)

// Capabilities is the data of Get Channel Authentication Capabilities, asked in IPMI 1.5 framing for the RMCP+ data of
// the channel at a privilege level.
func (c *Client) Capabilities(ctx context.Context, level ipmi.Privilege) ([]byte, error) {
	m, err := c.LegacyCommand(ctx, netFnApp, getChannelAuthCapabilities, 0x80|thisChannel, byte(level))
	return m.Data, err
}

// CipherSuites is the cipher suite records of the channel, joined from as many answers of Get Channel Cipher Suites as
// they take.
func (c *Client) CipherSuites(ctx context.Context) ([]byte, error) {
	const most, lists = 16, 64 // record bytes in an answer, and answers
	var records []byte
	for i := range byte(lists) {
		m, err := c.Command(ctx, netFnApp, getChannelCipherSuites, thisChannel, rmcp.PayloadIPMI, 0x80|i)
		if err != nil {
			return nil, err
		}
		b := m.Data
		if len(b) == 0 || len(b) > 1+most {
			return nil, ErrAnswer
		}
		records = append(records, b[1:]...)
		if len(b) < 1+most {
			break
		}
	}
	return records, nil
}
