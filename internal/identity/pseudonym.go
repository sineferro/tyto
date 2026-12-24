// SPDX-License-Identifier: BSD-3-Clause

package identity

import (
	"bytes"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net/netip"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Original is one collected value: its class, its text as written, and what its rule says of it.
type Original struct {
	Class  Class
	Value  string
	Prefix string // a literal prefix the pseudonym keeps
	Domain bool   // a name that is a domain whole
	Number bool   // a serial written as a JSON number, whose pseudonym is one too
	Shaped bool   // a name drawn in its own shape, letter for letter and digit for digit, as a serial is
	Image  bool   // a shaped name that is an image's name or path, whose file extension is kept
}

// Options are a run's rendering choices.
type Options struct {
	ReplaceOUI bool          // a MAC's OUI becomes 02:5A:5A
	TimeShift  time.Duration // added to every timestamp
	// Reported says whether the residual scan would report a text; a serial or session pseudonym it would
	// report is drawn again.
	Reported func(string) bool
	// Taken says whether a pseudonym of class c, in lower case, is held elsewhere, as another replica's; one that
	// is is drawn again.
	Taken func(c Class, p string) bool
	// WholeMAC draws a MAC's 24 bits after its OUI, with no marker byte, so draws under different keys rarely meet.
	WholeMAC bool
}

var (
	// ErrIPv4Full is the refusal of more distinct IPv4 addresses than the reserved networks hold.
	ErrIPv4Full = errors.New("identity: more IPv4 addresses than the reserved networks hold")
	// ErrExhausted is the refusal of values that leave too few unused pseudonyms to draw.
	ErrExhausted = errors.New("identity: no unused pseudonym")
)

// MaxIPv4 is the most distinct IPv4 addresses the two reserved networks hold.
const MaxIPv4 = 508

const (
	// maxRedraws bounds the draws of one value, so a class that cannot give another pseudonym ends in an error.
	maxRedraws = 1 << 16
	// maxTotalRedraws bounds the redraws of a run, so values crafted to collide cannot make it slow.
	maxTotalRedraws = 1 << 20
	// plainDraws is the draws a serial gets in its own shape before it takes letters the scan never reports.
	plainDraws = 8
)

const hexDigit = "0123456789abcdef"

type stream struct {
	key, m []byte
	block  uint32
	buf    []byte
	pos    int
}

// newStream is the draw stream of fields, the n-th redraw. Each field is written as its length in decimal, a
// colon and its bytes, so no two lists of fields share a message.
func newStream(key []byte, n int, fields ...string) *stream {
	if n > 0 {
		fields = append(fields, strconv.Itoa(n))
	}
	return &stream{key: key, m: Message(fields...)}
}

// Message is fields length-prefixed, the form every keyed hash here takes.
func Message(fields ...string) []byte {
	var m []byte
	for _, f := range fields {
		m = strconv.AppendInt(m, int64(len(f)), 10)
		m = append(append(m, ':'), f...)
	}
	return m
}

func (s *stream) next() byte {
	if s.pos == len(s.buf) {
		h := hmac.New(sha256.New, s.key)
		h.Write(s.m)
		var i [4]byte
		binary.BigEndian.PutUint32(i[:], s.block)
		h.Write(i[:])
		s.block++
		s.buf, s.pos = h.Sum(s.buf[:0]), 0
	}
	b := s.buf[s.pos]
	s.pos++
	return b
}

// intn is a draw from 0 to k-1 by rejection sampling, so every value is as likely as another.
func (s *stream) intn(k byte) byte {
	limit := 256 - 256%int(k)
	for {
		if b := s.next(); int(b) < limit {
			return b % k
		}
	}
}

func hexVal(c byte) byte {
	if c >= 'a' {
		return c - 'a' + 10
	}
	return c - '0'
}

func (s *stream) bytes(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = s.next()
	}
	return b
}

type ck struct {
	class Class
	canon string
	flag  bool // the original's Domain, or its Number
}

type drawer struct {
	key       []byte
	o         Options
	originals map[string]bool
	macs      map[string]bool
	taken     map[Class]map[string]bool
	memo      map[ck]string
	used4     [2]int
	cap4      [2]int // addresses of each reserved network no original holds
	net6      map[[8]byte][8]byte
	redraws   int
}

var errNotOfClass = errors.New("identity: not a value of its class")

