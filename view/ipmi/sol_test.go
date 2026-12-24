// SPDX-License-Identifier: BSD-3-Clause

package ipmi_test

import (
	"errors"
	"fmt"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/internal/rmcp"
	"github.com/sineferro/tyto/testing/ipmiclient"
	view "github.com/sineferro/tyto/view/ipmi"
)

// host is a computer at its serial console, which holds the last of what it wrote.
type host struct {
	kept  string
	end   uint64
	typed string
	room  int // for what is typed
	off   bool

	more, changed chan struct{}
	read          func() // as its output is, nil for nothing
}

func (h *host) Output(after uint64) ([]byte, uint64, <-chan struct{}) {
	if h.read != nil {
		h.read()
	}
	from := min(max(after, h.end-uint64(len(h.kept))), h.end)
	return []byte(h.kept[uint64(len(h.kept))-(h.end-from):]), from, h.more
}

func (h *host) Type(b []byte) (took, running bool) {
	if h.off || len(b) > h.room {
		return false, !h.off
	}
	h.typed, h.room = h.typed+string(b), h.room-len(b)
	return true, true
}

func (h *host) Running() (bool, <-chan struct{}) { return !h.off, h.changed }

func (h *host) writes(text string) { h.kept, h.end = h.kept+text, h.end+uint64(len(text)) }

// The settings of a console of serialOf, whose packets go out at once at 10 characters.
var serialSettings = ipmitable.SOLSettings{Enabled: true, Level: user, Accumulate: 20, Threshold: 10, Retries: 2,
	RetryInterval: 5}

const (
	accumulates = 100 * time.Millisecond
	retries     = 50 * time.Millisecond
	fullPacket  = 251
)

// serial is a rig whose engine serves the console of a host, of which a test calls Stream by itself.
type serial struct {
	*rig
	desk *desk
	host *host
	sent [][]byte // the datagrams that answer none
}

func serialOf(t testing.TB, cfg view.Config) *serial {
	t.Helper()
	r := &serial{desk: deskOf(), host: &host{room: 1 << 10, more: make(chan struct{}), changed: make(chan struct{})}}
	r.desk.sol = serialSettings
	cfg.SOL = &view.SOL{Console: func() view.Console { return r.host }, Port: func() uint16 { return 0x1234 },
		Send: func(to netip.AddrPort, datagram []byte) {
			r.sent = append(r.sent, slices.Clone(datagram))
			r.links[to].came <- r.sent[len(r.sent)-1]
		}, BitRate: cmpRate(cfg)}
	r.rig = tabled(t, r.desk, cfg)
	return r
}

func cmpRate(cfg view.Config) uint8 {
	if cfg.SOL != nil {
		return cfg.SOL.BitRate
	}
	return 0
}

// active is an administrator's session from the port that activated serial over LAN.
func (r *serial) active(port uint16) (*ipmiclient.Session, *ipmiclient.SOL) {
	r.t.Helper()
	s := r.raised(r.console(port), as("root"), administrator)
	p, err := s.Activate(r.ctx)
	if err != nil {
		r.t.Fatalf("Activate Payload: %v", err)
	}
	return s, p
}

// came checks the packets that came since it was last called.
func (r *serial) came(p *ipmiclient.SOL, what string, want ...rmcp.SOL) {
	r.t.Helper()
	var got []rmcp.SOL
	for {
		m, err := p.Next(r.ctx)
		if errors.Is(err, ipmiclient.ErrSilent) {
			break
		}
		if err != nil {
			r.t.Fatalf("%s: %v", what, err)
		}
		got = append(got, m)
	}
	for i := range want {
		if want[i].Data == nil {
			want[i].Data = []byte{}
		}
	}
	if !reflect.DeepEqual(got, want) {
		r.t.Fatalf("%s: came %+v, want %+v", what, got, want)
	}
}

// streamed has the engine send what is due after d, and checks what that is.
func (r *serial) streamed(p *ipmiclient.SOL, what string, d time.Duration, want ...rmcp.SOL) {
	r.t.Helper()
	r.clk.Advance(d)
	r.engine.Stream()
	r.came(p, what, want...)
}

