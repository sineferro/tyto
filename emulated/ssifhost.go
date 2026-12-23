// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"context"
	"errors"
	"io"
	"net"
	"path/filepath"
	"time"

	"github.com/sineferro/tyto/emulated/ssif"
)

const (
	// ssifOp is how long the host waits for an answer to one byte on the bus: the emulator never gives up on its own, so the
	// host does.
	ssifOp = 2 * time.Second
	// ssifPause is how long the host waits before it sends a request again. The firmware's kernel waits 500 ms for its software
	// to answer; one that was late lets go of its answer, and a read that came too early is empty. A late answer also makes
	// the firmware drop the request after it, so a host that sent at once would get none.
	ssifPause = 3 * time.Second
	// ssifTries is how often a request is sent in all, the pauses between them making the time a firmware has to catch up.
	ssifTries = 5
	// ssifRefusals is how often a refused byte or address is tried again at once: the firmware refuses while it works.
	ssifRefusals = 50
	// ssifPoll is the longest the host waits before it asks again for an answer that the firmware refused to give yet, which its
	// software has not made: the request is not sent again, as the firmware has it. The waits start at ssifPollFirst, for a
	// quick answer, and double. ssifPolls of them are asked in all, which is as long as the firmware's slowest answers. A read
	// is never tried again at once: the firmware's kernel logs each one it refuses, and a run of them starves its software.
	ssifPollFirst = 10 * time.Millisecond
	ssifPoll      = 250 * time.Millisecond
	ssifPolls     = 80
	// ssifProbes is how many refusals of the start of a read, after its address and command were taken, show a firmware that
	// takes no read at all.
	ssifProbes = 3
	ssifSocket = "ssif.sock"
)

var (
	errLost    = errors.New("emulated: the connection to the bus was lost")
	errEmpty   = errors.New("emulated: the answer was empty")
	errRefused = errors.New("emulated: the firmware kept refusing")
	errOther   = errors.New("emulated: the answer is of another request")
	errBusy    = errors.New("emulated: the firmware has no answer to give yet")
)

// resendable says whether a failed send may be sent again, after the pause.
func resendable(err error) bool {
	return errors.Is(err, ErrStalled) || errors.Is(err, errLost) || errors.Is(err, errEmpty) || errors.Is(err, errRefused) ||
		errors.Is(err, errOther)
}

// ssifLink is the host's connection to the bus, which is the host's from the first start to the stop of each transfer.
type ssifLink struct {
	run     *run
	conn    net.Conn
	probed  bool
	release func() bool
}

type ssifHost struct {
	c    *Controller
	r    *run
	addr byte
	took bool // the firmware took a byte of the request, past its address
}

func (c *Controller) newSSIFHost(r *run) *ssifHost {
	return &ssifHost{c: c, r: r, addr: byte(c.cfg.Recipe.SSIF.Address)} //nolint:gosec // 0x08 to 0x77, as the file is checked
}

// ssifExchange sends body over the bus and returns the answer, sending it again after a pause where the firmware gave none.
func (c *Controller) ssifExchange(ctx context.Context, r *run, body []byte) ([]byte, error) {
	return c.newSSIFHost(r).exchange(ctx, body)
}

func (h *ssifHost) exchange(ctx context.Context, body []byte) ([]byte, error) {
	c, r := h.c, h.r
	if r.noSSIF && r.client.Seen(resetName) == r.noSSIFIn {
		return nil, ErrNoSSIF
	}
	// sent says the firmware has the request whole, and is to be asked for its answer, not sent it again.
	sent := false
	tries, polls, poll := 1, 1, ssifPollFirst
	for {
		raw, err := h.once(ctx, body, &sent)
		wait := ssifPause
		switch {
		case err == nil:
			return raw, nil
		case ctx.Err() != nil:
			h.close()
			return nil, c.stalled(r)
		case errors.Is(err, errBusy):
			if polls++; polls > ssifPolls {
				h.close()
				return nil, ErrStalled
			}
			wait, poll = poll, min(2*poll, ssifPoll)
		case !resendable(err):
			return nil, err
		default:
			sent, poll = false, ssifPollFirst
			if tries++; tries > ssifTries { // the limit: the connection is closed, which frees the bus
				h.close()
				return nil, ErrStalled
			}
		}
		t := c.cfg.Clock.NewTimer(wait)
		select {
		case <-t.C():
		case <-ctx.Done():
			t.Stop()
		}
	}
}

func (h *ssifHost) close() {
	if l := h.c.ssif; l != nil {
		l.release()
		l.conn.Close()
		h.c.ssif = nil
	}
}

// link is the connection to the emulator's socket for this run, made where there is none.
func (h *ssifHost) link(ctx context.Context) (*ssifLink, error) {
	if l := h.c.ssif; l != nil && l.run == h.r {
		return l, nil
	}
	h.close()
	conn, err := new(net.Dialer).DialContext(ctx, "unix", filepath.Join(h.c.cfg.Directory, ssifSocket))
	if err != nil {
		return nil, h.c.stalled(h.r)
	}
	h.c.ssif = &ssifLink{run: h.r, conn: conn, release: context.AfterFunc(h.r.ctx, func() { conn.Close() })}
	return h.c.ssif, nil
}

