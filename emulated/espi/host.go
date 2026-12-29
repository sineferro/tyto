// SPDX-License-Identifier: BSD-3-Clause

// Package espi plays the host's chipset on an emulated controller's eSPI bus, over the socket of the emulator's device for it:
// it brings the bus up, shows the computer's power and resets on the virtual wires, answers what the firmware asks the chipset
// over OOB messages, and gives it the chipset's flash. The machine never waits for it, but for the wires of a boot where a
// request of the host's asks for them.
package espi

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"net"
	"sync"
	"time"

	"github.com/sineferro/roost/clock"
)

const (
	// stepBound is how long the host waits for one word of the other side: the firmware's acknowledgement of a warning, or the
	// emulator's of a wire. It goes on without it then, as a chipset does.
	stepBound = time.Second
	// resetHold is how long the platform's reset is held at least. A chipset holds it a millisecond or more; this has an
	// emulated firmware see both of its edges.
	resetHold = 10 * time.Millisecond
	// settleBound is how long a request of the host's is held for the wires of its boot.
	settleBound = 2 * time.Second
	// maxAnswers is how many answers wait for the firmware to take the one before; a request past them gets none.
	maxAnswers = 8
)

// The configuration registers, and the bits of a channel's.
const (
	regPeripheral uint16 = 0x10
	regWires      uint16 = 0x20
	regOOB        uint16 = 0x30
	regFlash      uint16 = 0x40

	channelEnable uint32 = 1 << 0
	channelReady  uint32 = 1 << 1
	channelUp            = channelEnable | channelReady
	// busMaster lets the peripheral channel make cycles of its own. The host sets it as it comes out of its reset, and the
	// reset clears it, so that the emulator's state tells whether it has met either.
	busMaster uint32 = 1 << 2
)

// The host's wires, by the index of their group, and the firmware's answer to the warning of a reset. In a group's second byte
// the upper half says which wires it tells.
const (
	groupSleep, sleepS3, sleepS4, sleepS5 = 0x02, 1 << 0, 1 << 1, 1 << 2
	groupReset, susStat, platformReset    = 0x03, 1 << 0, 1 << 1
	groupWarn, resetWarning               = 0x07, 1 << 0
	groupSus, susWarn                     = 0x41, 1 << 0
	groupFirmware, resetAcknowledged      = 0x06, 1 << 3
)

// Power is the computer's power as a chipset shows it.
type Power int

const (
	Off      Power = iota // and its AC there: soft off
	Starting              // its supplies come up, and it is held in reset
	On
)

// Computer is what the wires follow of the machine's computer: its power, and how many times it was reset and had its power
// cycled, which only have to differ from what they were.
type Computer struct {
	Power  Power
	Resets uint64
	Cycles uint64
}

// Config is what the host takes of the machine and the node. Temperature is the chipset's in whole degrees, false for no
// reading; Now is the computer's clock; Log writes a line. Each may be called from any goroutine and waits for nothing. Flash is
// what the firmware reaches over the bus, nil for none.
type Config struct {
	Clock       clock.Clock
	Temperature func() (int, bool)
	Now         func() time.Time
	Log         func(string)
	Flash       *Flash
	identity    func() uint64 // a test's; random where nil
}

// phase is what the host waits for before it changes the wires on.
type phase int

const (
	still  phase = iota
	rising       // the emulator has yet to say that the computer is out of its reset
	warned       // the firmware has yet to acknowledge the warning of a reset
	down         // the reset is held, and the emulator has yet to say that it met it
)

// Host is the chipset's end of the bus, over every connection to the emulator.
type Host struct {
	cfg   Config
	nudge chan struct{}

	mu      sync.Mutex
	link    link
	answers [][]byte
	want    Computer
	logged  map[string]bool
	// changed is closed, and made anew, as the wires come to show what the machine says or the connection ends.
	changed chan struct{}
	// moves counts the connections and what the wires were told, and spent is where it was as a Settle ran out its bound.
	moves, spent uint64
	// readied is the channels the firmware was ever ready for, in the order of channelNames.
	readied [4]bool

	// request is the firmware's for the flash that was taken and is not carried out, and completion what it is yet to be told of
	// the last one. The emulator has one at a time.
	request    *access
	completion []byte
	// counted says that state is of the emulator that the link knows, on this connection or an earlier one.
	counted bool

	// Below is of the connection there is.
	connected  bool
	met        bool // the emulator said hello
	stated     bool // it said its state
	configured bool
	state      state
	shown      Computer
	phase      phase
	since      time.Time
	acked      bool
	out        []byte
}