// sends sends a packet of the console's and checks what answers it.
func (r *serial) sends(p *ipmiclient.SOL, what string, m rmcp.SOL, want ...rmcp.SOL) {
	r.t.Helper()
	if err := p.Send(r.ctx, m); err != nil {
		r.t.Fatal(err)
	}
	r.came(p, what, want...)
}

func chars(sequence uint8, text string) rmcp.SOL {
	return rmcp.SOL{Sequence: sequence, Data: []byte(text)}
}

func taken(sequence, n uint8) rmcp.SOL { return rmcp.SOL{Acked: sequence, Accepted: n} }

func (r *serial) lost(want uint64) {
	r.t.Helper()
	if got := r.engine.Counts().Lost; got != want {
		r.t.Errorf("%d characters lost, want %d", got, want)
	}
}

// waits checks when the engine has something to send by itself, the zero time for never.
func (r *serial) waits(want time.Time) {
	r.t.Helper()
	if next, _ := r.engine.Stream(); !next.Equal(want) {
		r.t.Errorf("it waits until %v at %v, want %v", next, r.clk.Now(), want)
	}
}

const tick = time.Millisecond

func TestSOLOutput(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]func(r *serial, p *ipmiclient.SOL){
		"what was written before it was activated is not sent": func(r *serial, p *ipmiclient.SOL) {
			r.streamed(p, "with nothing new", accumulates)
			r.waits(time.Time{})
		},
		"fewer than the threshold wait from the first of them": func(r *serial, p *ipmiclient.SOL) {
			r.host.writes("ab")
			r.streamed(p, "at once", 0)
			r.host.writes("c")
			r.streamed(p, "nearly over", accumulates-tick)
			r.waits(r.clk.Now().Add(tick))
			r.streamed(p, "over", tick, chars(1, "abc"))
		},
		"as many as the threshold do not": func(r *serial, p *ipmiclient.SOL) {
			r.host.writes("012345678")
			r.streamed(p, "one fewer", 0)
			r.host.writes("9")
			r.streamed(p, "as many", 0, chars(1, "0123456789"))
		},
		"nor does a whole packet under it": func(r *serial, p *ipmiclient.SOL) {
			r.desk.sol.Threshold = 255
			r.host.writes(strings.Repeat("x", fullPacket-1))
			r.streamed(p, "one fewer", 0)
			r.host.writes("x")
			r.streamed(p, "a packet", 0, chars(1, strings.Repeat("x", fullPacket)))
		},
		"one packet at a time, whose retries are what it was": func(r *serial, p *ipmiclient.SOL) {
			r.host.writes("0123456789")
			r.streamed(p, "the first", 0, chars(1, "0123456789"))
			r.host.writes(strings.Repeat("x", 2*fullPacket))
			r.streamed(p, "nearly time for a retry", retries-tick)
			r.streamed(p, "a retry", tick, chars(1, "0123456789"))
			r.sends(p, "an acknowledgement", taken(1, 10))
			r.streamed(p, "what waited", 0, chars(2, strings.Repeat("x", fullPacket)))
			r.lost(0)
		},
		"a packet that nothing acknowledges is lost, and the next goes out": func(r *serial, p *ipmiclient.SOL) {
			r.host.writes("0123456789")
			r.streamed(p, "the first", 0, chars(1, "0123456789"))
			r.host.writes("abc")
			r.streamed(p, "a retry", retries, chars(1, "0123456789"))
			r.streamed(p, "the last", retries, chars(1, "0123456789"))
			r.streamed(p, "nearly given up", retries-tick)
			r.lost(0)
			r.streamed(p, "given up", tick, chars(2, "abc"))
			r.lost(10)
			r.sends(p, "the lost one, late", taken(1, 10))
			r.streamed(p, "which is none of the next", retries, chars(2, "abc"))
		},
		"retries with no interval go back to back": func(r *serial, p *ipmiclient.SOL) {
			r.desk.sol.RetryInterval = 0
			r.host.writes("0123456789")
			one := chars(1, "0123456789")
			r.streamed(p, "the first", 0, one, one, one)
			r.sends(p, "an acknowledgement", taken(1, 10))
			r.streamed(p, "acknowledged", time.Second)
			r.lost(0)
			r.host.writes("abcdefghij")
			one = chars(2, "abcdefghij")
			r.streamed(p, "the next", 0, one, one, one)
			r.streamed(p, "with time for an answer to the last", ipmi.SOLRetryUnit-tick)
			r.lost(0)
			r.streamed(p, "given up", tick)
			r.lost(10)
		},
		"a partial acknowledgement has it sent again whole": func(r *serial, p *ipmiclient.SOL) {
			r.host.writes("0123456789")
			r.streamed(p, "the first", 0, chars(1, "0123456789"))
			r.streamed(p, "a retry", retries, chars(1, "0123456789"))
			r.sends(p, "four of them", taken(1, 4))
			r.streamed(p, "again at once", 0, chars(1, "0123456789"))
			r.streamed(p, "with its retries anew", retries, chars(1, "0123456789"))
			r.streamed(p, "to the last", retries, chars(1, "0123456789"))
			r.sends(p, "more than there were", taken(1, 11))
			r.sends(p, "all of another", taken(2, 10))
			r.streamed(p, "then given up", retries)
			r.lost(10)
		},
		"one to resume goes again where none does by itself": func(r *serial, p *ipmiclient.SOL) {
			r.desk.sol.Retries = 0
			r.host.writes("0123456789")
			r.streamed(p, "the first", 0, chars(1, "0123456789"))
			r.sends(p, "resumed", taken(1, 0))
			r.streamed(p, "again", 0, chars(1, "0123456789"))
			r.streamed(p, "given up", retries)
			r.lost(10)
		},
		"a refusal suspends it until it is resumed": func(r *serial, p *ipmiclient.SOL) {
			r.host.writes("0123456789")
			r.streamed(p, "the first", 0, chars(1, "0123456789"))
			r.sends(p, "refused", rmcp.SOL{Acked: 1, Status: rmcp.SOLNACK})
			r.waits(time.Time{})
			r.streamed(p, "suspended", time.Second)
			r.sends(p, "resumed", taken(1, 0))
			r.streamed(p, "again", 0, chars(1, "0123456789"))
			r.streamed(p, "with its retries", retries, chars(1, "0123456789"))
			r.lost(0)
		},
		"one that is suspended may be acknowledged": func(r *serial, p *ipmiclient.SOL) {
			r.host.writes("0123456789")
			r.streamed(p, "the first", 0, chars(1, "0123456789"))
			r.sends(p, "refused", rmcp.SOL{Acked: 1, Status: rmcp.SOLNACK})
			r.sends(p, "acknowledged", taken(1, 10))
			r.host.writes("abcdefghij")
			r.streamed(p, "the next", 0, chars(2, "abcdefghij"))
			r.streamed(p, "which is not suspended", retries, chars(2, "abcdefghij"))
		},
		"the wait for more starts anew after a packet": func(r *serial, p *ipmiclient.SOL) {
			r.host.writes("ab")
			r.streamed(p, "fewer than the threshold", 0)
			r.streamed(p, "over", accumulates, chars(1, "ab"))
			r.sends(p, "an acknowledgement", taken(1, 2))
			r.host.writes("cd")
			r.streamed(p, "the next", 0)
			r.streamed(p, "nearly over", accumulates-tick)
			r.streamed(p, "over again", tick, chars(2, "cd"))
		},
		"it starts while a packet is out": func(r *serial, p *ipmiclient.SOL) {
			r.host.writes("0123456789")
			r.streamed(p, "the first", 0, chars(1, "0123456789"))
			r.host.writes("ab")
			r.streamed(p, "fewer than the threshold", 10*tick)
			r.sends(p, "an acknowledgement", taken(1, 10))
			r.streamed(p, "nearly over", accumulates-tick)
			r.streamed(p, "over", tick, chars(2, "ab"))
		},
		"a flush ends that wait, and forgets what was lost before it": func(r *serial, p *ipmiclient.SOL) {
			r.host.writes("lostab")
			r.host.kept = "ab"
			r.streamed(p, "fewer than the threshold", 0)
			r.lost(4)
			r.sends(p, "a flush", rmcp.SOL{Status: rmcp.SOLFlushOutbound})
			r.host.writes("cd")
			r.streamed(p, "what came after", accumulates/2)
			r.streamed(p, "nearly over", accumulates-tick)
			r.streamed(p, "over", tick, chars(1, "cd"))
		},
		"a flush forgets what is not acknowledged and what waits": func(r *serial, p *ipmiclient.SOL) {
			r.host.writes("0123456789")
			r.streamed(p, "the first", 0, chars(1, "0123456789"))
			r.host.writes("abcdefghij")
			r.sends(p, "a flush", rmcp.SOL{Status: rmcp.SOLFlushOutbound})
			r.streamed(p, "flushed", time.Second)
			r.host.writes("klmnopqrst")
			r.streamed(p, "what came after", 0, chars(2, "klmnopqrst"))
			r.lost(0)
		},
		"what the console no longer holds is counted and told of once": func(r *serial, p *ipmiclient.SOL) {
			r.host.writes("lost0123456789")
			r.host.kept = "0123456789"
			late := chars(1, "0123456789")
			late.Status = rmcp.SOLOverrun
			r.streamed(p, "the rest", 0, late)
			r.sends(p, "an acknowledgement", taken(1, 10))
			r.host.writes("abcdefghij")
			r.streamed(p, "the next", 0, chars(2, "abcdefghij"))
			r.lost(4)
		},
		"the numbers go from 15 to 1, and the characters keep their order": func(r *serial, p *ipmiclient.SOL) {
			var text strings.Builder
			for i := range 17 * fullPacket {
				text.WriteByte(byte('!' + i%90))
			}
			r.host.writes(text.String())
			for i := range 17 {
				n := uint8(i%15 + 1)
				r.streamed(p, "a packet", 0, chars(n, text.String()[i*fullPacket:(i+1)*fullPacket]))
				r.sends(p, "its acknowledgement", taken(n, fullPacket))
			}
			r.streamed(p, "no more", time.Second)
		},
		"the host goes off and comes on, of which nothing is told": func(r *serial, p *ipmiclient.SOL) {
			r.host.off = true
			r.streamed(p, "off", 0)
			r.sends(p, "typed at one that is off", chars(1, "abc"), taken(1, 3))
			r.host.off = false
			r.streamed(p, "on", 0)
			r.sends(p, "typed at one that is on", chars(2, "d"), taken(2, 1))
			if r.host.typed != "d" {
				r.t.Errorf("typed %q, want what came while it was on", r.host.typed)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := serialOf(t, view.Config{})
			r.host.writes("before")
			_, p := r.active(1)
			run(r, p)
		})
	}
}