// op sends one request of the controller's protocol, and gives the answer to the kinds that have one.
func (h *ssifHost) op(ctx context.Context, op, v byte) (byte, error) {
	l := h.c.ssif
	if l == nil {
		return 0, errLost
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer h.c.cfg.Clock.AfterFunc(ssifOp, cancel).Stop() // armed before the byte goes, so that whoever sees it may wait on it
	if _, err := l.conn.Write([]byte{op, v}); err != nil {
		h.close()
		return 0, errLost
	}
	if op == 'n' || op == 'p' {
		return 0, nil
	}
	stop := context.AfterFunc(ctx, func() { _ = l.conn.SetReadDeadline(time.Unix(1, 0)) })
	var b [1]byte
	_, err := io.ReadFull(l.conn, b[:])
	if !stop() {
		h.close()
		return 0, ErrStalled
	}
	if err != nil {
		h.close()
		return 0, errLost
	}
	return b[0], nil
}

// put sends a byte that the target may refuse, and says whether it took it.
func (h *ssifHost) put(ctx context.Context, op, v byte) (bool, error) {
	got, err := h.op(ctx, op, v)
	return got == 0, err
}

// stop ends the transfer, which frees the bus.
func (h *ssifHost) stop(ctx context.Context) error {
	_, err := h.op(ctx, 'p', 0)
	return err
}

// tryWrite is one write of a block: the address, the command, the length and the bytes. False means the target refused one of
// them, and the transfer was stopped.
func (h *ssifHost) tryWrite(ctx context.Context, p ssif.Part) (bool, error) {
	steps := append([]byte{p.Cmd, byte(len(p.Data))}, p.Data...) //nolint:gosec // at most a block
	ok, err := h.put(ctx, 'W', h.addr)
	for i := 0; ok && err == nil && i < len(steps); i++ {
		ok, err = h.put(ctx, 'w', steps[i])
		h.took = h.took || ok && err == nil
	}
	if err != nil {
		return false, err
	}
	return ok, h.stop(ctx)
}

func (h *ssifHost) write(ctx context.Context, p ssif.Part) error {
	for range ssifRefusals {
		ok, err := h.tryWrite(ctx, p)
		if err != nil || ok {
			return err
		}
	}
	return errRefused
}

// readEnd is how the start of a read ended.
type readEnd int

const (
	readGiven readEnd = iota
	readRefused
	readNoRead // its address and command were taken and the read itself refused
)

// tryRead is one read of a block: the address and command written, then a read of it with a repeated start. The block is the
// bytes the target gives, as many as its first byte says.
func (h *ssifHost) tryRead(ctx context.Context, cmd byte) ([]byte, readEnd, error) {
	for _, step := range [...]struct{ op, v byte }{{'W', h.addr}, {'w', cmd}} {
		ok, err := h.put(ctx, step.op, step.v)
		if err != nil {
			return nil, readGiven, err
		}
		if !ok {
			return nil, readRefused, h.stop(ctx)
		}
	}
	ok, err := h.put(ctx, 'R', h.addr)
	if err != nil {
		return nil, readGiven, err
	}
	if !ok {
		return nil, readNoRead, h.stop(ctx)
	}
	n, err := h.op(ctx, 'r', 0)
	if err != nil {
		return nil, readGiven, err
	}
	if n > ssif.Block {
		_, _ = h.op(ctx, 'n', 0)
		_ = h.stop(ctx)
		return nil, readGiven, ErrBadAnswer
	}
	block := make([]byte, 0, n)
	for range n {
		b, err := h.op(ctx, 'r', 0)
		if err != nil {
			return nil, readGiven, err
		}
		block = append(block, b)
	}
	_, _ = h.op(ctx, 'n', 0)
	return block, readGiven, h.stop(ctx)
}

func (h *ssifHost) read(ctx context.Context, cmd byte) ([]byte, error) {
	for range ssifRefusals {
		block, how, err := h.tryRead(ctx, cmd)
		switch {
		case err != nil || how == readGiven:
			return block, err
		case cmd == ssif.Read: // its software is at work
			return nil, errBusy
		}
	}
	return nil, errBusy
}

// probe reads once before the first request of a link, when the firmware has nothing to give: a firmware that takes no read at
// all refuses the start of it every time, which the firmware at work on a request never does at the start of a transfer.
func (h *ssifHost) probe(ctx context.Context) error {
	noRead, resets := 0, h.r.client.Seen(resetName)
	for range ssifRefusals {
		_, how, err := h.tryRead(ctx, ssif.Read)
		switch {
		case err != nil:
			return err
		case how == readGiven:
			h.c.ssif.probed = true
			return nil
		case how == readNoRead:
			if noRead++; noRead == ssifProbes {
				h.r.noSSIF, h.r.noSSIFIn = true, resets
				h.c.logLine("the firmware refuses IPMI over SMBus: no request is sent to it")
				return ErrNoSSIF
			}
		}
	}
	return errRefused
}

// once sends the request, unless the firmware has it, and reads its answer, one try.
func (h *ssifHost) once(ctx context.Context, body []byte, sent *bool) ([]byte, error) {
	parts, err := ssif.Parts(body)
	if err != nil {
		return nil, ErrBadAnswer
	}
	l, err := h.link(ctx)
	if err != nil {
		return nil, err
	}
	if !l.probed {
		if err := h.probe(ctx); err != nil {
			return nil, err
		}
	}
	for _, p := range parts {
		if *sent {
			break
		}
		if err := h.write(ctx, p); err != nil {
			return nil, err
		}
	}
	*sent = true
	var a ssif.Answer
	block, err := h.read(ctx, ssif.Read)
	if err != nil {
		return nil, err
	}
	done, err := a.Start(block)
	for !done && err == nil {
		if block, err = h.read(ctx, ssif.ReadMore); err != nil {
			return nil, err
		}
		done, err = a.Next(block)
	}
	switch {
	case errors.Is(err, ssif.ErrEmpty):
		return nil, errEmpty
	case err != nil:
		h.close()
		return nil, ErrBadAnswer
	}
	if raw := a.Message(); len(raw) >= 3 && raw[0]>>2 == body[0]>>2+1 && raw[1] == body[1] {
		return raw, nil
	}
	return nil, errOther
}
