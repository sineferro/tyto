// SPDX-License-Identifier: BSD-3-Clause

package rmcp

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/ipmi"
)

// forged writes a datagram to the console of e's session, protected only as p says whatever the suite, with codes that
// hold: a test breaks a rule under a good signature with it. p's payload is written as it is.
func forged(e exchange, p Packet) []byte {
	return append([]byte{0x06, 0, 0xff, 0x07}, signed(e, p, trailerOf(len(p.Payload)))...)
}

// trailerOf is the integrity padding of a payload of n bytes, its length and the next header.
func trailerOf(n int) []byte {
	pad := (4 - (12+n+2)%4) % 4
	return append(bytes.Repeat([]byte{0xff}, pad), byte(pad), 0x07)
}

// signed is the session header, the payload, and where p is authenticated the trailer and its code.
func signed(e exchange, p Packet, trailer []byte) []byte {
	kind := p.Type
	if p.Encrypted {
		kind |= 0x80
	}
	if p.Authenticated {
		kind |= 0x40
	}
	b := []byte{0x06, kind}
	b = binary.LittleEndian.AppendUint32(b, p.SessionID)
	b = binary.LittleEndian.AppendUint32(b, p.Sequence)
	b = binary.LittleEndian.AppendUint16(b, uint16(len(p.Payload)))
	b = append(b, p.Payload...)
	if !p.Authenticated {
		return b
	}
	b = append(b, trailer...)
	_, k1, _ := keysOf(e)
	size := 16
	if e.Algorithms[0] == 1 {
		size = 12
	}
	if e.Algorithms[0] == 0 {
		return append(b, make([]byte, size)...) // no key makes a code under suite 0
	}
	return append(b, macOf(e, k1, b)[:size]...)
}

// encrypted is iv and plain under AES-CBC-128, plain being whole blocks, its padding included.
func encrypted(e exchange, iv [16]byte, plain []byte) []byte {
	_, _, k2 := keysOf(e)
	block, err := aes.NewCipher(k2[:16])
	if err != nil {
		panic(err)
	}
	b := append(iv[:], plain...)
	cipher.NewCBCEncrypter(block, iv[:]).CryptBlocks(b[16:], plain)
	return b
}

var iv1 = [16]byte(fromHex(random1))

// sample is a payload of 15 bytes, which with its padding's length fills a block, and whole is that block.
var (
	sample = []byte("fifteen letters")
	whole  = append(slices.Clone(sample), 0)
)

// fifteen is a payload as long as sample, all fill, and its block.
func fifteen(fill byte) (payload, block []byte) {
	block = append(bytes.Repeat([]byte{fill}, 15), 0)
	return block[:15:15], block
}

// opened reads a datagram and opens its packet.
func opened(c Cipher, b []byte, w *Window) ([]byte, error) {
	d, err := Decode(b, limit)
	if err != nil {
		return nil, err
	}
	return c.Open(d.(Packet), w)
}

func wantOpened(t testing.TB, c Cipher, b []byte, w *Window, want []byte) {
	t.Helper()
	if got, err := opened(c, b, w); err != nil || !bytes.Equal(got, want) {
		t.Errorf("opened %q, %v, want %q", got, err, want)
	}
}

// A packet is protected as its session's suite says, no less and no more.
func TestProtection(t *testing.T) {
	for id, s := range suites {
		e := login(t, id)
		c := e.cipher(t)
		for _, p := range []Packet{{}, {Encrypted: true}, {Authenticated: true}, {Encrypted: true, Authenticated: true}} {
			p.SessionID, p.Sequence = e.ConsoleID, 1
			t.Run(fmt.Sprintf("suite %d encrypted %v authenticated %v", id, p.Encrypted, p.Authenticated), func(t *testing.T) {
				open := func(fill byte) ([]byte, error) {
					payload, block := fifteen(fill)
					if p.Payload = payload; p.Encrypted && s.Authentication != ipmi.AuthenticationNone {
						p.Payload = encrypted(e, iv1, block)
					}
					return opened(c, forged(e, p), new(Window))
				}
				if p.Encrypted == (s.Confidentiality != ipmi.ConfidentialityNone) &&
					p.Authenticated == (s.Integrity != ipmi.IntegrityNone) {
					want, _ := fifteen('A')
					if got, err := open('A'); err != nil || !bytes.Equal(got, want) {
						t.Errorf("opened %q, %v, want %q", got, err, want)
					}
					return
				}
				wantRefusedAlike(t, ErrProtection, func(fill byte) error { return second(open(fill)) })
			})
		}
	}
	t.Run("no session", func(t *testing.T) {
		e := login(t, 0)
		b := forged(e, Packet{SessionID: e.ConsoleID, Sequence: 1, Payload: sample})
		wantOpened(t, e.cipher(t), b, new(Window), sample)
		wantRefusal(t, second(opened(Cipher{}, b, new(Window))), ErrProtection)
		wantRefusal(t, second(Cipher{}.Seal(Packet{SessionID: 1, Sequence: 1, Payload: sample}, [16]byte{})), ErrProtection)
	})
}