// reservedNet is the reserved network an IPv4 address is in, or -1.
func reservedNet(a netip.Addr) int {
	b := a.As4()
	for i, n := range reserved4 {
		if b[0] == n[0] && b[1] == n[1] && b[2] == n[2] {
			return i
		}
	}
	return -1
}

// Pseudonyms draws each value's pseudonym under key, in the order given, which is collection order, and
// writes each in its value's own notation.
func Pseudonyms(key []byte, values []Original, o Options) ([]string, error) {
	d := &drawer{key: key, o: o, originals: map[string]bool{}, macs: map[string]bool{},
		taken: map[Class]map[string]bool{}, memo: map[ck]string{}, net6: map[[8]byte][8]byte{}, cap4: [2]int{254, 254}}
	v4 := map[netip.Addr]bool{}
	for _, v := range values {
		d.originals[strings.ToLower(v.Value)] = true
		switch v.Class {
		case MAC, UUID:
			d.originals[Hex(v.Value)] = true
			if v.Class == MAC {
				d.macs[Hex(v.Value)] = true
			}
		case IP:
			if a, _, _, ok := ParseAddr(v.Value); ok && a.Is4() && !Kept(a) && a.As4()[3] != 0 && a.As4()[3] != 255 {
				if !v4[a] {
					if n := reservedNet(a); n >= 0 {
						d.cap4[n]--
					}
				}
				v4[a] = true
			}
		}
	}
	if len(v4) > d.cap4[0]+d.cap4[1] {
		return nil, ErrIPv4Full
	}
	out := make([]string, len(values))
	for i, v := range values {
		p, err := d.render(v)
		if err != nil {
			return nil, err
		}
		out[i] = p
	}
	return out, nil
}

// Hex is the hex digits of s in lower case, all else dropped.
func Hex(s string) string {
	var b strings.Builder
	for i := range len(s) {
		if c := s[i]; c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' {
			b.WriteByte(c | 0x20)
		}
	}
	return b.String()
}

func (d *drawer) render(v Original) (string, error) {
	if !v.Class.Known() {
		return "", errUnknownClass
	}
	return v.Class.info().draw(d, v)
}

// unique draws a pseudonym for k, drawing again while it equals a collected original or an earlier
// pseudonym of the class, and remembers it.
func (d *drawer) unique(c Class, k ck, gen func(n int) string) (string, error) {
	if p, ok := d.memo[k]; ok {
		return p, nil
	}
	if d.taken[c] == nil {
		d.taken[c] = map[string]bool{}
	}
	// A number cannot take the scan-proof form, which has no digits.
	shaped := (c == Serial || c == Session) && d.o.Reported != nil && !k.flag
	for n := range maxRedraws {
		p := gen(n)
		low := strings.ToLower(p)
		if d.originals[low] || d.taken[c][low] || shaped && d.o.Reported(p) || d.o.Taken != nil && d.o.Taken(c, low) {
			if d.redraws++; d.redraws > maxTotalRedraws {
				break
			}
			continue
		}
		d.taken[c][low] = true
		d.memo[k] = p
		return p, nil
	}
	return "", ErrExhausted
}

// imageExt is an image's file extension, its dot included: one to five letters and digits after the last dot of the
// last path segment; empty for none.
func imageExt(v string) string {
	base := v[strings.LastIndexByte(v, '/')+1:]
	i := strings.LastIndexByte(base, '.')
	if i < 0 || len(base)-i > 6 || len(base)-i < 2 {
		return ""
	}
	for _, c := range []byte(base[i+1:]) {
		if c < '0' || c > '9' && c < 'A' || c > 'Z' && c < 'a' || c > 'z' {
			return ""
		}
	}
	return base[i:]
}

// hexRun says whether v is 32 or more hex digits and nothing else.
func hexRun(v string) bool {
	if len(v) < 32 {
		return false
	}
	for i := range len(v) {
		if !isHexByte(v[i]) {
			return false
		}
	}
	return true
}

