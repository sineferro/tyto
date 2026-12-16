// SPDX-License-Identifier: BSD-3-Clause

package ipmi_test

import (
	"slices"
	"testing"

	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/testing/ipmiclient"
	view "github.com/sineferro/tyto/view/ipmi"
)

// altered is a copy of b with the byte at i, from the end where it is negative, changed by the bits of mask.
func altered(b []byte, i int, mask byte) []byte {
	b = slices.Clone(b)
	if i < 0 {
		i += len(b)
	}
	b[i] ^= mask
	return b
}

// elsewhere is a request to a controller behind this one.
func elsewhere(netFn, command uint8, data ...byte) []byte {
	return sealed(ipmi.Message{To: 0x24, From: 0x81, NetFn: netFn, Command: command, Data: data}.MarshalBinary())
}

// noise is the datagrams that are dropped, each made in a session of cipher suite 17 that ran one command, and of no use
// elsewhere.
var noise = []struct {
	name    string
	make    func(*ipmiclient.Session) []byte
	dropped view.Dropped
}{
	{"nothing", func(*ipmiclient.Session) []byte { return []byte{} }, view.Dropped{Malformed: 1}},
	{"no RMCP", func(*ipmiclient.Session) []byte { return []byte("GET / HTTP/1.1\r\n\r\n") }, view.Dropped{Malformed: 1}},
	{"a ping with data", func(*ipmiclient.Session) []byte {
		return append(altered(sealed(ipmi.Encode(ipmi.Ping{})), -1, 1), 0)
	}, view.Dropped{Malformed: 1}},
	{"a message of a wrong checksum", func(*ipmiclient.Session) []byte {
		return altered(sealed(ipmi.Encode(ipmi.Packet{Payload: message(app, getCapabilities, 0x8e, 4)})), -1, 1)
	}, view.Dropped{Malformed: 1}},
	{"a 1.5 message of a wrong checksum", func(*ipmiclient.Session) []byte {
		return altered(sealed(ipmi.Encode(ipmi.Legacy{Payload: message(app, getCapabilities, 0x8e, 4)})), -1, 1)
	}, view.Dropped{Malformed: 1}},
	{"a message of a wrong checksum in a session", func(s *ipmiclient.Session) []byte {
		return sealed(s.Seal(ipmi.PayloadIPMI, altered(message(probes, 1), -1, 1)))
	}, view.Dropped{Malformed: 1}},
	{"a response", func(s *ipmiclient.Session) []byte {
		return sealed(s.Seal(ipmi.PayloadIPMI, message(probes|1, 1, 0)))
	}, view.Dropped{Malformed: 1}},
	{"a response outside a session", func(*ipmiclient.Session) []byte {
		return sealed(ipmi.Encode(ipmi.Legacy{Payload: message(app|1, getCapabilities, 0)}))
	}, view.Dropped{Malformed: 1}},
	{"half an Open Session Request", func(*ipmiclient.Session) []byte {
		return sealed(ipmi.Encode(ipmi.Packet{Type: ipmi.PayloadOpenRequest, Payload: make([]byte, 20)}))
	}, view.Dropped{Malformed: 1}},
	{"half a RAKP Message 1", func(s *ipmiclient.Session) []byte {
		return sealed(ipmi.Encode(ipmi.Packet{Type: ipmi.PayloadRAKP1, Payload: append(make([]byte, 4), le32(s.ID)...)}))
	}, view.Dropped{Malformed: 1}},
	{"half a RAKP Message 3", func(*ipmiclient.Session) []byte {
		return sealed(ipmi.Encode(ipmi.Packet{Type: ipmi.PayloadRAKP3, Payload: make([]byte, 7)}))
	}, view.Dropped{Malformed: 1}},

	{"an RMCP acknowledgement", func(*ipmiclient.Session) []byte { return []byte{6, 0, 1, 0x86} }, view.Dropped{Unserved: 1}},
	{"an RMCP class of an OEM", func(*ipmiclient.Session) []byte { return []byte{6, 0, 0xff, 8, 1} }, view.Dropped{Unserved: 1}},
	{"an IPMI 1.5 session", func(*ipmiclient.Session) []byte {
		return altered(sealed(ipmi.Encode(ipmi.Legacy{Payload: message(app, activateSession)})), 9, 1)
	}, view.Dropped{Unserved: 1}},
	{"an ASF pong", func(*ipmiclient.Session) []byte { return sealed(ipmi.Encode(ipmi.Pong{Tag: 1})) },
		view.Dropped{Unserved: 1}},
	{"a payload type that is not served", func(s *ipmiclient.Session) []byte {
		return altered(sealed(s.Seal(ipmi.PayloadIPMI, message(probes, 1))), 5, 2)
	}, view.Dropped{Unserved: 1}},
	{"Serial over LAN", func(s *ipmiclient.Session) []byte {
		return sealed(s.Seal(ipmi.PayloadSOL, []byte{1, 0, 0, 0, 'x'}))
	}, view.Dropped{Unserved: 1}},
	{"Serial over LAN of no session", func(s *ipmiclient.Session) []byte {
		s.ID ^= 1
		defer func() { s.ID ^= 1 }()
		return sealed(s.Seal(ipmi.PayloadSOL, []byte{1, 0, 0, 0}))
	}, view.Dropped{Unserved: 1}},
	{"an Open Session Response", func(*ipmiclient.Session) []byte {
		return packet(ipmi.PayloadOpenResponse, ipmi.OpenResponse{Status: ipmi.StatusNoResources, ConsoleID: 1})
	}, view.Dropped{Unserved: 1}},
	{"a RAKP Message 2", func(*ipmiclient.Session) []byte { return packet(ipmi.PayloadRAKP2, ipmi.RAKP2{ConsoleID: 1}) },
		view.Dropped{Unserved: 1}},
	{"a RAKP Message 4", func(*ipmiclient.Session) []byte { return packet(ipmi.PayloadRAKP4, ipmi.RAKP4{ConsoleID: 1}) },
		view.Dropped{Unserved: 1}},
	{"a command for another responder", func(*ipmiclient.Session) []byte {
		return sealed(ipmi.Encode(ipmi.Legacy{Payload: elsewhere(app, getCapabilities, 0x8e, 4)}))
	}, view.Dropped{Unserved: 1}},
	{"a command for another responder in a session", func(s *ipmiclient.Session) []byte {
		return sealed(s.Seal(ipmi.PayloadIPMI, elsewhere(probes, 1)))
	}, view.Dropped{Unserved: 1}},

	{"a session id of none", func(s *ipmiclient.Session) []byte {
		s.ID ^= 1
		defer func() { s.ID ^= 1 }()
		return sealed(s.Seal(ipmi.PayloadIPMI, message(probes, 1)))
	}, view.Dropped{Session: 1}},

	{"a wrong authentication code", func(s *ipmiclient.Session) []byte {
		return altered(sealed(s.Seal(ipmi.PayloadIPMI, message(probes, 1))), -1, 1)
	}, view.Dropped{Integrity: 1}},
	{"another payload under its code", func(s *ipmiclient.Session) []byte {
		return altered(sealed(s.Seal(ipmi.PayloadIPMI, message(probes, 1))), 20, 1)
	}, view.Dropped{Integrity: 1}},
	{"a packet without the session's protection", func(s *ipmiclient.Session) []byte {
		m := message(probes, 1)
		b := append([]byte{6, 0, 0xff, 7, 6, 0}, le32(s.ID)...)
		return append(append(append(b, le32(s.Sequence)...), byte(len(m)), 0), m...)
	}, view.Dropped{Integrity: 1}},

	{"the last number again", func(s *ipmiclient.Session) []byte {
		s.Sequence--
		return sealed(s.Seal(ipmi.PayloadIPMI, message(probes, 1)))
	}, view.Dropped{Sequence: 1}},
	{"a number 16 ahead", func(s *ipmiclient.Session) []byte {
		next := s.Sequence
		s.Sequence = next + 15
		defer func() { s.Sequence = next }()
		return sealed(s.Seal(ipmi.PayloadIPMI, message(probes, 1)))
	}, view.Dropped{Sequence: 1}},
}

