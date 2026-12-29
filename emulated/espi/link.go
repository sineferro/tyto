// SPDX-License-Identifier: BSD-3-Clause

package espi

import "encoding/binary"

// channel is a channel of the bus whose messages are numbered.
type channel int

const (
	oobChannel channel = iota
	flashChannel
	channels = 2
)

// code is the channel's number on the bus.
func (c channel) code() byte { return byte(c) + 2 } //nolint:gosec // one of two

func (c channel) kind() byte {
	if c == oobChannel {
		return typeOOB
	}
	return typeFlash
}

// link is what this end keeps of the numbered messages, over every connection: a message is neither lost nor taken twice
// where the connection ends between it and its answer.
type link struct {
	id   uint64
	peer uint64
	// taken is the number of the last message taken of each channel, sent that of the last one sent.
	taken, sent [channels]uint32
	// waiting is the message of each channel that the other end has not taken yet, nil for none.
	waiting [channels][]byte
}

func (l *link) hello() hello { return hello{version: version, id: l.id, knows: l.peer, taken: l.taken} }

// renew makes this end another one, which nobody knows.
func (l *link) renew(id uint64) { *l = link{id: id} }

// meet takes the other end's hello. Where each knows the other the counts go on; otherwise both count anew, and fresh says so.
// Counts that cannot be of one conversation are an error.
func (l *link) meet(h hello) (fresh bool, err error) {
	if h.id != l.peer || h.knows != l.id {
		*l = link{id: l.id, peer: h.id}
		return true, nil
	}
	for c := range channel(channels) {
		switch {
		case h.taken[c] == l.sent[c]:
			l.waiting[c] = nil
		case l.waiting[c] == nil || h.taken[c] != l.sent[c]-1:
			return false, errWrong
		}
	}
	return false, nil
}

// untaken is the messages that the other end had not taken as it was met, which are to be sent again; or none where drop is set,
// and their numbers are then those of the next ones.
func (l *link) untaken(drop bool) (again []frame) {
	for c := range channel(channels) {
		switch {
		case l.waiting[c] == nil:
		case drop:
			l.sent[c], l.waiting[c] = l.sent[c]-1, nil
		default:
			again = append(again, frame{c.kind(), l.waiting[c]})
		}
	}
	return again
}

// free says whether a message can be sent on c: the last one was taken.
func (l *link) free(c channel) bool { return l.waiting[c] == nil }

// send numbers a message of c, whose body begins with 4 bytes for the number.
func (l *link) send(c channel, body []byte) frame {
	l.sent[c]++
	binary.LittleEndian.PutUint32(body, l.sent[c])
	l.waiting[c] = body
	return frame{c.kind(), body}
}

// take counts message number of c, which has to be the next, and answers it.
func (l *link) take(c channel, body []byte) (frame, error) {
	number := binary.LittleEndian.Uint32(body)
	if number != l.taken[c]+1 {
		return frame{}, errWrong
	}
	l.taken[c] = number
	return taken(c, number), nil
}

// gone takes the other end's answer to the message of a channel that waits for one.
func (l *link) gone(b []byte) error {
	c := channel(int(b[0]) - 2)
	if c < 0 || c >= channels || b[1] > 1 || l.waiting[c] == nil || binary.LittleEndian.Uint32(b[2:]) != l.sent[c] {
		return errWrong
	}
	l.waiting[c] = nil
	return nil
}
