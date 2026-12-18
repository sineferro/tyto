// SPDX-License-Identifier: BSD-3-Clause

package ipmi_test

import (
	"encoding/binary"
	"slices"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/ipmi"
	view "github.com/sineferro/tyto/view/ipmi"
)

// frame appends a step of a fuzzed sequence: the seconds that pass, the port, and the datagram behind its length.
func frame(b []byte, seconds, port byte, datagram []byte) []byte {
	b = append(b, seconds, port)
	return append(binary.BigEndian.AppendUint16(b, uint16(len(datagram)&0xffff)), datagram...)
}

var fuzzed = view.Config{Sessions: 3, Timeout: 20 * time.Second, Suites: []view.Suite{{ID: 17}, {ID: 1}, {ID: 0}}}

// asksNoAnswer says whether a datagram is one that is not answered and yet breaks no rule.
func asksNoAnswer(d ipmi.Datagram) bool {
	switch d := d.(type) {
	case ipmi.Ping:
		return d.Tag == 0xff
	case ipmi.Packet:
		if d.SessionID == 0 && d.Type == ipmi.PayloadRAKP3 {
			m, err := ipmi.ParseRAKP3(d.Payload)
			return err == nil && m.Status != ipmi.StatusOK
		}
	}
	return false
}

// FuzzHandle has an engine take any sequence of datagrams from a few ports as time passes. Each is answered or counted, what
// the codec refuses never answered, and the engine keeps to its bounds. When the noise is over a login finds a place. Since the
// engine's numbers come from its seed, a seed input logs in with what a console once sent.
func FuzzHandle(f *testing.F) {
	r := serving(f, fuzzed)
	con := r.console(1)
	sent := taped(con)
	for _, id := range []uint8{17, 1, 0} {
		if s, err := con.Login(r.ctx, under(id, as("root"))); err == nil {
			r.works(s)
			r.infoOf(s, 1)
			if err := s.Close(r.ctx); err != nil {
				f.Error(err)
			}
		}
	}
	if u, err := con.Setup(as("root")); err == nil {
		if _, err := u.Open(r.ctx); err == nil {
			refusal := append([]byte{0, byte(ipmi.StatusInvalidCheckValue), 0, 0}, le32(u.Hand.SystemID)...)
			sent.out = append(sent.out, sealed(ipmi.Encode(ipmi.Packet{Type: ipmi.PayloadRAKP3, Payload: refusal})))
		}
	}
	var all, late []byte
	for i, b := range sent.out {
		all = frame(frame(all, 0, 1, b), 0, byte(i&1)+1, b)
		late = frame(late, 5, 1, b)
	}
	f.Add(all)
	f.Add(late)
	for _, c := range noise {
		r := serving(f, fuzzed)
		con := r.console(1)
		sent := taped(con)
		s, err := con.Login(r.ctx, as("root"))
		if err != nil {
			continue
		}
		r.works(s)
		var b []byte
		for _, d := range append(slices.Clone(sent.out), c.make(s)) {
			b = frame(b, 0, 1, d)
		}
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, steps []byte) {
		r := serving(t, fuzzed)
		total := func(d view.Dropped) uint64 { return d.Malformed + d.Unserved + d.Session + d.Integrity + d.Sequence }
		for len(steps) >= 4 {
			r.clk.Advance(time.Duration(steps[0]%30) * time.Second)
			n := min(int(binary.BigEndian.Uint16(steps[2:])), len(steps)-4)
			b := steps[4 : 4+n]
			port := uint16(steps[1] & 3)
			steps = steps[4+n:]
			before := total(r.engine.Counts().Dropped)
			answer := r.engine.Handle(address(port), b)
			c := r.engine.Counts()
			d, err := ipmi.Decode(b, 1024)
			quiet := asksNoAnswer(d)
			switch drops := total(c.Dropped) - before; {
			case err != nil && answer != nil:
				t.Fatalf("%d bytes of no datagram are answered", len(b))
			case quiet && (answer != nil || drops != 0):
				t.Fatalf("a datagram that asks for no answer is given %d bytes, %d dropped", len(answer), drops)
			case !quiet && (answer == nil) != (drops == 1) || drops > 1:
				t.Fatalf("a datagram is given %d bytes and counted %d times", len(answer), drops)
			}
			if answer != nil {
				if _, err := ipmi.Decode(answer, 1024); err != nil {
					t.Fatalf("the answer is no datagram: %v", err)
				}
			}
			if c.Sessions < 0 || c.Sessions > fuzzed.Sessions || c.Setups < 0 || c.Setups > 64 {
				t.Fatalf("%d sessions and %d setups", c.Sessions, c.Setups)
			}
		}
		r.clk.Advance(fuzzed.Timeout)
		s := r.login(r.console(9), as("root"))
		if got := r.infoOf(s, 0); len(got) != 18 || got[0] == 0 || got[1] != 3 || got[2] != 1 {
			t.Errorf("Get Session Info is %x, want one session of 3", got)
		}
	})
}