// New is a host whose computer is off.
func New(cfg Config) *Host {
	if cfg.identity == nil {
		cfg.identity = randomIdentity
	}
	return &Host{cfg: cfg, nudge: make(chan struct{}, 1), link: link{id: cfg.identity()}, logged: map[string]bool{},
		changed: make(chan struct{}), moves: 1}
}

func randomIdentity() uint64 {
	var b [8]byte
	_, _ = rand.Read(b[:]) // it never fails
	return max(binary.LittleEndian.Uint64(b[:]), 1)
}

// Set tells what the computer is now. It never waits.
func (h *Host) Set(c Computer) {
	h.mu.Lock()
	h.want = c
	h.mu.Unlock()
	select {
	case h.nudge <- struct{}{}:
	default: // the word that waits says the same
	}
}

// Settle returns once the wires were told the computer as it was last set, and one that is on once the emulator has met that it
// is out of its reset. It returns at once where no emulator is connected, and after a bound whatever the wires show. One whose
// bound ran out, with no wire told meanwhile, is the last to wait until a wire is told or the connection is another.
func (h *Host) Settle(ctx context.Context) {
	var bound clock.Timer
	var began uint64
	for {
		h.mu.Lock()
		settled, changed := !h.connected || h.configured && h.phase == still && h.shown == h.want, h.changed
		moves, spent := h.moves, h.spent
		h.mu.Unlock()
		if settled || moves == spent {
			return
		}
		if bound == nil {
			bound, began = h.cfg.Clock.NewTimer(settleBound), moves
			defer bound.Stop()
		}
		select {
		case <-changed:
		case <-bound.C():
			h.mu.Lock()
			if h.moves == began {
				h.spent = began
			}
			h.mu.Unlock()
			return
		case <-ctx.Done():
			return
		}
	}
}

// Serve plays the host over conn until it ends. One connection is served at a time.
func (h *Host) Serve(conn net.Conn) {
	frames, failed := make(chan frame), make(chan error, 1)
	quit := make(chan struct{})
	var reader sync.WaitGroup
	reader.Go(func() {
		for {
			f, err := readFrame(conn)
			if err != nil {
				failed <- err
				return
			}
			select {
			case frames <- f:
			case <-quit:
				return
			}
		}
	})
	defer reader.Wait()
	defer conn.Close()
	defer close(quit)
	h.begin()
	defer h.end()
	var timer clock.Timer
	var fires <-chan time.Time
	var set time.Time // what the timer is set to, zero for none
	disarm := func() {
		if timer != nil {
			timer.Stop()
		}
		timer, fires, set = nil, nil, time.Time{}
	}
	defer func() { disarm() }()
	for {
		now := h.cfg.Clock.Now()
		out, due := h.step(now)
		if len(out) > 0 {
			if _, err := conn.Write(out); err != nil {
				return
			}
		}
		if h.access() {
			continue
		}
		if !due.Equal(set) {
			disarm()
			if !due.IsZero() {
				timer = h.cfg.Clock.NewTimer(due.Sub(now))
				fires, set = timer.C(), due
			}
		}
		var err error
		select {
		case f := <-frames:
			err = h.take(f)
		case err = <-failed:
		case <-h.nudge:
		case <-fires:
			disarm()
		}
		switch {
		case errors.Is(err, errVersion):
			h.log("the emulator speaks another version of the eSPI bus's protocol: nothing is on the firmware's eSPI bus")
		case errors.Is(err, errWrong):
			h.log("the emulator broke the protocol of the eSPI bus: it is connected to anew")
		}
		if err != nil {
			return
		}
	}
}

// begin is the start of a connection: this end's hello, and the bus out of its reset.
func (h *Host) begin() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.connected, h.met, h.stated, h.configured = true, false, false, false
	h.phase, h.acked, h.out = still, false, nil
	h.moves++
	h.say(h.link.hello().frame())
	h.say(frame{typeReset, []byte{1}})
}

func (h *Host) end() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.met && !h.stated {
		h.link.renew(h.cfg.identity()) // it did not take this end's counts, and would not the next time either
	}
	h.connected = false
	h.moves++
	h.tell()
}

// tell has those who wait for the wires look again.
func (h *Host) tell() {
	close(h.changed)
	h.changed = make(chan struct{})
}

func (h *Host) say(f frame) { h.out = f.append(h.out) }

func (h *Host) wire(groups ...byte) {
	h.moves++
	h.say(frame{typeWires, groups})
}

