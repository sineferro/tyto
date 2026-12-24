// SPDX-License-Identifier: BSD-3-Clause

package endpoint

import (
	"bytes"
	"encoding/binary"
	"testing"
	"time"

	"github.com/sineferro/tyto/emulated/mctp"
	"github.com/sineferro/tyto/emulated/pldm"
)

const (
	devAddr = 0x1d
	bmcAddr = 0x10
	bmcEID  = 8
	devEID  = 9
)

var uuidBytes = [16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}

// fakePart is the machine's side of the device.
type fakePart struct {
	state   State
	refuse  bool // Allowed
	noFlash bool
	flashed []string
	onFlash func(p *fakePart, version string)
	before  func() // runs as a flash begins, as a loss of power that comes first does
}

func (p *fakePart) State() State        { return p.state }
func (p *fakePart) Allowed(string) bool { return !p.refuse }
func (p *fakePart) Flash(v string, wanted func() bool) bool {
	if p.before != nil {
		p.before()
	}
	if p.noFlash || !wanted() {
		return false
	}
	p.flashed = append(p.flashed, v)
	if p.onFlash != nil {
		p.onFlash(p, v)
	}
	return true
}

// landsAtOnce is a part whose images wait for a reset as soon as they are written.
func landsAtOnce(p *fakePart, v string) { p.state.Pending = v }

// updater is the BMC's end of the bus: it writes frames to the device and reads what the device writes back.
type updater struct {
	t    *testing.T
	e    *Endpoint
	part *fakePart
	now  time.Time
	inst uint8
	logs []string
	re   mctp.Reassembler
}

func newUpdater(t *testing.T) *updater {
	t.Helper()
	u := &updater{t: t, now: time.Unix(1000, 0),
		part: &fakePart{state: State{Active: "1.0", Methods: 1 << 2}, onFlash: landsAtOnce}}
	u.e = New(Config{Address: devAddr, Controller: bmcAddr, IANA: 32473, UUID: uuidBytes, Component: 1,
		Log: func(s string) { u.logs = append(u.logs, s) }})
	u.e.Bind(u.part)
	return u
}

func frames(t testing.TB, m mctp.Message) [][]byte {
	t.Helper()
	ps, err := m.Packets()
	if err != nil {
		t.Fatal(err)
	}
	var out [][]byte
	for _, p := range ps {
		b, err := mctp.Frame{Dest: devAddr, Src: bmcAddr, Packet: p}.Append(nil)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, b)
	}
	return out
}

// write is one block write on the bus as the target meets it, and whether every byte was taken.
func (u *updater) write(b []byte) bool {
	ok := u.e.Start(false)
	for i := 0; ok && i < len(b); i++ {
		ok = u.e.Write(b[i])
	}
	u.e.Stop()
	return ok
}

// pump has the device work through what the target took.
func (u *updater) pump() {
	for {
		select {
		case f := <-u.e.queue:
			u.e.receive(f, u.now)
		default:
			return
		}
	}
}

func (u *updater) deliver(m mctp.Message) {
	u.t.Helper()
	for _, f := range frames(u.t, m) {
		if !u.write(f) {
			u.t.Fatal("the target refused a frame")
		}
		u.pump()
	}
}

// deliverQueued writes the message to the target and leaves it for Run.
func (u *updater) deliverQueued(m mctp.Message) {
	u.t.Helper()
	for _, f := range frames(u.t, m) {
		if !u.write(f) {
			u.t.Fatal("the target refused a frame")
		}
	}
}

// got is the messages the device has written since it was last asked.
func (u *updater) got() []mctp.Message {
	u.t.Helper()
	var out []mctp.Message
	for _, b := range u.e.take() {
		f, err := mctp.DecodeFrame(bmcAddr, b)
		if err != nil || f.Src != devAddr {
			u.t.Fatalf("the device wrote a frame that is none: %v from %#x", err, f.Src)
		}
		m, done, err := u.re.Add(f, u.now)
		if err != nil {
			u.t.Fatal(err)
		}
		if done {
			out = append(out, m)
		}
	}
	return out
}

