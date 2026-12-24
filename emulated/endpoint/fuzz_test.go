// SPDX-License-Identifier: BSD-3-Clause

package endpoint

import (
	"slices"
	"testing"
	"time"

	"github.com/sineferro/tyto/emulated/mctp"
	"github.com/sineferro/tyto/emulated/pldm"
)

// FuzzEndpoint drives the device with a run of steps, each two bytes of kind and size and that many of data: a raw frame, a
// message of the agent's cut into good frames, time passing, the machine changing, and an answer to the device's last
// request.
func FuzzEndpoint(f *testing.F) {
	step := func(kind byte, b []byte) []byte { return append([]byte{kind, byte(len(b))}, b...) }
	join := func(s ...[]byte) []byte {
		var out []byte
		for _, x := range s {
			out = append(out, x...)
		}
		return out
	}
	msg := func(cmd uint8, data []byte) []byte { return step(1, request(cmd&0x1f, pldm.TypeUpdate, cmd, data)) }
	f.Add(step(0, getEID(f)))
	for _, row := range spoiled {
		f.Add(step(0, spoil(getEID(f), row.at, row.x, row.fix)))
	}
	var asks [][]byte
	for i, a := range baseAsks {
		asks = append(asks, step(1, request(uint8(i)&0x1f, a.typ, a.cmd, a.data))) //nolint:gosec // a short table
	}
	f.Add(join(asks...))
	// The update tests walk the states through the rig, which no table holds: one journey through them all.
	f.Add(join(msg(pldm.CmdRequestUpdate, requestUpdate(64, 1, "s")),
		msg(pldm.CmdPassComponentTable, passTable(5, pldm.ClassFirmware, 1)),
		msg(pldm.CmdUpdateComponent, updateComponent(1, 40, str("2.0"))), step(4, append([]byte{0}, make([]byte, 40)...)),
		step(4, []byte{0}), step(4, []byte{0}), step(3, []byte{2}), step(4, []byte{0}), msg(pldm.CmdActivateFirmware, []byte{0}),
		msg(pldm.CmdGetFirmwareParameters, nil), step(2, []byte{255})))
	f.Fuzz(func(t *testing.T, script []byte) {
		u := newUpdater(t)
		var last *sent
		check := func() {
			t.Helper()
			out := u.got()
			if len(out) > 2 {
				t.Fatalf("%d messages for one step", len(out))
			}
			for _, m := range out {
				if len(m.Body) >= mctp.MaxMessage {
					t.Fatalf("a message of %d bytes", len(m.Body))
				}
			}
			// A control request that a raw frame carries has a control answer, which is no PLDM message.
			r := u.sort(slices.DeleteFunc(out, func(m mctp.Message) bool { return m.Type == mctp.TypeControl }))
			if len(r.then) > 1 {
				t.Fatalf("%d requests at once", len(r.then))
			}
			if len(r.then) == 1 {
				last = &r.then[0]
			}
			if u.e.state > 6 || len(u.e.queue) > 8 || u.e.offset > u.e.size || u.e.size > maxImage {
				t.Fatalf("state %d, queue %d, offset %d of %d", u.e.state, len(u.e.queue), u.e.offset, u.e.size)
			}
			if len(u.part.flashed) > 0 && !(&pldm.String{Bytes: []byte(u.part.flashed[0])}).IsVersion() {
				t.Fatal("a flash of what is no version")
			}
		}
		for i := 0; i < 64 && len(script) >= 2; i++ {
			kind, n := script[0]%5, int(script[1])
			n = min(n, len(script)-2)
			data := script[2 : 2+n]
			script = script[2+n:]
			switch kind {
			case 0:
				u.write(data)
				u.pump()
			case 1:
				for _, b := range frames(t, u.msg(mctp.TypePLDM, data)) {
					u.write(b)
					u.pump()
				}
			case 2:
				for _, b := range data {
					u.now = u.now.Add(time.Duration(b) * 500 * time.Millisecond)
				}
				u.e.expire(u.now)
			case 3:
				if len(data) > 0 {
					x := data[0]
					u.part.state = State{Active: "1.0", Applying: x&1 != 0, FellBack: x&4 != 0, Gone: x&8 != 0}
					if x&2 != 0 {
						u.part.state.Pending = "2.0"
					}
				}
				u.e.Changed()
				u.e.changed(u.now)
			case 4:
				if last == nil || len(data) == 0 {
					continue
				}
				s, payload := *last, data[1:]
				if s.h.Command == pldm.CmdRequestFirmwareData && data[0] == 0 {
					_, want := span(s)
					payload = make([]byte, want)
				}
				body := append(pldm.Header{Instance: s.h.Instance, Type: s.h.Type, Command: s.h.Command}.Append(nil), data[0])
				m := u.msg(mctp.TypePLDM, append(body, payload...))
				m.TagOwner, m.Tag = false, s.tag
				for _, b := range frames(t, m) {
					u.write(b)
					u.pump()
				}
			}
			check()
		}
	})
}