// markedHex renders a hex run or a session value as the scan knows for a pseudonym: its length, all hex and 5a5a5a5a
// first. A session is lower case. In a hex run each letter takes the case of the original's character at its place,
// and a digit's place takes the case the original's letters all share, lower case when they differ or there are none.
func markedHex(key []byte, v Original, n int) string {
	s := newStream(key, n, string(v.Class), v.Value)
	upper := strings.ToLower(v.Value) != v.Value && strings.ToUpper(v.Value) == v.Value
	b := []byte("5a5a5a5a")
	for len(b) < len(v.Value) {
		b = append(b, hexDigit[s.intn(16)])
	}
	b = b[:len(v.Value)]
	if v.Class == Session {
		return string(b)
	}
	for i, c := range b {
		if o := v.Value[i]; c >= 'a' && (o >= 'A' && o <= 'Z' || upper && (o < 'a' || o > 'z')) {
			b[i] = c - 'a' + 'A'
		}
	}
	return string(b)
}

func hex8(s *stream) string {
	b := make([]byte, 8)
	for i := range b {
		b[i] = hexDigit[s.intn(16)]
	}
	return string(b)
}

func isHexByte(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

func isHexPairRun(v string) bool {
	if len(v) < 8*3-1 || (len(v)+1)%3 != 0 {
		return false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		if i%3 == 2 {
			if c != ':' && c != '-' {
				return false
			}
		} else if !isHexByte(c) {
			return false
		}
	}
	return true
}

// serial renders a serial or session value: each letter by an ASCII letter of its case, each digit by an ASCII
// digit, the first nonzero digit by a nonzero one, each other rune beyond ASCII and each byte that is not UTF-8
// by a lower-case ASCII letter, all else kept. From the plainDraws-th redraw on, but for a number, digits too
// become letters, and letters are drawn from g to z, so no hex, address, run or mail shape is left for the scan.
func serial(key []byte, v Original, n int) string {
	s := newStream(key, n, string(v.Class), v.Prefix, v.Value)
	if isHexPairRun(v.Value) {
		b := []byte(v.Value)
		lower := strings.ContainsAny(v.Value, "abcdef")
		for i := 0; i < len(b); i += 3 {
			b[i] = 'G' + s.intn(20)
			b[i+1] = hexDigit[s.intn(16)]
			if lower {
				b[i] += 'a' - 'A'
			} else if b[i+1] >= 'a' {
				b[i+1] -= 'a' - 'A'
			}
		}
		return string(b)
	}
	start := 0
	if v.Prefix != "" && strings.HasPrefix(v.Value, v.Prefix) {
		start = len(v.Prefix)
	}
	hard := n >= plainDraws && !v.Number
	letter := func(base byte) byte {
		if hard {
			return base + 6 + s.intn(20)
		}
		return base + s.intn(26)
	}
	b := []byte(v.Value[:start])
	value, exponent := v.Value, ""
	if v.Number {
		if i := strings.IndexAny(value, "eE"); i >= 0 {
			value, exponent = value[:i], value[i:]
		}
	}
	leading := true
	for rest := value[start:]; rest != ""; {
		r, size := utf8.DecodeRuneInString(rest)
		switch {
		case r == utf8.RuneError && size <= 1, r >= utf8.RuneSelf && !unicode.IsUpper(r) && !unicode.IsDigit(r):
			b = append(b, letter('a'))
		case unicode.IsUpper(r):
			b = append(b, letter('A'))
		case unicode.IsLetter(r), hard && unicode.IsDigit(r):
			b = append(b, letter('a'))
		case unicode.IsDigit(r) && leading && r != '0':
			b = append(b, '1'+s.intn(9))
		case unicode.IsDigit(r):
			b = append(b, '0'+s.intn(10))
		case hard && r == '@':
			b = append(b, '-')
		default:
			b = append(b, rest[:size]...)
		}
		leading = leading && !unicode.IsDigit(r)
		rest = rest[size:]
	}
	return string(b) + exponent
}

func boolByte(b bool) byte {
	if b {
		return 1
	}
	return 0
}

// upperStyle says whether a notation is written in upper case: it has letters, and none is lower case.
func upperStyle(v string) bool {
	return strings.ContainsAny(v, "ABCDEF") && !strings.ContainsAny(v, "abcdef")
}

// writeHex writes digits in v's notation and case.
func writeHex(v, digits string) string {
	if upperStyle(v) {
		digits = strings.ToUpper(digits)
	}
	b := []byte(v)
	k := 0
	for i, c := range b {
		if c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' {
			b[i] = digits[k]
			k++
		}
	}
	return string(b)
}

