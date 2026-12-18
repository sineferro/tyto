// SPDX-License-Identifier: BSD-3-Clause

package ipmi

import "github.com/sineferro/tyto/internal/ipmi"

// Command names a command: its network function, as a request has it, and its number.
type Command struct{ NetFn, Number uint8 }

// Handler serves a command.
type Handler struct {
	// Level is the level a session needs for it. At zero the command needs none, and is served outside a session too.
	Level ipmi.Privilege
	// Run gives the completion code and the data that follows it, or that follows the group where the network function is of
	// many. With that it is at most 247 bytes, the most that fits every framing. More is answered with 0xca, which says that so
	// many bytes cannot be returned, and no data. It runs inside Handle, with no lock of the engine held.
	Run func(Request) (code uint8, data []byte)
}

// Request is a command as it came, once it is known that it may run.
type Request struct {
	// Channel is the number of the channel it came on.
	Channel uint8
	// Session is the session it came in, and has no ID where it came in none.
	Session Session
	// Data is the handler's only until it returns.
	Data []byte
}

// Session is an open session.
type Session struct {
	ID    uint32
	User  string
	Level ipmi.Privilege
}

// adapt makes a Handler of what the engine runs, which calls it with no lock held.
func adapt(h Handler) runner {
	return func(c *call, s *session, data []byte) (code uint8, out []byte) {
		q := Request{Channel: c.e.cfg.channel, Data: data}
		if s != nil {
			q.Session = Session{ID: s.id, User: s.user, Level: s.level}
		}
		c.outside(func() { code, out = h.Run(q) })
		return code, out
	}
}
