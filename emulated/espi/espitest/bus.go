// SPDX-License-Identifier: BSD-3-Clause

// Package espitest plays the emulator's end of an eSPI bus and a firmware behind it, for tests of what plays the host's end.
package espitest

import (
	"encoding/binary"
	"fmt"
	"io"
	"maps"
	"net"
	"slices"
	"sync"
	"testing"
	"time"
)

// failsafe ends a test whose event never comes.
const failsafe = 30 * time.Second

const (
	enable, ready, busMaster = 1 << 0, 1 << 1, 1 << 2
	platformReset            = 1 << 1
	oob, flash               = 0, 1
	ofBMC                    = 1 << 11 // whose flash it is
)

// Bus is an emulated controller with an eSPI bus, whose firmware is ready for every channel the host enables. Its state lasts
// over connections, as an emulator's does.
type Bus struct {
	mu       sync.Mutex
	conn     net.Conn
	id, peer uint64
	released bool
	regs     map[uint16]uint32
	resets   uint32
	wires    map[byte]byte // the host's, by group
	edges    []string
	sent     [2]uint32 // of the OOB channel and the flash channel, as are the next two
	taken    [2]uint32
	waiting  [2]bool
	answers  [][]byte
	asked    []byte // the firmware's request for the flash that is not complete, nil for none
	number   uint32 // of the message it went in
	done     [][]byte
	more     chan struct{}
	deaf     bool // the firmware acknowledges no warning
	unready  bool
	hellos   int
	told     int  // the messages of wires that the host sent
	mute     bool // the emulator says nothing
}

// NewBus is a controller at its start, its emulator known as id.
func NewBus(id uint64) *Bus {
	return &Bus{id: id, regs: map[uint16]uint32{0x08: 0x030c000f, 0x10: 0x1131, 0x20: 0x3f00, 0x30: 0x130, 0x40: 0x31164,
		0x44: 0x4407}, resets: 1, wires: map[byte]byte{}, more: make(chan struct{})}
}

// Deaf has the firmware acknowledge no warning from now.
func (b *Bus) Deaf() { b.mu.Lock(); b.deaf = true; b.mu.Unlock() }

// Mute has the emulator take what the host sends and say nothing, its hello neither, from now.
func (b *Bus) Mute() { b.mu.Lock(); b.mute = true; b.mu.Unlock() }

// Unready has the firmware ready for no channel until Ready or Restart.
func (b *Bus) Unready() { b.mu.Lock(); b.unready = true; b.mu.Unlock() }

func (b *Bus) changed() {
	close(b.more)
	b.more = make(chan struct{})
}

// send writes a message; the lock is held.
func (b *Bus) send(kind byte, body []byte) {
	if b.conn != nil && !b.mute {
		_, _ = b.conn.Write(append([]byte{kind, 0, byte(len(body)), byte(len(body) >> 8)}, body...)) //nolint:gosec // short
	}
}

func (b *Bus) tellState() {
	var out []byte
	level := uint32(0)
	if b.released {
		level = 1
	}
	out = binary.LittleEndian.AppendUint32(out, level)
	for _, r := range []uint16{0x08, 0x10, 0x20, 0x30, 0x40, 0x44} {
		v := b.regs[r]
		if r != 0x08 && r != 0x44 && v&enable != 0 && b.released && !b.unready {
			v |= ready
		}
		out = binary.LittleEndian.AppendUint32(out, v)
	}
	b.send('S', binary.LittleEndian.AppendUint32(out, b.resets))
}