// log writes a line once.
func (h *Host) log(s string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.logOnce(s)
}

func (h *Host) logOnce(s string) {
	if !h.logged[s] {
		h.logged[s] = true
		h.cfg.Log(s)
	}
}

// take takes a message of the emulator's.
func (h *Host) take(f frame) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if (f.kind == typeHello) == h.met {
		return errWrong
	}
	switch f.kind {
	case typeHello:
		return h.meet(f.body)
	case typeState:
		h.restate(parseState(f.body))
	case typeWires:
		for i := 0; i < len(f.body); i += 2 {
			if g, d := f.body[i], f.body[i+1]; g == groupFirmware && d>>4&resetAcknowledged != 0 {
				h.acked = d&resetAcknowledged != 0
			}
		}
	case typeOOB:
		return h.asked(f.body)
	case typeFlash:
		return h.requested(f.body)
	case typeTaken:
		return h.link.gone(f.body)
	default:
		return errWrong
	}
	return nil
}

func (h *Host) meet(b []byte) error {
	them, err := parseHello(b)
	if err != nil {
		return err
	}
	fresh, err := h.link.meet(them)
	if err != nil {
		h.link.renew(h.cfg.identity())
		return err
	}
	if fresh {
		h.forget() // the firmware that asked is gone with its emulator
		h.counted = false
	}
	h.met = true
	return nil
}

// restate takes the emulator's state. A firmware that restarted, though no one was connected then, has forgotten what it asked
// and acknowledged: what the last connection left untaken is sent again only to the firmware that it was for. A controller that
// is in its reset, which this end had let go, has lost all that it was told, and is told it again once it is out.
func (h *Host) restate(s state) {
	another := h.counted && s.controllers != h.state.controllers
	if another {
		h.forget()
		h.acked = false
	}
	if !h.stated {
		for _, f := range h.link.untaken(another) {
			h.say(f)
		}
	}
	h.state, h.stated, h.counted = s, true, true
	if h.configured && !s.released {
		h.configured, h.phase, h.acked = false, still, false
		h.say(frame{typeReset, []byte{1}})
	}
	for i, r := range [...]uint32{s.peripheral, s.wires, s.oob, s.flash} {
		h.readied[i] = h.readied[i] || r&channelReady != 0
	}
}

// forget drops what the firmware asked and was not told.
func (h *Host) forget() { h.answers, h.request, h.completion = nil, nil, nil }

var channelNames = [...]string{"peripheral", "virtual wires", "OOB messages", "flash access"}

// Readied is the channels of the bus that the firmware was ready for at some time, by the names of the bus.
func (h *Host) Readied() (names []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i, was := range h.readied {
		if was {
			names = append(names, channelNames[i])
		}
	}
	return names
}

// asked takes an OOB message of the firmware's and queues the answer.
func (h *Host) asked(body []byte) error {
	packet := body[oobPrefix:]
	if int(packet[1]&0x0f)<<8|int(packet[2]) != len(packet)-packetHeader {
		return errWrong
	}
	k, err := h.link.take(oobChannel, body)
	if err != nil {
		return err
	}
	h.say(k)
	switch a, known := h.answer(packet); {
	case !known:
		h.logOnce("the firmware asked the chipset over eSPI for what it does not know: it gets no answer")
	case len(h.answers) == maxAnswers:
		h.logOnce("the firmware does not take the chipset's answers over eSPI: some of its requests get none")
	default:
		h.answers = append(h.answers, a)
	}
	return nil
}

// step does what can be done at now, and gives what is to be sent for it, and when it goes on though no word comes, the zero time
// for never.
func (h *Host) step(now time.Time) (out []byte, due time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.met && h.stated && h.state.released {
		if !h.configured {
			h.setUp(now)
		}
		for h.move(now) {
		}
		if h.state.oob&channelUp == channelUp && h.link.free(oobChannel) && len(h.answers) > 0 {
			h.say(h.link.send(oobChannel, h.answers[0]))
			h.answers = h.answers[1:]
		}
		if h.state.flash&channelUp == channelUp && h.link.free(flashChannel) && h.completion != nil {
			h.say(h.link.send(flashChannel, h.completion))
			h.completion = nil
		}
		switch {
		case h.phase == down && now.Sub(h.since) < resetHold:
			due = h.since.Add(resetHold)
		case h.phase != still:
			due = h.since.Add(stepBound)
		}
	}
	out, h.out = h.out, nil
	return out, due
}