func TestDropped(t *testing.T) {
	t.Run("T-IPMI-008", func(t *testing.T) {
		for _, c := range noise {
			t.Run(c.name, func(t *testing.T) {
				r := serving(t, view.Config{})
				s := r.login(r.console(1), as("root"))
				r.works(s)
				if b := r.engine.Handle(address(1), c.make(s)); b != nil {
					t.Errorf("answered with %d bytes", len(b))
				}
				r.dropped(c.dropped)
				r.holds(1, 0)
				r.works(s)
				r.dropped(c.dropped)
			})
		}
		t.Run("truncated anywhere", func(t *testing.T) {
			r := serving(t, view.Config{})
			con := r.console(1)
			sent := taped(con)
			if _, err := con.Capabilities(r.ctx, administrator); err != nil {
				t.Error(err)
			}
			s := r.login(con, as("root"))
			r.works(s)
			// Under a number of its own, so that what is cut is what is refused.
			whole := append(slices.Clone(sent.out[:4]), sealed(s.Seal(ipmi.PayloadIPMI, message(probes, 1))))
			cut := 0
			for _, b := range whole {
				for n := range b {
					if got := r.engine.Handle(address(9), b[:n]); got != nil {
						t.Errorf("%d of %d bytes are answered", n, len(b))
					}
					cut++
				}
			}
			if d := r.engine.Counts().Dropped; d.Malformed == 0 || d.Malformed+d.Integrity != uint64(cut) {
				t.Errorf("dropped %+v of %d", d, cut)
			}
			if got := r.engine.Handle(address(1), whole[4]); got == nil {
				t.Error("the whole packet is not answered after its parts")
			}
			r.works(s)
		})
		t.Run("over 1024 bytes", func(t *testing.T) {
			r := serving(t, view.Config{Suites: []view.Suite{{ID: 1}}})
			s := r.login(r.console(1), under(1, as("root")))
			const overhead = 16 + 7 // of the packet, which this suite leaves as it is, and of the message
			for _, c := range []struct {
				size     int
				answered bool
				dropped  view.Dropped
			}{{1024, true, view.Dropped{}}, {1025, false, view.Dropped{Malformed: 1}}} {
				b := sealed(s.Seal(ipmi.PayloadIPMI, message(probes, 1, make([]byte, c.size-overhead)...)))
				if len(b) != c.size {
					t.Fatalf("a datagram of %d bytes, want %d", len(b), c.size)
				}
				if got := r.engine.Handle(address(1), b); (got != nil) != c.answered {
					t.Errorf("a datagram of %d bytes is given %d", c.size, len(got))
				}
				r.dropped(c.dropped)
			}
		})
	})
}

// A console's first number is its own to choose, and from there a few may be lost or late.
func TestSequenceNumbers(t *testing.T) {
	r := serving(t, view.Config{})
	s := r.login(r.console(1), as("root"))
	for _, n := range []uint32{40, 55, 41, 40 - 1, 0xffffffff} {
		s.Sequence = n
		_, err := s.Command(r.ctx, probes, 1)
		if n == 0xffffffff {
			wantErr(t, "a number far behind", err, ipmiclient.ErrSilent)
		} else if err != nil {
			t.Errorf("number %d: %v", n, err)
		}
	}
	r.dropped(view.Dropped{Sequence: 1})
}