// A session is told that the host went off and came on, and what is typed between is refused until it is on.
func TestSOLNotices(t *testing.T) {
	t.Parallel()
	const off = rmcp.SOLNACK | rmcp.SOLUnavailable
	r := serialOf(t, view.Config{SOLNotices: true})
	_, p := r.active(1)
	r.host.off = true
	r.streamed(p, "off", 0, rmcp.SOL{Status: off})
	r.streamed(p, "still off", time.Second)
	r.sends(p, "typed at one that is off", chars(1, "abc"), rmcp.SOL{Acked: 1, Status: off})
	r.host.off = false
	r.streamed(p, "on", 0, rmcp.SOL{Status: rmcp.SOLNACK})
	r.sends(p, "the same again", chars(1, "abc"), taken(1, 3))
	r.sends(p, "and again", chars(1, "abc"), taken(1, 3))
	if r.host.typed != "abc" {
		t.Errorf("typed %q", r.host.typed)
	}
	r.host.writes("0123456789")
	r.streamed(p, "its output", 0, chars(1, "0123456789"))
}

// What wakes a listener is the console's own words, but for that of more output while a packet's worth waits already. A host that
// goes off or on does where that is told.
func TestSOLWakes(t *testing.T) {
	t.Parallel()
	plain := serialOf(t, view.Config{})
	_, _ = plain.active(1)
	if _, wakes := plain.engine.Stream(); wakes != [2]<-chan struct{}{plain.host.more} {
		t.Error("where nothing is told of the host it does not wait for its output alone")
	}
	r := serialOf(t, view.Config{SOLNotices: true})
	if next, wakes := r.engine.Stream(); !next.IsZero() || wakes != [2]<-chan struct{}{} {
		t.Error("it waits with nothing activated")
	}
	_, _ = r.active(1)
	if _, wakes := r.engine.Stream(); wakes != [2]<-chan struct{}{r.host.more, r.host.changed} {
		t.Error("it does not wait for both words of the console")
	}
	r.host.writes(strings.Repeat("x", 2*fullPacket))
	next, wakes := r.engine.Stream()
	if wakes != [2]<-chan struct{}{nil, r.host.changed} || !next.Equal(r.clk.Now().Add(retries)) {
		t.Errorf("with a packet out and one to go it waits until %v from %v, and more of the output wakes it: %v", next,
			r.clk.Now(), wakes[0] != nil)
	}
}