// setUp enables the channels with the most that the controller can do, and tells every wire as the computer is. What passed
// while no one was connected is not told: the wires are levels.
func (h *Host) setUp(now time.Time) {
	h.configured = true
	h.say(configure(regWires, channelEnable|h.state.wires>>8&0x3f<<16))
	h.say(configure(regOOB, channelEnable|h.state.oob>>4&3<<8))
	if h.cfg.Flash != nil {
		h.say(flashConfig(h.state.flash))
	}
	h.shown = h.want
	switch h.want.Power {
	case Off:
		h.wire(groupReset, told(susStat|platformReset, 0), groupSleep, told(sleepS3|sleepS4|sleepS5, 0))
	case Starting:
		h.wire(groupReset, told(susStat|platformReset, 0), groupSleep, told(sleepS3|sleepS4|sleepS5, sleepS3|sleepS4|sleepS5))
	case On:
		h.wire(raised(Off, On)...)
	}
	h.wire(groupWarn, told(resetWarning, 0), groupSus, told(susWarn, susWarn))
	if h.want.Power == On {
		h.release(now)
	}
	if h.want.Power != On && h.state.peripheral&busMaster != 0 {
		h.phase, h.since = down, now
	}
	h.tell()
}

// told is a group's byte that tells the wires of mask to have levels.
func told(mask, levels byte) byte { return mask<<4 | levels }

// raised is the wires of the computer's power going up from one state to another, in a chipset's order.
func raised(from, to Power) (groups []byte) {
	if from == Off && to != Off {
		groups = append(groups, groupSleep, told(sleepS5, sleepS5), groupSleep, told(sleepS4, sleepS4),
			groupSleep, told(sleepS3, sleepS3))
	}
	if to == On {
		groups = append(groups, groupReset, told(susStat, susStat), groupReset, told(platformReset, platformReset))
	}
	return groups
}

// release is what the host does as it comes out of its reset, after its wires told that. Seen in the emulator's state, it says
// that the emulator met those too.
func (h *Host) release(now time.Time) {
	h.say(configure(regPeripheral, h.state.peripheral&^channelReady|channelEnable|busMaster))
	h.state.peripheral &^= busMaster // the answer to it is what says so, not a state of before
	h.phase, h.since = rising, now
}

// move takes one step of the wires toward what the computer is, and says whether there may be another.
func (h *Host) move(now time.Time) bool {
	late := now.Sub(h.since) >= stepBound
	switch h.phase {
	case rising:
		if h.state.peripheral&busMaster == 0 && !late {
			return false
		}
		h.phase = still
	case warned:
		if !h.acked && !late {
			return false
		}
		h.fall(now)
		return false
	case down:
		if h.state.peripheral&busMaster != 0 && !late || now.Sub(h.since) < resetHold {
			return false
		}
		h.phase = still
	case still:
		switch {
		case h.shown == h.want:
			return false
		case h.shown.Power == On:
			if h.state.wires&channelUp == channelUp {
				h.wire(groupWarn, told(resetWarning, resetWarning))
				h.phase, h.since = warned, now
				return true
			}
			h.fall(now)
			return false
		case h.shown.Power == Starting && (h.want.Power == Off || h.want.Cycles != h.shown.Cycles):
			// One in the hold of a reset has its bus up still.
			h.wire(groupReset, told(susStat, 0), groupSleep, told(sleepS3, 0), groupSleep, told(sleepS4, 0),
				groupSleep, told(sleepS5, 0))
			h.shown = Computer{Off, h.want.Resets, h.want.Cycles}
		default:
			from := h.shown.Power
			h.shown = h.want
			if groups := raised(from, h.want.Power); len(groups) > 0 {
				h.wire(groups...)
			}
			if h.want.Power == On {
				h.release(now)
			}
		}
	}
	if h.phase == still && h.shown == h.want {
		h.tell()
	}
	return true
}

// fall asserts the platform's reset, and takes the computer's power where it is off or was. The reset resets the warning.
func (h *Host) fall(now time.Time) {
	h.phase, h.since, h.acked = down, now, false
	if h.want.Power == On && h.want.Cycles == h.shown.Cycles {
		h.wire(groupReset, told(platformReset, 0))
		h.shown = Computer{Starting, h.want.Resets, h.want.Cycles}
		return
	}
	h.wire(groupReset, told(susStat, 0), groupReset, told(platformReset, 0),
		groupSleep, told(sleepS3, 0), groupSleep, told(sleepS4, 0), groupSleep, told(sleepS5, 0))
	h.shown = Computer{Off, h.want.Resets, h.want.Cycles}
}