func (d *drawer) hex(v Original) (string, error) {
	canon := Hex(v.Value)
	want := 12
	if v.Class == UUID {
		want = 32
	}
	if len(canon) != want {
		return "", errNotOfClass
	}
	if strings.Trim(canon, "0") == "" || strings.Trim(canon, "f") == "" {
		return v.Value, nil
	}
	core, err := d.hexCore(v.Class, canon)
	if err != nil {
		return "", err
	}
	return writeHex(v.Value, core), nil
}

func (d *drawer) hexCore(c Class, canon string) (string, error) {
	return d.unique(c, ck{c, canon, false}, func(n int) string {
		s := newStream(d.key, n, string(c), canon)
		if c == MAC {
			oui := canon[:6]
			if d.o.ReplaceOUI {
				oui = "025a5a"
			}
			b := []byte(oui + "5a0000")
			first := 8
			if d.o.WholeMAC {
				first = 6
			}
			for i := first; i < 12; i++ {
				b[i] = hexDigit[s.intn(16)]
			}
			return string(b)
		}
		b := []byte("5a5a5a5a" + strings.Repeat("0", 24))
		for i := 8; i < 32; i++ {
			b[i] = hexDigit[s.intn(16)]
		}
		b[12] = canon[12]
		nibble := hexVal(canon[16])&0xc | s.intn(4)
		b[16] = hexDigit[nibble]
		return string(b)
	})
}

// ParseAddr reads an address with no zone and an optional prefix length: a slash and one to three ASCII digits,
// at most the address's bits. It returns the address with an IPv4-mapped one unmapped, the suffix as written,
// and whether it was mapped. Every reader of addresses takes this one, so none can accept what another refuses.
func ParseAddr(v string) (a netip.Addr, suffix string, mapped, ok bool) {
	text := v
	if i := strings.LastIndexByte(v, '/'); i >= 0 {
		text, suffix = v[:i], v[i:]
		digits := suffix[1:]
		if digits == "" || len(digits) > 3 || strings.Trim(digits, "0123456789") != "" {
			return netip.Addr{}, "", false, false
		}
	}
	a, err := netip.ParseAddr(text)
	if err != nil || a.Zone() != "" {
		return netip.Addr{}, "", false, false
	}
	if suffix != "" {
		if bits, _ := strconv.Atoi(suffix[1:]); bits > a.BitLen() {
			return netip.Addr{}, "", false, false
		}
	}
	return a.Unmap(), suffix, a.Is4In6(), true
}

// Kept says whether an address is none anyone is identified by: the unspecified, loopback, broadcast and multicast
// addresses, and a mask.
func Kept(a netip.Addr) bool {
	if a.IsUnspecified() || a.IsLoopback() || a.IsMulticast() {
		return true
	}
	if a.Is4() {
		b := a.As4()
		m := uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
		return m == 0xffffffff || ^m&(^m+1) == 0
	}
	return false
}

var reserved4 = [2][3]byte{{192, 0, 2}, {198, 51, 100}}

func (d *drawer) ip(v Original) (string, error) {
	orig, suffix, mapped, ok := ParseAddr(v.Value)
	if !ok {
		return "", errNotOfClass
	}
	if Kept(orig) {
		return v.Value, nil
	}
	var p netip.Addr
	var err error
	if orig.Is4() {
		p, err = d.ip4(orig)
	} else {
		p, err = d.ip6(orig)
	}
	if err != nil {
		return "", err
	}
	if mapped {
		return netip.AddrFrom16(p.As16()).String() + suffix, nil
	}
	return p.String() + suffix, nil
}

func (d *drawer) ip4(a netip.Addr) (netip.Addr, error) {
	k := ck{IP, a.String(), false}
	if s, ok := d.memo[k]; ok {
		return netip.MustParseAddr(s), nil
	}
	b := a.As4()
	net := int(newStream(d.key, 0, "ipnet", fmt.Sprintf("%d.%d.%d", b[0], b[1], b[2])).intn(2))
	build := func(net int, last byte) netip.Addr {
		return netip.AddrFrom4([4]byte{reserved4[net][0], reserved4[net][1], reserved4[net][2], last})
	}
	if b[3] == 0 || b[3] == 255 {
		d.memo[k] = build(net, b[3]).String()
		return build(net, b[3]), nil
	}
	if d.used4[net] >= d.cap4[net] {
		net = 1 - net
	}
	if d.used4[net] >= d.cap4[net] {
		return netip.Addr{}, ErrIPv4Full
	}
	p, err := d.unique(IP, k, func(n int) string {
		return build(net, 1+newStream(d.key, n, string(IP), a.String()).intn(254)).String()
	})
	if err != nil {
		return netip.Addr{}, err
	}
	d.used4[net]++
	return netip.MustParseAddr(p), nil
}

