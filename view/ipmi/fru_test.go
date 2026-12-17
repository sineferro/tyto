// SPDX-License-Identifier: BSD-3-Clause

package ipmi_test

import (
	"bytes"
	"testing"

	"github.com/sineferro/tyto/testing/ipmiclient"
	view "github.com/sineferro/tyto/view/ipmi"
)

// The commands of the FRU inventory devices, which are of the storage function.
const (
	getInventory   = 0x10
	readInventory  = 0x11
	writeInventory = 0x12
)

func (d *desk) Device(id uint8) []byte { return d.devices[id] }

// counting is n bytes that tell their places.
func counting(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i * 7 >> 2)
	}
	return b
}

// inventoryRig is a rig of a device of 10 bytes, and of one of 300 whose id is the last there may be, and a session at the
// level of a user.
func inventoryRig(t testing.TB, cfg view.Config) (*rig, *ipmiclient.Client, *ipmiclient.Session) {
	t.Helper()
	d := deskOf()
	d.devices = map[uint8][]byte{0: counting(10), 254: counting(300)}
	r := tabled(t, d, cfg)
	c := r.console(1)
	return r, c, r.login(c, as("root"))
}

func TestInventoryCommands(t *testing.T) {
	t.Parallel()
	long := counting(300)
	counted := func(b []byte) []byte { return append([]byte{byte(len(b))}, b...) }
	for _, c := range []struct {
		name  string
		which uint8
		lun   uint8
		data  []byte
		code  uint8
		out   []byte
	}{
		{"the size of a device", getInventory, 0, []byte{0}, 0, []byte{10, 0, 0}},
		{"the size of a long one", getInventory, 0, []byte{254}, 0, []byte{0x2c, 1, 0}},
		{"the size of one there is not", getInventory, 0, []byte{1}, 0xcb, nil},
		{"the size of one of another unit", getInventory, 1, []byte{0}, 0xcb, nil},
		{"the size of the reserved id", getInventory, 0, []byte{0xff}, 0xcc, nil},
		{"a size, short", getInventory, 0, nil, 0xc7, nil},
		{"a size, long", getInventory, 0, []byte{0, 0}, 0xc7, nil},

		{"a part", readInventory, 0, []byte{0, 2, 0, 3}, 0, counted(counting(10)[2:5])},
		{"a part far in", readInventory, 0, []byte{254, 0x10, 1, 4}, 0, counted(long[0x110:0x114])},
		{"more than is left", readInventory, 0, []byte{0, 8, 0, 9}, 0, counted(counting(10)[8:])},
		{"the last byte", readInventory, 0, []byte{254, 0x2b, 1, 1}, 0, counted(long[299:])},
		{"past the end", readInventory, 0, []byte{254, 0x2c, 1, 1}, 0xc9, nil},
		{"as much as fits a message", readInventory, 0, []byte{254, 0, 0, 246}, 0, counted(long[:246])},
		{"more than fits one", readInventory, 0, []byte{254, 0, 0, 255}, 0, counted(long[:246])},
		{"nothing", readInventory, 0, []byte{0, 0, 0, 0}, 0xcc, nil},
		{"a part of one there is not", readInventory, 0, []byte{1, 0, 0, 1}, 0xcb, nil},
		{"a part of one of another unit", readInventory, 3, []byte{0, 0, 0, 1}, 0xcb, nil},
		{"a part of the reserved id", readInventory, 0, []byte{0xff, 0, 0, 1}, 0xcc, nil},
		{"a part, short", readInventory, 0, []byte{0, 0, 0}, 0xc7, nil},
		{"a part, long", readInventory, 0, []byte{0, 0, 0, 1, 0}, 0xc7, nil},

		{"a write", writeInventory, 0, []byte{0, 0, 0, 1}, 0xc1, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, console, s := inventoryRig(t, view.Config{})
			console.LUN = c.lun
			m, err := s.Command(r.ctx, storage, c.which, c.data...)
			if c.code != 0 {
				wantErr(t, "the answer", err, code(c.code))
			} else if err != nil {
				t.Errorf("it is refused: %v", err)
			}
			if !bytes.Equal(m.Data, c.out) {
				t.Errorf("answered % x, want % x", m.Data, c.out)
			}
		})
	}
}

// What is stated of how a device is read stands in place of the defaults.
func TestInventoryStated(t *testing.T) {
	t.Parallel()
	r, _, s := inventoryRig(t, view.Config{MostRead: 16, Codes: view.Codes{NoDevice: 0xe7, Field: 0xe1}})
	for count, want := range map[byte]int{15: 15, 16: 16, 17: 16, 255: 16} {
		m, err := s.Command(r.ctx, storage, readInventory, 254, 4, 0, count)
		if want := append([]byte{byte(want)}, counting(300)[4:4+want]...); err != nil || !bytes.Equal(m.Data, want) {
			t.Errorf("%d bytes: answered % x, %v, want % x", count, m.Data, err, want)
		}
	}
	for which, rest := range map[uint8][]byte{getInventory: nil, readInventory: {0, 0, 1}} {
		_, err := s.Command(r.ctx, storage, which, append([]byte{1}, rest...)...)
		wantErr(t, "a device there is not", err, code(0xe7))
		_, err = s.Command(r.ctx, storage, which, append([]byte{0xff}, rest...)...)
		wantErr(t, "the reserved id", err, code(0xe1))
	}
}

// The commands need the level of a user, and are served only where there is a table.
func TestInventoryLevels(t *testing.T) {
	t.Parallel()
	for which, data := range map[uint8][]byte{getInventory: {0}, readInventory: {0, 0, 0, 1}} {
		r, _, s := inventoryRig(t, view.Config{})
		_, err := s.Command(r.ctx, storage, which, data...)
		wantErr(t, "as a user", err, nil)
		low := as("root")
		low.Role = 0x11
		_, err = r.login(r.console(2), low).Command(r.ctx, storage, which, data...)
		wantErr(t, "at the callback level", err, code(0xd4))
		r = serving(t, view.Config{})
		_, err = r.login(r.console(1), as("root")).Command(r.ctx, storage, which, data...)
		wantErr(t, "without a table", err, code(0xc1))
	}
}