func TestSOLInput(t *testing.T) {
	t.Parallel()
	// A packet of the number that types and acknowledges the output has none of it come again.
	acknowledged := func(r *serial, p *ipmiclient.SOL, what string, number uint8, want ...rmcp.SOL) {
		r.t.Helper()
		r.host.writes("0123456789")
		r.streamed(p, "the output", 0, chars(1, "0123456789"))
		r.sends(p, what, rmcp.SOL{Sequence: number, Acked: 1, Accepted: 10, Data: []byte("abcdef")}, want...)
		r.streamed(p, "acknowledged", time.Second)
		r.lost(0)
	}
	for name, run := range map[string]func(r *serial, p *ipmiclient.SOL){
		"a packet that comes again is answered again and typed once": func(r *serial, p *ipmiclient.SOL) {
			r.sends(p, "typed", chars(9, "ab"), taken(9, 2)) // a console may begin at any number
			r.sends(p, "again", chars(9, "ab"), taken(9, 2))
			r.sends(p, "the next", chars(10, "cd"), taken(10, 2))
			r.sends(p, "that before it", chars(9, "ab"))
			r.sends(p, "8 after that", chars(3, "ab"))
			r.sends(p, "7 after it", chars(2, "ef"), taken(2, 2))
			r.dropped(view.Dropped{Sequence: 2})
		},
		"a packet is typed whole, once there is room for it": func(r *serial, p *ipmiclient.SOL) {
			none := rmcp.SOL{Acked: 1, Status: rmcp.SOLNACK}
			typed := rmcp.SOL{Sequence: 1, Status: rmcp.SOLFlushOutbound, Data: []byte("abcdef")}
			r.host.room = 5
			r.sends(p, "over its room", typed, none)
			r.sends(p, "the same again", typed, none)
			r.host.writes("0123456789")
			r.host.room = 10
			r.sends(p, "the same with room", typed, taken(1, 6))
			r.streamed(p, "the output since the first, which it does not flush", 0, chars(1, "0123456789"))
		},
		"no more than one byte can say is typed": func(r *serial, p *ipmiclient.SOL) {
			r.sends(p, "over a byte", chars(1, strings.Repeat("x", 256)), rmcp.SOL{Acked: 1, Status: rmcp.SOLNACK})
			r.sends(p, "a byte", chars(2, strings.Repeat("x", 255)), taken(2, 255))
			r.host.typed = strings.Replace(r.host.typed, strings.Repeat("x", 255), "abcdef", 1)
		},
		"nothing typed is acknowledged, and an acknowledgement is not": func(r *serial, p *ipmiclient.SOL) {
			r.sends(p, "an empty packet", chars(1, ""), taken(1, 0))
			r.sends(p, "an acknowledgement of nothing", rmcp.SOL{})
			r.dropped(view.Dropped{})
			r.host.typed = "abcdef"
		},
		"a break and the lines change nothing": func(r *serial, p *ipmiclient.SOL) {
			r.host.writes("0123456789")
			r.sends(p, "all but the flush of the output", rmcp.SOL{Sequence: 1, Status: 0x3e, Data: []byte("abcdef")},
				taken(1, 6))
			r.streamed(p, "the output", 0, chars(1, "0123456789"))
		},
		"a flush goes before the characters, and not again": func(r *serial, p *ipmiclient.SOL) {
			flush := rmcp.SOL{Sequence: 1, Status: rmcp.SOLFlushOutbound, Data: []byte("abcdef")}
			r.host.writes("0123456789")
			r.sends(p, "a flush", flush, taken(1, 6))
			r.host.writes("abcdefghij")
			r.sends(p, "the same again", flush, taken(1, 6))
			r.streamed(p, "the output since", 0, chars(1, "abcdefghij"))
		},
		"characters carry an acknowledgement": func(r *serial, p *ipmiclient.SOL) {
			acknowledged(r, p, "typed", 1, taken(1, 6))
		},
		"a packet that comes again carries one too": func(r *serial, p *ipmiclient.SOL) {
			r.sends(p, "typed", chars(1, "abcdef"), taken(1, 6))
			acknowledged(r, p, "the same again", 1, taken(1, 6))
		},
		"and so does one that comes late": func(r *serial, p *ipmiclient.SOL) {
			r.sends(p, "typed", chars(2, "abcdef"), taken(2, 6))
			acknowledged(r, p, "the one before it", 1)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := serialOf(t, view.Config{})
			_, p := r.active(1)
			run(r, p)
			if r.host.typed != "abcdef" {
				t.Errorf("typed %q", r.host.typed)
			}
		})
	}
}