func (d *drawer) ip6(a netip.Addr) (netip.Addr, error) {
	k := ck{IP, a.String(), false}
	if s, ok := d.memo[k]; ok {
		return netip.MustParseAddr(s), nil
	}
	b := a.As16()
	var net [8]byte
	copy(net[:], b[:8])
	pre, ok := d.net6[net]
	if !ok {
		s := newStream(d.key, 0, "ipnet6", string(net[:]))
		bits := s.bytes(4)
		pre = [8]byte{0x20, 0x01, 0x0d, 0xb8, bits[0] & 0x7f, bits[1], bits[2], bits[3]}
		d.net6[net] = pre
	}
	eui := b[11] == 0xff && b[12] == 0xfe
	var mac string
	if eui {
		m := []byte{b[8] ^ 0x02, b[9], b[10], b[13], b[14], b[15]}
		mac = hexString(m)
		eui = d.macs[mac]
	}
	p, err := d.unique(IP, k, func(n int) string {
		var out [16]byte
		copy(out[:], pre[:])
		copy(out[8:], newStream(d.key, n, string(IP), a.String()).bytes(8))
		return netip.AddrFrom16(out).String()
	})
	if err != nil {
		return netip.Addr{}, err
	}
	if !eui {
		return netip.MustParseAddr(p), nil
	}
	core, err := d.hexCore(MAC, mac)
	if err != nil {
		return netip.Addr{}, err
	}
	m := make([]byte, 6)
	for i := range m {
		m[i] = hexVal(core[2*i])<<4 | hexVal(core[2*i+1])
	}
	out := netip.MustParseAddr(p).As16()
	copy(out[8:], []byte{m[0] ^ 0x02, m[1], m[2], 0xff, 0xfe, m[3], m[4], m[5]})
	built := netip.AddrFrom16(out)
	d.memo[k] = built.String()
	return built, nil
}

func hexString(b []byte) string {
	out := make([]byte, 0, 2*len(b))
	for _, c := range b {
		out = append(out, hexDigit[c>>4], hexDigit[c&15])
	}
	return string(out)
}

func (d *drawer) domain(rest string) string {
	return "dom-" + hex8(newStream(d.key, 0, "domain", rest)) + ".invalid"
}

func (d *drawer) name(v Original) (string, error) {
	canon := strings.ToLower(v.Value)
	dot := strings.HasSuffix(canon, ".")
	canon = strings.TrimSuffix(canon, ".")
	if canon == "" {
		return "", errNotOfClass
	}
	if v.Domain {
		return d.domain(canon) + strings.Repeat(".", int(boolByte(dot))), nil
	}
	p, err := d.unique(Name, ck{Name, canon, false}, func(n int) string {
		host := hex8(newStream(d.key, n, string(Name), canon))
		if local, dom, ok := strings.Cut(canon, "@"); ok && local != "" {
			return "user-" + host + "@" + d.domain(dom)
		}
		if _, rest, ok := strings.Cut(canon, "."); ok {
			return "host-" + host + "." + d.domain(rest)
		}
		return "host-" + host
	})
	if err != nil {
		return "", err
	}
	return p + strings.Repeat(".", int(boolByte(dot))), nil
}