// No byte that the code covers, nor the code, changes unseen, and the code covers all from the session header on.
func TestIntegrity(t *testing.T) {
	for _, id := range []uint8{2, 3, 7, 8, 16, 17} {
		t.Run(fmt.Sprintf("suite %d", id), func(t *testing.T) {
			e := login(t, id)
			c := e.cipher(t)
			b, err := c.Seal(Packet{SessionID: e.ConsoleID, Sequence: 1, Payload: sample}, [16]byte{})
			if err != nil {
				t.Fatal(err)
			}
			for i := 4; i < len(b); i++ {
				bad := slices.Clone(b)
				bad[i] ^= 1
				if _, err := opened(c, bad, new(Window)); err == nil {
					t.Errorf("byte %d of %d changed unseen", i, len(b))
				}
			}
			for _, at := range []int{6, 16, len(b) - 1} { // the session id, the payload and the code
				bad := slices.Clone(b)
				bad[at] ^= 1
				wantRefusal(t, second(opened(c, bad, new(Window))), ErrIntegrity)
			}
			for n := range b {
				if _, err := opened(c, b[:n], new(Window)); err == nil {
					t.Errorf("the first %d bytes of %d were opened", n, len(b))
				}
			}
			wantRefusal(t, second(opened(c, b[:len(b)-1], new(Window))), ErrIntegrity)
			wantRefusal(t, second(opened(c, append(slices.Clone(b), 0), new(Window))), ErrIntegrity)

			wantRefusedAlike(t, ErrIntegrity, func(fill byte) error {
				payload, _ := fifteen(fill)
				b, err := c.Seal(Packet{SessionID: e.ConsoleID, Sequence: 1, Payload: payload}, [16]byte{fill})
				if err != nil {
					return err
				}
				b[len(b)-1] ^= 1
				return second(opened(c, b, new(Window)))
			})

			outer := slices.Clone(b)
			outer[1], outer[2] = 0xa5, 0x01
			wantOpened(t, c, outer, new(Window), sample)
		})
	}
}