func (u *updater) msg(typ uint8, body []byte) mctp.Message {
	return mctp.Message{Src: bmcAddr, SrcEID: bmcEID, DestEID: u.e.eid, TagOwner: true, Tag: 3, Type: typ, Body: body}
}

// control sends a control request and gives the answer from its completion code on, nil where none came.
func (u *updater) control(cmd uint8, data ...byte) []byte {
	u.t.Helper()
	u.inst++
	u.deliver(u.msg(mctp.TypeControl, append([]byte{0x80 | u.inst&0x1f, cmd}, data...)))
	out := u.got()
	if len(out) == 0 {
		return nil
	}
	m := out[0]
	if len(out) != 1 || m.TagOwner || m.Tag != 3 || m.DestEID != bmcEID || m.Body[0] != u.inst&0x1f || m.Body[1] != cmd {
		u.t.Fatalf("the answers %+v are not one answer to the request", out)
	}
	return m.Body[2:]
}

func request(inst, typ, cmd uint8, data []byte) []byte {
	return append(pldm.Header{Instance: inst, Request: true, Type: typ, Command: cmd}.Append(nil), data...)
}

// reply is a PLDM answer of the device: its completion code and data, and the requests it sent beside it.
type reply struct {
	code   uint8
	data   []byte
	raw    []byte
	then   []sent
	absent bool
}

// sent is a request of the device's own.
type sent struct {
	h    pldm.Header
	tag  uint8
	data []byte
}

func (u *updater) sort(msgs []mctp.Message) (r reply) {
	u.t.Helper()
	r.absent = true
	for _, m := range msgs {
		h, data, err := pldm.Decode(m.Body)
		switch {
		case err != nil:
			u.t.Fatal(err)
		case h.Request:
			if !m.TagOwner || m.DestEID != bmcEID {
				u.t.Fatalf("the device's request is not addressed: %+v", m)
			}
			r.then = append(r.then, sent{h, m.Tag, data})
		default:
			r.absent, r.code, r.data, r.raw = false, data[0], data[1:], m.Body
		}
	}
	return r
}

// ask sends the request of the type and command, with the next instance.
func (u *updater) ask(typ, cmd uint8, data []byte) reply {
	u.t.Helper()
	u.inst++
	u.deliver(u.msg(mctp.TypePLDM, request(u.inst&0x1f, typ, cmd, data)))
	return u.sort(u.got())
}

func (u *updater) update(cmd uint8, data []byte) reply { return u.ask(pldm.TypeUpdate, cmd, data) }

// respond answers a request of the device's.
func (u *updater) respond(s sent, code uint8, data []byte) reply {
	u.t.Helper()
	body := append(pldm.Header{Instance: s.h.Instance, Type: s.h.Type, Command: s.h.Command}.Append(nil), code)
	m := u.msg(mctp.TypePLDM, append(body, data...))
	m.TagOwner, m.Tag = false, s.tag
	u.deliver(m)
	return u.sort(u.got())
}

// pass is after time: what the device does of its own.
func (u *updater) pass(d time.Duration) reply {
	u.t.Helper()
	u.now = u.now.Add(d)
	u.e.expire(u.now)
	return u.sort(u.got())
}

// state is the current and previous state and the reason that GetStatus tells.
func (u *updater) status() (cur, prev, reason uint8) {
	u.t.Helper()
	r := u.update(pldm.CmdGetStatus, nil)
	if r.code != pldm.Success || len(r.data) != 10 {
		u.t.Fatalf("GetStatus = %#x %x", r.code, r.data)
	}
	return r.data[0], r.data[1], r.data[5]
}

func str(s string) []byte { return append([]byte{pldm.StringASCII, byte(len(s))}, s...) }