// Serve is a connection of the host's, until it ends. What the host writes that the protocol does not allow fails t.
func (b *Bus) Serve(t testing.TB, conn net.Conn) {
	b.mu.Lock()
	b.conn = conn
	hello := binary.LittleEndian.AppendUint32(nil, 1)
	hello = binary.LittleEndian.AppendUint64(hello, b.id)
	hello = binary.LittleEndian.AppendUint64(hello, b.peer)
	hello = binary.LittleEndian.AppendUint32(hello, b.taken[oob])
	b.send('H', binary.LittleEndian.AppendUint32(hello, b.taken[flash]))
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		if b.conn == conn { // the host may be on another by now
			b.conn = nil
		}
		b.changed()
		b.mu.Unlock()
		conn.Close()
	}()
	for {
		var h [4]byte
		if _, err := io.ReadFull(conn, h[:]); err != nil {
			return
		}
		body := make([]byte, binary.LittleEndian.Uint16(h[2:]))
		if _, err := io.ReadFull(conn, body); err != nil {
			return
		}
		b.mu.Lock()
		ok := b.met(h[0], body)
		b.changed()
		b.mu.Unlock()
		if !ok {
			t.Errorf("the host sent %c % x, which the protocol does not allow", h[0], body)
			return
		}
	}
}

// Listen plays b to each connection at the socket at path, as an emulator listens there, until t ends.
func (b *Bus) Listen(t testing.TB, path string) {
	t.Helper()
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	var gs sync.WaitGroup
	gs.Go(func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			b.Serve(t, conn)
		}
	})
	t.Cleanup(func() { ln.Close(); b.Cut(); gs.Wait() })
}

// met takes a message, and says whether the protocol allows it.
func (b *Bus) met(kind byte, body []byte) bool {
	switch kind {
	case 'H':
		b.hellos++
		peer := binary.LittleEndian.Uint64(body[4:])
		known := peer == b.peer && binary.LittleEndian.Uint64(body[12:]) == b.id
		b.peer = peer
		again := b.asked != nil && !known
		for c := range b.sent {
			if !known {
				b.sent[c], b.taken[c] = 0, 0
			} else if b.waiting[c] && binary.LittleEndian.Uint32(body[20+4*c:]) == b.sent[c]-1 {
				b.sent[c]--
				again = again || c == flash && b.asked != nil
			}
		}
		b.waiting = [2]bool{}
		b.tellState()
		if again {
			b.ask()
		}
	case 'R':
		b.released = body[0] == 1
		b.tellState()
	case 'C':
		r, v := binary.LittleEndian.Uint16(body), binary.LittleEndian.Uint32(body[2:])
		masks := map[uint16]uint32{0x10: 0x7705, 0x20: 0x3f0001, 0x30: 0x701, 0x40: 0x7f1d}
		b.regs[r] = b.regs[r]&^masks[r] | v&masks[r]
		b.tellState()
	case 'V':
		b.told++
		for i := 0; i < len(body); i += 2 {
			b.wire(body[i], body[i+1])
		}
	case 'O':
		if binary.LittleEndian.Uint32(body) != b.taken[oob]+1 {
			return false
		}
		b.taken[oob]++
		b.answers = append(b.answers, body[4:])
		b.send('K', append([]byte{2, 0}, body[:4]...))
	case 'F':
		if binary.LittleEndian.Uint32(body) != b.taken[flash]+1 || b.regs[0x40]&(enable|ofBMC) != enable {
			return false
		}
		b.taken[flash]++
		late := byte(1)
		if b.asked != nil && binary.LittleEndian.Uint32(body[4:]) == b.number {
			b.asked, late = nil, 0
			b.done = append(b.done, body[8:])
		}
		b.send('K', append([]byte{3, late}, body[:4]...))
	case 'K':
		c := int(body[0]) - 2
		if c != oob && c != flash || !b.waiting[c] || binary.LittleEndian.Uint32(body[2:]) != b.sent[c] {
			return false
		}
		b.waiting[c] = false
	default:
		return false
	}
	return true
}

// names are the host's wires as Edges tells them.
var names = map[byte][]string{2: {"S3", "S4", "S5"}, 3: {"SUS_STAT", "PLTRST", "OOB_RST_WARN"},
	7: {"HOST_RST_WARN", "SMIOUT", "NMIOUT"}, 0x41: {"SUS_WARN"}}