// A packet that is of no payload is counted and dropped, and types nothing.
func TestSOLDropped(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		sends func(r *serial) (s *ipmiclient.Session, payload []byte)
		want  view.Dropped
	}{
		"of a session that activated none": {func(r *serial) (*ipmiclient.Session, []byte) {
			r.active(1)
			return r.login(r.console(2), as("root")), sealed(chars(1, "ab").MarshalBinary())
		}, view.Dropped{Unserved: 1}},
		"where none is": {func(r *serial) (*ipmiclient.Session, []byte) {
			return r.login(r.console(2), as("root")), sealed(chars(1, "ab").MarshalBinary())
		}, view.Dropped{Unserved: 1}},
		"cut in its header": {func(r *serial) (*ipmiclient.Session, []byte) {
			s, _ := r.active(1)
			return s, []byte{1, 0, 0}
		}, view.Dropped{Malformed: 1}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := serialOf(t, view.Config{})
			s, payload := c.sends(r)
			if out := r.engine.Handle(address(2), sealed(s.Seal(rmcp.PayloadSOL, payload))); out != nil {
				t.Errorf("answered with %d bytes", len(out))
			}
			r.dropped(c.want)
			if r.host.typed != "" {
				t.Errorf("typed %q", r.host.typed)
			}
		})
	}
}