func requestUpdate(transfer uint32, components uint16, version string) []byte {
	b := binary.LittleEndian.AppendUint32(nil, transfer)
	b = binary.LittleEndian.AppendUint16(b, components)
	b = append(b, 1, 0, 0)
	return append(b, str(version)...)
}

func passTable(flag uint8, class, id uint16) []byte {
	b := []byte{flag}
	b = binary.LittleEndian.AppendUint16(b, class)
	b = binary.LittleEndian.AppendUint16(b, id)
	b = append(b, 0, 0, 0, 0, 0)
	return append(b, str("2.0")...)
}

func updateComponent(id uint16, size uint32, version []byte) []byte {
	b := binary.LittleEndian.AppendUint16(nil, pldm.ClassFirmware)
	b = binary.LittleEndian.AppendUint16(b, id)
	b = append(b, 0, 0, 0, 0, 0)
	b = binary.LittleEndian.AppendUint32(b, size)
	b = binary.LittleEndian.AppendUint32(b, 0)
	return append(b, version...)
}

// image is n bytes that differ from place to place.
func image(n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = byte(i*7 + i>>8)
	}
	return out
}

// to brings the device to the state, with an image of size bytes, and gives its first request for data.
func (u *updater) to(state uint8, size int) sent {
	u.t.Helper()
	ok := func(r reply) reply {
		u.t.Helper()
		if r.absent || r.code != pldm.Success {
			u.t.Fatalf("on the way to state %d: %+v", state, r)
		}
		return r
	}
	var first sent
	if state >= 1 {
		ok(u.update(pldm.CmdRequestUpdate, requestUpdate(4096, 1, "set")))
	}
	if state >= 2 {
		ok(u.update(pldm.CmdPassComponentTable, passTable(5, pldm.ClassFirmware, 1)))
	}
	if state >= 3 {
		r := ok(u.update(pldm.CmdUpdateComponent, updateComponent(1, uint32(size), str("2.0"))))
		if len(r.then) != 1 || r.then[0].h.Command != pldm.CmdRequestFirmwareData {
			u.t.Fatalf("no request for data: %+v", r)
		}
		first = r.then[0]
	}
	if state >= 4 {
		r := u.download(first, image(size))
		first = u.one(u.respond(r, pldm.Success, nil), pldm.CmdVerifyComplete)
	}
	if state >= 5 {
		u.part.onFlash = func(p *fakePart, _ string) { p.state.Applying = true }
		u.respond(first, pldm.Success, nil)
	}
	return first
}

// one is the only request of r, which is of cmd.
func (u *updater) one(r reply, cmd uint8) sent {
	u.t.Helper()
	if len(r.then) != 1 || r.then[0].h.Command != cmd || r.then[0].h.Type != pldm.TypeUpdate {
		u.t.Fatalf("want one request of command %#x, got %+v", cmd, r.then)
	}
	return r.then[0]
}

func span(s sent) (offset, length int) {
	return int(binary.LittleEndian.Uint32(s.data)), int(binary.LittleEndian.Uint32(s.data[4:]))
}

// chunk is what the agent gives for the request: the bytes of img there, zeros past its end.
func chunk(s sent, img []byte) []byte {
	at, n := span(s)
	out := make([]byte, n)
	copy(out, img[min(at, len(img)):])
	return out
}

// download answers every request for data and gives the request that ends it.
func (u *updater) download(first sent, img []byte) sent {
	u.t.Helper()
	s := first
	for s.h.Command == pldm.CmdRequestFirmwareData {
		r := u.respond(s, pldm.Success, chunk(s, img))
		if len(r.then) != 1 {
			u.t.Fatalf("after a chunk: %+v", r)
		}
		s = r.then[0]
	}
	if s.h.Command != pldm.CmdTransferComplete || !bytes.Equal(s.data, []byte{0}) {
		u.t.Fatalf("the download ends with %#x %x", s.h.Command, s.data)
	}
	return s
}