// A packet with a good code is refused still where its encryption does not hold, and one with a bad code says nothing of
// its padding.
func TestEncryption(t *testing.T) {
	e := login(t, 3)
	c := e.cipher(t)
	packetOf := func(payload []byte) []byte {
		return forged(e, Packet{SessionID: e.ConsoleID, Sequence: 1, Encrypted: true, Authenticated: true, Payload: payload})
	}
	good := packetOf(encrypted(e, iv1, whole))
	wantOpened(t, c, good, new(Window), sample)
	// block is n letters and the bytes after them, encrypted.
	block := func(n int, padding ...byte) func(letter byte) []byte {
		return func(letter byte) []byte {
			return encrypted(e, iv1, append(bytes.Repeat([]byte{letter}, n), padding...))
		}
	}
	wantOpened(t, c, packetOf(block(14, 1, 1)('A')), new(Window), bytes.Repeat([]byte("A"), 14))
	wantOpened(t, c, packetOf(block(1, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 14)('A')), new(Window), []byte("A"))
	// A payload that fills a block with its pad length, padded with a whole block more, as some firmware sends it.
	wantOpened(t, c, packetOf(block(15, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 16)('A')), new(Window),
		bytes.Repeat([]byte("A"), 15))

	for _, bad := range []struct {
		name    string
		payload func(letter byte) []byte
	}{
		{"shorter than an initialization vector", func(l byte) []byte { return bytes.Repeat([]byte{l}, 15) }},
		{"an initialization vector alone", func(l byte) []byte { return bytes.Repeat([]byte{l}, 16) }},
		{"a block cut short", func(l byte) []byte { return block(15, 0)(l)[:31] }},
		{"a block and a byte", func(l byte) []byte { return append(block(15, 0)(l), l) }},
		{"no payload before the padding", func(l byte) []byte {
			return encrypted(e, [16]byte{l}, []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 15})
		}},
		{"a block of padding more than needed", block(1, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15,
			16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 30)},
		{"a byte of padding more than a whole block", block(14, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 17)},
		{"a whole block of padding with a wrong byte",
			block(15, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 15, 16)},
		{"a pad length over the block", block(15, 0xff)},
		{"a pad length of the whole block with no padding", block(15, 16)},
		{"padding that starts from zero", block(14, 0, 1)},
		{"a wrong first byte of padding", block(13, 2, 2, 2)},
		{"a wrong last byte of padding", block(13, 1, 1, 2)},
		{"letters for padding", func(l byte) []byte { return block(14, l, 1)(l) }},
	} {
		t.Run(bad.name, func(t *testing.T) {
			w := new(Window)
			wantRefusedAlike(t, ipmi.ErrMalformed, func(l byte) error { return second(opened(c, packetOf(bad.payload(l)), w)) })
			b := packetOf(bad.payload('A'))
			b[len(b)-1] ^= 1
			wantRefusal(t, second(opened(c, b, w)), ErrIntegrity)
			wantOpened(t, c, good, w, sample) // the number was not used up
		})
	}
}

// What was opened and the datagram it came from share no memory.
func TestOpenCopies(t *testing.T) {
	for _, id := range []uint8{0, 2, 3} {
		e := login(t, id)
		p := Packet{SessionID: e.ConsoleID, Sequence: 1, Payload: sample, Authenticated: id != 0}
		if id == 3 {
			p.Encrypted, p.Payload = true, encrypted(e, iv1, whole)
		}
		b := forged(e, p)
		d, err := Decode(b, limit)
		if err != nil {
			t.Fatal(err)
		}
		before := slices.Clone(b)
		for range 2 {
			got, err := e.cipher(t).Open(d.(Packet), new(Window))
			if err != nil || !bytes.Equal(got, sample) {
				t.Errorf("suite %d: opened %q, %v, want %q", id, got, err, sample)
			}
			clear(got)
		}
		if !bytes.Equal(b, before) {
			t.Errorf("suite %d: the datagram changed", id)
		}
	}
}

// Sealing writes nothing past the payload it is given, which may be the start of a longer buffer.
func TestSealLeavesItsInput(t *testing.T) {
	e := login(t, 3)
	b := append(slices.Clone(sample), make([]byte, 64)...)
	before := slices.Clone(b)
	sealed, err := e.cipher(t).Seal(Packet{SessionID: e.ConsoleID, Sequence: 1, Payload: b[:len(sample)]}, [16]byte{1})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b, before) {
		t.Error("the buffer changed")
	}
	wantOpened(t, e.cipher(t), sealed, new(Window), sample)
}

// The same inputs seal to the same bytes, a vector of zeros among them, and the package reads no randomness and no clock
// that could make it otherwise.
func TestSealIsDeterministic(t *testing.T) {
	e := login(t, 3)
	p := Packet{SessionID: e.ConsoleID, Sequence: 1, Payload: sample}
	want := forged(e, Packet{SessionID: e.ConsoleID, Sequence: 1, Encrypted: true, Authenticated: true,
		Payload: encrypted(e, [16]byte{}, whole)})
	for range 2 {
		if b, err := e.cipher(t).Seal(p, [16]byte{}); err != nil || !bytes.Equal(b, want) {
			t.Fatalf("sealed %x, %v, want %x", b, err, want)
		}
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, i := range f.Imports {
			if slices.Contains([]string{`"crypto/rand"`, `"math/rand"`, `"math/rand/v2"`, `"time"`}, i.Path.Value) {
				t.Errorf("%s imports %s", name, i.Path.Value)
			}
		}
	}
}