// Whatever ends the payload it goes with its sequence numbers and what is not acknowledged, and another session may have its
// own. Its console is told of that where so configured and a command ended it which is not its own: the first packet that comes
// after a command of its own is for it the answer.
func TestSOLEnds(t *testing.T) {
	t.Parallel()
	bye := rmcp.SOL{Status: rmcp.SOLNACK | rmcp.SOLDeactivating}
	another := func(r *serial) *ipmiclient.Session {
		return r.raised(r.console(2), as("root"), administrator)
	}
	noErr := func(r *serial, err error) {
		if err != nil {
			r.t.Fatal(err)
		}
	}
	for name, c := range map[string]struct {
		end  func(r *serial, s *ipmiclient.Session, p *ipmiclient.SOL)
		want []rmcp.SOL
	}{
		"its own deactivation": {func(r *serial, _ *ipmiclient.Session, p *ipmiclient.SOL) {
			noErr(r, p.Deactivate(r.ctx))
		}, nil},
		"that of an administrator's session": {func(r *serial, _ *ipmiclient.Session, _ *ipmiclient.SOL) {
			_, err := another(r).Command(r.ctx, app, deactivatePayload, 1, 1, 0, 0, 0, 0)
			noErr(r, err)
		}, []rmcp.SOL{bye}},
		"the close of its session": {func(r *serial, s *ipmiclient.Session, _ *ipmiclient.SOL) {
			noErr(r, s.Close(r.ctx))
		}, nil},
		"its close by another": {func(r *serial, s *ipmiclient.Session, _ *ipmiclient.SOL) {
			_, err := another(r).Command(r.ctx, app, closeSession, le32(s.ID)...)
			noErr(r, err)
		}, []rmcp.SOL{bye}},
		"its session's timeout": {func(r *serial, _ *ipmiclient.Session, _ *ipmiclient.SOL) {
			r.clk.Advance(time.Minute)
		}, nil},
		"its user's end": {func(r *serial, _ *ipmiclient.Session, _ *ipmiclient.SOL) {
			r.users.limit("root", 0)
			r.engine.Stream()
			r.users.limit("root", administrator)
		}, nil},
		"the end of every session": {func(r *serial, _ *ipmiclient.Session, _ *ipmiclient.SOL) {
			r.engine.End()
		}, nil},
	} {
		for _, told := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, told %v", name, told), func(t *testing.T) {
				t.Parallel()
				r := serialOf(t, view.Config{SOLNotices: told})
				s, p := r.active(1)
				r.sends(p, "typed", chars(1, "ab"), taken(1, 2))
				r.host.writes("0123456789")
				r.streamed(p, "output", 0, chars(1, "0123456789"))
				c.end(r, s, p)
				if told {
					r.came(p, "as it ends", c.want...)
				} else {
					r.came(p, "as it ends")
				}
				r.host.writes("abcdefghij")
				r.streamed(p, "once it has ended", time.Second)
				if next, wakes := r.engine.Stream(); !next.IsZero() || wakes != [2]<-chan struct{}{} {
					t.Error("it still waits")
				}
				_, p = r.active(3)
				r.sends(p, "typed at the next", chars(1, "ab"), taken(1, 2))
				r.host.writes("klmnopqrst")
				r.streamed(p, "output of the next", 0, chars(1, "klmnopqrst"))
			})
		}
	}
}

