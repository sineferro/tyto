// SPDX-License-Identifier: BSD-3-Clause

package ipmi

import (
	"encoding/binary"

	"github.com/sineferro/libhootl/ipmi"
)

// Inventory is the FRU inventory devices, as their commands read them.
type Inventory interface {
	// Device is the contents of a device, as they are now, or nil for one that is not there. They are not to be changed.
	Device(id uint8) []byte
}

// defaultMostRead is the most bytes of a device that fit an answer beside their count.
const defaultMostRead = maxData - 1

var inventoryCommands = map[ipmi.Command]entry{
	{NetFn: netFnStorage, Number: 0x10}: {ipmi.PrivilegeUser, (*call).inventoryInfo},
	{NetFn: netFnStorage, Number: 0x11}: {ipmi.PrivilegeUser, (*call).readInventory},
}

// inventory is the contents of the device that a request of so many bytes names first, or the code that refuses it.
func (c *call) inventory(s *session, data []byte, size int) (device []byte, code uint8) {
	const reserved = 0xff
	codes := &c.e.cfg.codes
	switch {
	case len(data) != size:
		return nil, codes.Length
	case data[0] == reserved:
		return nil, codes.Field
	case c.lun != 0: // the devices of the other units are other ones, of which there are none
		return nil, codes.NoDevice
	}
	code = c.ask(s, func(t Table) error { device = t.Device(data[0]); return nil })
	if code == 0 && device == nil {
		code = codes.NoDevice
	}
	return device, code
}

// inventoryInfo is Get FRU Inventory Area Info, of a device that is read by bytes.
func (c *call) inventoryInfo(s *session, data []byte) (uint8, []byte) {
	device, code := c.inventory(s, data, 1)
	if code != 0 {
		return code, nil
	}
	const byBytes = 0
	return 0, append(binary.LittleEndian.AppendUint16(nil, uint16(len(device)&0xffff)), byBytes)
}

// readInventory is Read FRU Data.
func (c *call) readInventory(s *session, data []byte) (uint8, []byte) {
	device, code := c.inventory(s, data, 4)
	if code != 0 {
		return code, nil
	}
	offset, count := int(binary.LittleEndian.Uint16(data[1:])), int(data[3])
	switch {
	case count == 0:
		return c.e.cfg.codes.Field, nil
	case offset >= len(device):
		return pastTheEnd, nil
	}
	b := device[offset:]
	b = b[:min(count, c.e.cfg.mostRead, len(b))]
	return 0, append([]byte{byte(len(b) & 0xff)}, b...)
}