func (b *Bus) wire(group, data byte) {
	if group == 7 && b.wires[3]&platformReset == 0 {
		return
	}
	was := b.wires[group]
	now := was&^(data>>4) | data&(data>>4)
	b.wires[group] = now
	for i, name := range names[group] {
		if bit := byte(1) << i; (was^now)&bit != 0 {
			b.edges = append(b.edges, fmt.Sprintf("%s=%d", name, now>>i&1))
		}
	}
	switch {
	case group == 7 && (was^now)&1 != 0 && !b.deaf:
		b.send('V', []byte{6, 0x80 | now&1<<3})
	case group == 3 && was&^now&platformReset != 0:
		b.wires[7] = 0
		b.regs[0x10] = 0x1131
		b.tellState()
	}
}

// Cut ends the connection, as an emulator does.
func (b *Bus) Cut() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.conn != nil {
		b.conn.Close()
	}
}

// Restart is a restart of the firmware, which is ready again after it. The host's wires stay.
func (b *Bus) Restart() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.resets++
	b.unready = false
	b.asked = nil
	b.tellState()
	b.changed()
}

// Ready has the firmware ready for every channel the host enables.
func (b *Bus) Ready() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.unready = false
	b.tellState()
}

// Waiting says whether the host has yet to take the firmware's last OOB packet.
func (b *Bus) Waiting() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.waiting[oob]
}

// Send has the firmware send an OOB packet, from its cycle type on, once the host has taken the one before.
func (b *Bus) Send(t testing.TB, packet []byte) {
	t.Helper()
	b.Await(t, "the packet before taken", func() bool { return !b.Waiting() })
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sent[oob]++
	b.waiting[oob] = true
	b.send('O', append(binary.LittleEndian.AppendUint32(nil, b.sent[oob]), packet...))
}

// ask sends the firmware's request for the flash; the lock is held.
func (b *Bus) ask() {
	b.sent[flash]++
	b.waiting[flash] = true
	b.number = b.sent[flash]
	b.send('F', append(binary.LittleEndian.AppendUint32(nil, b.number), append(make([]byte, 4), b.asked...)...))
}

// Ask has the firmware ask for the host's flash by a packet, from its cycle type on, which the host completes. One is asked at a
// time, and one that was not completed goes to the next host too.
func (b *Bus) Ask(packet []byte) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.asked = packet
	b.ask()
}

// Asking says whether the firmware's last request for the flash is yet to be completed.
func (b *Bus) Asking() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.asked != nil
}

// Done is every packet that completed a request for the flash, from its cycle type on.
func (b *Bus) Done() [][]byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.done)
}

// Access asks for the flash and gives the packet that completes it.
func (b *Bus) Access(t testing.TB, packet []byte) []byte {
	t.Helper()
	n := len(b.Done())
	b.Ask(packet)
	b.Await(t, "a completion", func() bool { return len(b.Done()) > n })
	return b.Done()[n]
}

// Raw writes a message as it is.
func (b *Bus) Raw(kind byte, body []byte) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.send(kind, body)
}

// Await returns once done holds of the bus, which it looks at again as anything on it changes.
func (b *Bus) Await(t testing.TB, what string, done func() bool) {
	t.Helper()
	failed := time.After(failsafe)
	for {
		b.mu.Lock()
		more := b.more
		b.mu.Unlock()
		if done() {
			return
		}
		select {
		case <-more:
		case <-failed:
			t.Fatalf("the bus never showed %s: it had %v", what, b.Edges())
		}
	}
}

// Edges is every change of a wire of the host's so far, as NAME=level.
func (b *Bus) Edges() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.edges)
}

// Clear forgets the edges so far.
func (b *Bus) Clear() { b.mu.Lock(); b.edges = nil; b.mu.Unlock() }

// Wires is the levels of the host's wires, by group.
func (b *Bus) Wires() map[byte]byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return maps.Clone(b.wires)
}

// Answers is every OOB packet the host sent, from its cycle type on.
func (b *Bus) Answers() [][]byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.answers)
}

// Register is a configuration register as it is.
func (b *Bus) Register(r uint16) uint32 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.regs[r]
}

// Hellos is how many connections the host has begun.
func (b *Bus) Hellos() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.hellos
}

// Told is how many messages of its wires the host has sent.
func (b *Bus) Told() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.told
}

// Up says whether the computer's power is up and it is out of its reset.
func (b *Bus) Up() bool {
	w := b.Wires()
	return w[2] == 7 && w[3]&3 == 3
}