// A channel that takes no messages any more lets go of no payload, whoever had it do that.
func TestSOLChannelDisabled(t *testing.T) {
	t.Parallel()
	r := serialOf(t, view.Config{SOLNotices: true})
	s, p := r.active(1)
	if _, err := s.Command(r.ctx, app, setChannelAccess, 0x0e, 0x80, 0); err != nil {
		t.Fatal(err)
	}
	r.desk.active.Mode = 0x20
	r.host.writes("0123456789")
	r.streamed(p, "output", 0, chars(1, "0123456789"))
	r.sends(p, "typed", chars(1, "ab"), taken(1, 2))
}

// A process that ends as its console is read sends nothing of what it read.
func TestSOLEndsAsRead(t *testing.T) {
	t.Parallel()
	var ended uint64
	r := serialOf(t, view.Config{SOLNotices: true, Ended: func() uint64 { return ended }})
	_, p := r.active(1)
	r.host.writes("0123456789")
	r.host.off = true
	r.host.read = func() { ended = 1 }
	r.streamed(p, "as its process ends", 0)
}

// A panic of what Stream asks outside the engine's lock leaves the engine one that works, whichever it is.
func TestSOLPanics(t *testing.T) {
	t.Parallel()
	var ended func() uint64
	r := serialOf(t, view.Config{Ended: func() uint64 { return ended() }})
	ended = func() uint64 { return 0 }
	_, p := r.active(1)
	r.host.writes("0123456789")
	for what, has := range map[string]func(f func()){
		"the console": func(f func()) { r.host.read = f },
		"what ended, once the console was read": func(f func()) {
			r.host.read = func() { ended = func() uint64 { f(); return 0 } }
		},
	} {
		has(func() {
			r.host.read, ended = nil, func() uint64 { return 0 }
			panic(what)
		})
		func() {
			defer func() {
				if got := recover(); got != what {
					t.Errorf("%s: recovered %v", what, got)
				}
			}()
			r.engine.Stream()
		}()
	}
	r.streamed(p, "after them", 0, chars(1, "0123456789"))
}