func TestWindow(t *testing.T) {
	type step struct {
		sequence uint32
		taken    bool
	}
	through := func(from, to uint32) (all []step) { // each number in order, then each again
		for n := from; n <= to; n++ {
			all = append(all, step{n, true})
		}
		for n := from; n <= to; n++ {
			all = append(all, step{n, false})
		}
		return all
	}
	for _, c := range []struct {
		name  string
		steps []step
	}{
		{"the first number starts the window, whatever it is",
			[]step{{1000, true}, {1000, false}, {1016, false}, {983, false}, {984, true}, {1015, true}}},
		{"but zero", []step{{0, false}, {1, true}, {1, false}, {0, false}}},
		{"15 ahead and no further", []step{{15, true}, {31, false}, {30, true}, {46, false}, {45, true}}},
		{"16 behind and no further",
			[]step{{3, true}, {18, true}, {33, true}, {16, false}, {17, true}, {17, false}, {32, true}}},
		{"in order, then replayed", through(1, 40)},
		{"a late number does not move the window",
			[]step{{10, true}, {2, true}, {25, true}, {26, true}, {9, false}, {11, true}}},
		{"the numbers skipped are open and the ones behind them stay taken",
			[]step{{1, true}, {3, true}, {6, true}, {1, false}, {3, false}, {6, false}, {2, true}, {4, true}, {5, true},
				{2, false}, {4, false}, {5, false}}},
		{"a refused number leaves the window where it was", []step{{5, true}, {21, false}, {4, true}, {20, true}, {3, false}}},
		{"numbers wrap past zero",
			[]step{{0xfffffffd, true}, {0, false}, {13, false}, {12, true}, {0xfffffffb, false}, {0xfffffffc, true},
				{0xfffffffe, true}, {0xfffffffe, false}, {0, false}, {1, true}, {1, false}, {12, false}}},
		{"numbers are behind past zero",
			[]step{{2, true}, {0, false}, {0xffffffff, true}, {0xfffffff1, false}, {0xfffffff2, true}, {17, true}}},
	} {
		for _, id := range []uint8{1, 17} {
			t.Run(fmt.Sprintf("%s under suite %d", c.name, id), func(t *testing.T) {
				e := login(t, id)
				cipher, w := e.cipher(t), Window{}
				for i, s := range c.steps {
					p := Packet{SessionID: e.ConsoleID, Sequence: s.sequence, Payload: sample}
					if id == 17 {
						p.Encrypted, p.Authenticated, p.Payload = true, true, encrypted(e, iv1, whole)
					}
					b := forged(e, p)
					if !s.taken {
						if id == 17 {
							b[len(b)-1] ^= 1 // a number is refused before its code is looked at
						}
						if wantRefusal(t, second(opened(cipher, b, &w)), ErrSequence); t.Failed() {
							t.Fatalf("step %d: number %#x was not refused", i, s.sequence)
						}
						continue
					}
					if id == 17 {
						bad := slices.Clone(b)
						bad[len(bad)-1] ^= 1
						wantRefusal(t, second(opened(cipher, bad, &w)), ErrIntegrity) // and it does not use the number up
					}
					if wantOpened(t, cipher, b, &w, sample); t.Failed() {
						t.Fatalf("step %d: number %#x was not taken", i, s.sequence)
					}
				}
			})
		}
	}
}