// shift is a timestamp moved by the shift in its own form: RFC 3339, a date alone, or an epoch number of seconds or
// milliseconds. Any other form, or a time the shift moves past the years RFC 3339 writes, is kept as it was.
func (d *drawer) shift(o Original) string {
	v := o.Value
	if d.o.TimeShift == 0 {
		return v
	}
	inRange := func(t time.Time) bool { return t.Year() >= 0 && t.Year() <= 9999 }
	if o.Number {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 || len(v) != 10 && len(v) != 13 {
			return v
		}
		// Ten digits are seconds and thirteen milliseconds of this era; a shift out of that width keeps the value.
		m := n + int64(d.o.TimeShift/time.Second)
		if len(v) == 13 {
			m = n + d.o.TimeShift.Milliseconds()
		}
		if m >= 0 && len(strconv.FormatInt(m, 10)) == len(v) {
			return strconv.FormatInt(m, 10)
		}
		return v
	}
	if t, err := time.Parse(time.DateOnly, v); err == nil {
		if t = t.Add(d.o.TimeShift); inRange(t) {
			return t.Format(time.DateOnly)
		}
		return v
	}
	t, err := time.Parse(time.RFC3339Nano, v)
	if err != nil || !inRange(t.Add(d.o.TimeShift)) {
		return v
	}
	layout := "2006-01-02T15:04:05"
	if i := strings.IndexByte(v, '.'); i >= 0 {
		frac := 0
		for j := i + 1; j < len(v) && v[j] >= '0' && v[j] <= '9'; j++ {
			frac++
		}
		layout += "." + strings.Repeat("0", frac)
	}
	if strings.HasSuffix(v, "Z") {
		layout += "Z07:00"
	} else {
		layout += "-07:00"
	}
	return t.Add(d.o.TimeShift).Format(layout)
}

var oidCommonName = asn1.ObjectIdentifier{2, 5, 4, 3}

func (d *drawer) cert(v Original) (string, error) {
	block, _ := pem.Decode([]byte(v.Value))
	if block == nil || block.Type != "CERTIFICATE" {
		return "", errNotOfClass
	}
	orig, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return "", errNotOfClass
	}
	if p, ok := d.memo[ck{Cert, string(block.Bytes), false}]; ok {
		return p, nil
	}
	dn := func(raw []byte) ([]byte, error) {
		var seq pkix.RDNSequence
		if _, err := asn1.Unmarshal(raw, &seq); err != nil {
			return nil, errNotOfClass
		}
		for _, rdn := range seq {
			for i, atv := range rdn {
				s, ok := atv.Value.(string)
				if !ok || len(s) <= 2 {
					continue
				}
				p, err := d.name(Original{Class: Name, Value: s})
				if err != nil {
					return nil, err
				}
				if atv.Type.Equal(oidCommonName) && !strings.Contains(s, ".") {
					p += ".invalid"
				}
				rdn[i].Value = p
			}
		}
		return asn1.Marshal(seq)
	}
	subject, err := dn(orig.RawSubject)
	if err != nil {
		return "", err
	}
	issuer := subject
	if !bytes.Equal(orig.RawIssuer, orig.RawSubject) {
		if issuer, err = dn(orig.RawIssuer); err != nil {
			return "", err
		}
	}
	s := newStream(d.key, 0, string(Cert), string(block.Bytes))
	priv := ed25519.NewKeyFromSeed(s.bytes(ed25519.SeedSize))
	parentKey := priv
	if !bytes.Equal(issuer, subject) {
		parentKey = ed25519.NewKeyFromSeed(s.bytes(ed25519.SeedSize))
	}
	serialBytes := s.bytes(8)
	serialBytes[0] &= 0x7f
	tpl := &x509.Certificate{
		SerialNumber: new(big.Int).SetBytes(serialBytes), RawSubject: subject,
		NotBefore: orig.NotBefore, NotAfter: orig.NotAfter,
	}
	for _, n := range orig.DNSNames {
		if strings.Trim(n, ".") == "" {
			continue
		}
		p, err := d.name(Original{Class: Name, Value: n})
		if err != nil {
			return "", err
		}
		tpl.DNSNames = append(tpl.DNSNames, p)
	}
	for _, ip := range orig.IPAddresses {
		a, ok := netip.AddrFromSlice(ip)
		if !ok {
			continue
		}
		p, err := d.ip(Original{Class: IP, Value: a.Unmap().String()})
		if err != nil {
			return "", err
		}
		tpl.IPAddresses = append(tpl.IPAddresses, netip.MustParseAddr(p).AsSlice())
	}
	parent := tpl
	if !bytes.Equal(issuer, subject) {
		parent = &x509.Certificate{SerialNumber: big.NewInt(1), RawSubject: issuer, NotBefore: orig.NotBefore,
			NotAfter: orig.NotAfter}
	}
	der, err := x509.CreateCertificate(nil, tpl, parent, priv.Public(), parentKey)
	if err != nil {
		return "", errNotOfClass
	}
	p := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	d.memo[ck{Cert, string(block.Bytes), false}] = p
	return p, nil
}