// The same seed, clock steps, datagrams and output make the same packets, byte for byte, and another seed others.
func TestSOLSameSeed(t *testing.T) {
	t.Parallel()
	packets := func(seed string) [][]byte {
		r := serialOf(t, view.Config{Seed: []byte(seed), SOLNotices: true})
		_, p := r.active(1)
		r.host.writes("0123456789abc")
		r.streamed(p, "a packet", 0, chars(1, "0123456789abc"))
		r.streamed(p, "its retry", retries, chars(1, "0123456789abc"))
		r.host.off = true
		r.engine.Stream()
		return r.sent
	}
	one := packets("seed")
	if again := packets("seed"); len(one) != 3 || !reflect.DeepEqual(one, again) {
		t.Errorf("the same seed sends %d packets and then %d, or others", len(one), len(again))
	}
	if reflect.DeepEqual(one, packets("another")) {
		t.Error("another seed sends the same packets")
	}
}

// Output keeps no session open, since it says nothing of a console, and every packet of the console's does.
func TestSOLKeepsSession(t *testing.T) {
	t.Parallel()
	r := serialOf(t, view.Config{})
	_, p := r.active(1)
	r.clk.Advance(59 * time.Second)
	r.sends(p, "an acknowledgement of nothing", rmcp.SOL{})
	r.host.writes("0123456789")
	r.streamed(p, "output", 59*time.Second, chars(1, "0123456789"))
	r.streamed(p, "a retry after the timeout", time.Second)
	r.holds(0, 0)
}

// The packets go where the console last spoke from.
func TestSOLMoves(t *testing.T) {
	t.Parallel()
	r := serialOf(t, view.Config{})
	s, p := r.active(1)
	moved := r.console(2)
	if b := r.engine.Handle(address(2), sealed(s.Seal(rmcp.PayloadSOL, sealed(chars(1, "ab").MarshalBinary())))); b == nil {
		t.Fatal("a packet from another port is not answered")
	}
	r.host.writes("0123456789")
	r.streamed(p, "at the old port", 0)
	moved.Wait = time.Nanosecond
	if b, err := moved.Receive(r.ctx); err != nil || len(b) < 10 {
		t.Errorf("at the new port %d bytes, %v", len(b), err)
	}
}

// One seed, the same datagrams and the same clock steps make the same packets.
func TestSOLRepeats(t *testing.T) {
	t.Parallel()
	play := func() [][]byte {
		r := serialOf(t, view.Config{})
		c := r.console(1)
		s := r.raised(c, as("root"), administrator)
		p, err := s.Activate(r.ctx)
		if err != nil {
			t.Fatal(err)
		}
		tape := taped(c)
		r.host.writes("0123456789")
		r.streamed(p, "output", 0, chars(1, "0123456789"))
		r.sends(p, "typed", chars(1, "ab"), taken(1, 2))
		r.streamed(p, "a retry", retries, chars(1, "0123456789"))
		return tape.in
	}
	if a, b := play(), play(); len(a) != 3 || !reflect.DeepEqual(a, b) {
		t.Errorf("%d packets and %d, not the same", len(a), len(b))
	}
}