// FuzzWindow opens packets of any numbers, some with a bad code, and a number is taken exactly as a plain set of the numbers
// that were taken says: once at most, 15 above the highest or 16 below it, never zero, and not by a packet that was refused.
// Each operation is five bytes: its flags (1 a bad code, 2 a number relative to the highest taken) and a number.
func FuzzWindow(f *testing.F) {
	seed := func(steps ...[2]uint32) (ops []byte) { // each a number and whether its code is bad
		for _, s := range steps {
			ops = binary.BigEndian.AppendUint32(append(ops, byte(s[1])), s[0])
		}
		return ops
	}
	f.Add(seed([2]uint32{1000}, [2]uint32{1000}, [2]uint32{1016}, [2]uint32{983}, [2]uint32{984}, [2]uint32{1015}))
	f.Add(seed([2]uint32{0}, [2]uint32{1}, [2]uint32{1}, [2]uint32{0}))
	f.Add(seed([2]uint32{15}, [2]uint32{31}, [2]uint32{30}, [2]uint32{46}, [2]uint32{45}))
	f.Add(seed([2]uint32{3}, [2]uint32{18}, [2]uint32{33}, [2]uint32{16}, [2]uint32{17}, [2]uint32{17}, [2]uint32{32}))
	f.Add(seed([2]uint32{5}, [2]uint32{21, 1}, [2]uint32{4}, [2]uint32{20, 1}, [2]uint32{20}, [2]uint32{3}))
	f.Add(seed([2]uint32{0xfffffffd}, [2]uint32{0}, [2]uint32{13}, [2]uint32{12}, [2]uint32{0xfffffffb},
		[2]uint32{0xfffffffc}, [2]uint32{0xfffffffe}, [2]uint32{1}, [2]uint32{1}, [2]uint32{12}))
	f.Add(seed([2]uint32{2}, [2]uint32{0}, [2]uint32{0xffffffff}, [2]uint32{0xfffffff1}, [2]uint32{0xfffffff2}, [2]uint32{17}))
	e := login(f, 17)
	c := e.cipher(f)
	f.Fuzz(func(t *testing.T, ops []byte) {
		var (
			w       Window
			started bool
			highest uint32
			taken   = map[uint32]bool{}
		)
		for i := 0; i+5 <= len(ops) && i < 5*200; i += 5 {
			n := binary.BigEndian.Uint32(ops[i+1:])
			if ops[i]&2 != 0 {
				n += highest
			}
			ahead, behind := n-highest, highest-n
			want := n != 0 && (!started || ahead >= 1 && ahead <= 15 || behind >= 1 && behind <= 16 && !taken[n])
			p := Packet{SessionID: e.ConsoleID, Sequence: n, Payload: encrypted(e, iv1, whole)}
			p.Encrypted, p.Authenticated = true, true
			b := forged(e, p)
			bad := ops[i]&1 != 0
			if bad {
				b[len(b)-1] ^= 1
			}
			got, err := opened(c, b, &w)
			switch {
			case want && !bad && (err != nil || !bytes.Equal(got, sample)):
				t.Fatalf("op %d: number %#x was not taken, %v", i/5, n, err)
			case (!want || bad) && err == nil:
				t.Fatalf("op %d: number %#x was taken, bad code %v, highest %#x", i/5, n, bad, highest)
			case want && bad && !errors.Is(err, ErrIntegrity):
				t.Fatalf("op %d: number %#x with a bad code is refused as %v", i/5, n, err)
			}
			if err == nil {
				taken[n] = true
				if !started || ahead <= 15 {
					highest = n
				}
				started = true
			}
		}
	})
}

// A packet that is refused neither starts a window nor moves one, however good its number.
func TestRefusedPacketsLeaveTheWindow(t *testing.T) {
	e := login(t, 3)
	c := e.cipher(t)
	for _, bad := range []struct {
		name   string
		change func(p *Packet)
		flip   byte
		want   error
	}{
		{"a wrong code", func(*Packet) {}, 1, ErrIntegrity},
		{"wrong padding", func(p *Packet) { p.Payload = encrypted(e, iv1, append(slices.Clone(sample), 0xff)) },
			0, ipmi.ErrMalformed},
		{"no protection", func(p *Packet) { p.Encrypted, p.Authenticated = false, false }, 0, ErrProtection},
	} {
		t.Run(bad.name, func(t *testing.T) {
			w := new(Window)
			at := func(sequence uint32) Packet {
				return Packet{SessionID: e.ConsoleID, Sequence: sequence, Encrypted: true, Authenticated: true,
					Payload: encrypted(e, iv1, whole)}
			}
			refused := func(sequence uint32) {
				p := at(sequence)
				bad.change(&p)
				b := forged(e, p)
				b[len(b)-1] ^= bad.flip
				wantRefusal(t, second(opened(c, b, w)), bad.want)
			}
			refused(5000)
			wantOpened(t, c, forged(e, at(7)), w, sample)
			refused(20)
			wantOpened(t, c, forged(e, at(8)), w, sample)
			wantRefusal(t, second(opened(c, forged(e, at(24)), w)), ErrSequence)
		})
	}
}

