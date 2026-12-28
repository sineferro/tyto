// SPDX-License-Identifier: BSD-3-Clause

package espi

import "time"

// What a chipset's handler of OOB messages is asked, as an SMBus block write: its address, the command, a count of 1 and the
// asker's address, with the bit of a read set. The answer comes the same way, to the asker.
const (
	cycleOOB        = 0x21
	chipsetAddress  = 0x02
	askTemperature  = 0x01
	askClock        = 0x02
	noTemperature   = 0xff // the chipset's sensor gives no reading
	maxTemperature  = 127
	clock24Hours    = 1 << 1
	packetHeader    = 3
	oobPrefix       = 4 // the message's number
	requestedLength = 4
)

// answer is the chipset's message, its number yet to be set, to a packet of the firmware's; known is false for one that a
// chipset does not know, which gets none.
func (h *Host) answer(packet []byte) (body []byte, known bool) {
	data := packet[packetHeader:]
	if packet[0] != cycleOOB || len(data) != requestedLength || data[0] != chipsetAddress || data[2] != 1 || data[3]&1 == 0 {
		return nil, false
	}
	var said []byte
	switch data[1] {
	case askTemperature:
		said = []byte{noTemperature}
		if c, ok := h.cfg.Temperature(); ok {
			said[0] = byte(min(max(c, 0), maxTemperature))
		}
	case askClock:
		said = clockBytes(h.cfg.Now().UTC())
	default:
		return nil, false
	}
	out := []byte{data[3] &^ 1, data[1], byte(len(said) + 1), chipsetAddress | 1} //nolint:gosec // 2 or 9
	out = append(out, said...)
	body = append(make([]byte, oobPrefix), cycleOOB, packet[1]&0xf0, byte(len(out))) //nolint:gosec // at most 12
	return append(body, out...), true
}

// clockBytes is a date as the chipset's clock holds it: BCD, of 24 hours, the week from Sunday as 1.
func clockBytes(t time.Time) []byte {
	bcd := func(n int) byte { return byte(n/10<<4 | n%10) } //nolint:gosec // two digits
	return []byte{clock24Hours, bcd(t.Second()), bcd(t.Minute()), bcd(t.Hour()), bcd(int(t.Weekday()) + 1), bcd(t.Day()),
		bcd(int(t.Month())), bcd(t.Year() % 100)}
}
