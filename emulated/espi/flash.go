// SPDX-License-Identifier: BSD-3-Clause

package espi

import (
	"encoding/binary"
	"io"
)

// Flash is the chipset's own flash: Size bytes that Chip holds. Another may read what Chip holds at any time, as the host does.
type Flash struct {
	Chip interface {
		io.ReaderAt
		io.WriterAt
	}
	Size int64
}

// The cycles of the flash channel: what the firmware asks, and what completes it. A failure is told by the one code that
// drivers know.
const (
	cycleRead   = 0x00
	cycleWrite  = 0x01
	cycleErase  = 0x02
	cycleDone   = 0x06
	cycleData   = 0x0f
	cycleFailed = 0x0c
)

const (
	flashPrefix = 8 // the message's number, and that of the request it completes
	addressSize = 4
	maxAccess   = 4096
)

// The fields of the flash channel's register that the host sets beside the enable.
const (
	flashPayload uint32 = 7 << 8
	flashOfBMC   uint32 = 1 << 11 // the flash is the controller's and not the chipset's
	flashRead    uint32 = 7 << 12
	flashErase   uint32 = 7 << 2
	eraseSizes   uint32 = 3 << 2 // blocks of 4 KiB and of 64 KiB
)

// flashConfig enables the channel for the chipset's flash, with the most that the controller, whose register was, can do: the
// bus has payloads of up to 256 bytes, which is 3.
func flashConfig(was uint32) frame {
	kept := was &^ (channelReady | flashPayload | flashOfBMC | flashRead | flashErase)
	return configure(regFlash, kept|channelEnable|min(was>>5&7, 3)<<8|flashRead|eraseSizes)
}

// eraseBlocks is the size of an erase by the code that is its length.
var eraseBlocks = map[int]int64{1: 4 << 10, 2: 64 << 10, 4: 128 << 10, 5: 256 << 10}

// access is a request of the firmware's: its message's number, its cycle, its tag as it stands in the packet, and the bytes it
// is of, with the data of a write.
type access struct {
	number []byte
	cycle  byte
	tag    byte
	at, n  int64
	data   []byte
}

// parseAccess is the request in a message's body, false for one that the bus does not allow. An erase is of the whole block that
// its address is in, as a chip ignores the bits below, and of no bytes where no erase has its code.
func parseAccess(body []byte) (access, bool) {
	packet := body[flashPrefix:]
	if len(packet) < packetHeader+addressSize {
		return access{}, false
	}
	length := int(packet[1]&0x0f)<<8 | int(packet[2])
	a := access{number: body[:4], cycle: packet[0], tag: packet[1] & 0xf0, data: packet[packetHeader+addressSize:],
		at: int64(binary.BigEndian.Uint32(packet[packetHeader:])), n: int64(length)}
	if length == 0 {
		a.n = maxAccess
	}
	switch a.cycle {
	case cycleRead:
		return a, len(a.data) == 0
	case cycleWrite:
		return a, int64(len(a.data)) == a.n
	case cycleErase:
		a.n = eraseBlocks[length]
		a.at -= a.at % max(a.n, 1)
		return a, len(a.data) == 0
	}
	return access{}, false
}

// complete is the message, its number yet to be set, that completes a with what the chipset says of it.
func (a access) complete(cycle byte, data []byte) []byte {
	body := append(make([]byte, 4, flashPrefix+packetHeader+len(data)), a.number...)
	body = append(body, cycle, a.tag|byte(len(data)>>8&0x0f), byte(len(data))) //nolint:gosec // the length's 12 bits
	return append(body, data...)
}

// do carries a out, and gives the message that completes it, with the error of a chip that failed. A write clears bits and sets
// none, and an erase sets all, as on such a chip, so that doing either twice is as doing it once.
func (f *Flash) do(a access) ([]byte, error) {
	if a.n == 0 || a.at+a.n > f.Size {
		return a.complete(cycleFailed, nil), nil
	}
	buf := make([]byte, min(a.n, maxAccess))
	var err error
	switch a.cycle {
	case cycleErase:
		for i := range buf {
			buf[i] = 0xff
		}
		for done := int64(0); done < a.n && err == nil; done += maxAccess {
			_, err = f.Chip.WriteAt(buf, a.at+done)
		}
	default:
		_, err = f.Chip.ReadAt(buf, a.at)
		if err != nil {
			break
		}
		if a.cycle == cycleRead {
			return a.complete(cycleData, buf), nil
		}
		for i := range buf {
			buf[i] &= a.data[i]
		}
		_, err = f.Chip.WriteAt(buf, a.at)
	}
	if err != nil {
		return a.complete(cycleFailed, nil), err
	}
	return a.complete(cycleDone, nil), nil
}

// requested takes a request of the firmware's for the flash, which access then carries out.
func (h *Host) requested(body []byte) error {
	a, ok := parseAccess(body)
	if !ok || h.cfg.Flash == nil {
		return errWrong
	}
	k, err := h.link.take(flashChannel, body)
	if err != nil {
		return err
	}
	h.say(k)
	h.request = &a
	return nil
}

// access carries out the request that was taken, if any, and says whether there was one. The machine does not wait for the
// chip, and nor does whoever sets the computer: only the bus does.
func (h *Host) access() bool {
	h.mu.Lock()
	a := h.request
	h.request = nil
	h.mu.Unlock()
	if a == nil {
		return false
	}
	done, err := h.cfg.Flash.do(*a)
	if err != nil {
		h.log("the chipset's flash could not be read or written: the firmware's request for it failed")
	}
	h.mu.Lock()
	h.completion = done
	h.mu.Unlock()
	return true
}