func TestSequenceRefusals(t *testing.T) {
	e := login(t, 1)
	c := e.cipher(t)
	at := func(sequence uint32, fill byte) []byte {
		payload, _ := fifteen(fill)
		return forged(e, Packet{SessionID: e.ConsoleID, Sequence: sequence, Payload: payload})
	}
	w := new(Window)
	start, _ := fifteen('A')
	wantOpened(t, c, at(1000, 'A'), w, start)
	wantRefusedAlike(t, ErrSequence, func(fill byte) error { return second(opened(c, at(1000, fill), w)) })
	wantRefusedAlike(t, ErrSequence, func(fill byte) error { return second(opened(c, at(2000+uint32(fill), fill), w)) })
	wantRefusedAlike(t, ErrSequence, func(fill byte) error { return second(opened(c, at(0, fill), w)) })
	wantRefusedAlike(t, ErrSequence, func(fill byte) error { return second(opened(c, at(1, fill), nil)) })
}

func TestSealBounds(t *testing.T) {
	plain, signed, aesd := login(t, 1).cipher(t), login(t, 2).cipher(t), login(t, 3).cipher(t)
	good := Packet{SessionID: 1, Sequence: 1, Payload: sample}
	for _, c := range []struct {
		name   string
		cipher Cipher
		change func(*Packet)
		ok     bool
	}{
		{"an IPMI message", aesd, func(p *Packet) {}, true},
		{"a console payload", aesd, func(p *Packet) { p.Type = PayloadSOL }, true},
		{"the longest payload", plain, func(p *Packet) { p.Payload = make([]byte, 65491) }, true},
		{"a payload too long for a datagram", plain, func(p *Packet) { p.Payload = make([]byte, 65492) }, false},
		{"the longest authenticated payload", signed, func(p *Packet) { p.Payload = make([]byte, 65474) }, true},
		{"a payload too long once authenticated", signed, func(p *Packet) { p.Payload = make([]byte, 65475) }, false},
		{"the longest encrypted payload", aesd, func(p *Packet) { p.Payload = make([]byte, 65455) }, true},
		{"a payload too long once encrypted", aesd, func(p *Packet) { p.Payload = make([]byte, 65456) }, false},
		{"a packet marked encrypted", aesd, func(p *Packet) { p.Encrypted = true }, false},
		{"a packet marked authenticated", aesd, func(p *Packet) { p.Authenticated = true }, false},
		{"a packet that says what a code covers", aesd, func(p *Packet) { p.Signed = []byte{0} }, false},
		{"a packet with a code", aesd, func(p *Packet) { p.Code = []byte{0} }, false},
		{"no session id", aesd, func(p *Packet) { p.SessionID = 0 }, false},
		{"no sequence number", aesd, func(p *Packet) { p.Sequence = 0 }, false},
		{"no payload", aesd, func(p *Packet) { p.Payload = nil }, false},
		{"a message that opens a session", aesd, func(p *Packet) { p.Type = PayloadRAKP1 }, false},
		{"a payload type not served", aesd, func(p *Packet) { p.Type = 0x02 }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := good
			c.change(&p)
			if !c.ok {
				wantRefusedAlike(t, ipmi.ErrValue, func(fill byte) error {
					p.Payload = bytes.Repeat([]byte{fill}, len(p.Payload))
					return second(c.cipher.Seal(p, [16]byte{fill}))
				})
				return
			}
			b, err := c.cipher.Seal(p, [16]byte{})
			if err != nil {
				t.Fatal(err)
			}
			d, err := Decode(b, len(b))
			if err != nil {
				t.Fatal(err)
			}
			got, err := c.cipher.Open(d.(Packet), new(Window))
			if err != nil || !bytes.Equal(got, p.Payload) || d.(Packet).Type != p.Type {
				t.Errorf("it does not open again as it was: type %#x, %d bytes, %v", d.(Packet).Type, len(got), err)
			}
		})
	}
}
