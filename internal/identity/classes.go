// SPDX-License-Identifier: BSD-3-Clause

package identity

import (
	"net/netip"
	"regexp"
	"strings"

	"github.com/sineferro/tyto/internal/credential"
)

// Class is the kind of identifier a value is.
type Class string

// The classes. A class is added by its constant, its entry in the table below, a draw function and the rule data
// that names properties of it. The consumers that decide what to do with each class (the sanitizer's sweep forms
// and printed kinds, a replica's served classes) list them in maps of their own, which tests hold complete.
const (
	Serial    Class = "serial"
	UUID      Class = "uuid"
	MAC       Class = "mac"
	IP        Class = "ip"
	Name      Class = "name"
	Account   Class = "account"
	Cert      Class = "cert"
	Freetext  Class = "freetext"
	Timestamp Class = "timestamp"
	Session   Class = "session"
	Secret    Class = "secret"
)

// The names of the shapes the residual scan finds, which are the matchers of a finding. They are on disk in the
// sanitize report, and the scan names its other matchers itself.
const (
	ShapeMAC  = "mac"
	ShapeIPv4 = "ipv4"
	ShapeIPv6 = "ipv6"
	ShapeUUID = "uuid"
	ShapeHex  = "hex"
)

// Floor is how little of a value is no identifier.
type Floor int

// The floors. The zero floor is the strictest.
const (
	FloorShort       Floor = iota // a placeholder, or under four letters and digits
	FloorPlaceholder              // a placeholder alone: the shape is the class's own
	FloorNone                     // nothing: a secret is never skipped
)

// info is everything the tree knows of a class as a fact of the class. What one consumer does with a class, such as
// which classes the sanitizer prints or a replica serves, is that consumer's own map over Classes. Every field but
// class and draw are optional. A class not in the table has no entry: asking one anything but Known panics, so no
// answer of "no" can stand for a class nobody classified.
type info struct {
	class     Class
	notations func(value string) ([]string, error) // nil: the value alone
	draw      func(d *drawer, v Original) (string, error)
	floor     Floor
	// exempt says a value under four letters and digits is not listed as too short to draw.
	exempt bool
	// carried says an identity map holds the class.
	carried bool
	// shapes are the scan matchers whose findings are of the class, named here since the scan imports this package;
	// shadows says a kept original of the class is also what a scan finding of one of them is.
	shapes  []string
	shadows bool
	// named says an original of the class is a name a person chose: found as a case-folded word, never as a shape.
	named bool
	// twinned says the class's originals are collected twice, by a rule and by the shape scan, as originals that
	// differ in Shaped, of which the rule's wins.
	twinned bool
	// composite says a value of the class is made of other values, so it may hold them; multiline, that it
	// is written on more than one line.
	composite, multiline bool
	// admits says a value is well formed for the class, so collection may take it: nil, always.
	admits func(value string) bool
	// canon keys an original in an identity map, and is the value as written when nil; spelling tells two spellings
	// of a value apart for a replica's draw, and held is the form under which a replica holds a pseudonym, so no
	// other draws it, both lower case when nil. They differ for names and addresses, whose two maps and one draw
	// have kept their own keys.
	canon, spelling, held func(value string) string
	// drawn says a text is a pseudonym of the class, which the scan does not report.
	drawn func(text string) bool
}

// table is the classes, in the order a rule file's vocabulary lists them.
var table = []info{
	{class: Serial, draw: drawSerial, carried: true, shapes: []string{ShapeHex},
		twinned: true, drawn: markedPrefix},
	{class: UUID, notations: hexForms(UUID, uuidForms), draw: drawHex, floor: FloorPlaceholder,
		exempt: true, carried: true, shapes: []string{ShapeUUID}, shadows: true,
		admits: hexAdmits(UUID, uuidForms), canon: Hex, spelling: Hex, held: Hex, drawn: uuidDrawn},
	{class: MAC, notations: hexForms(MAC, macForms), draw: drawHex, floor: FloorPlaceholder, exempt: true,
		carried: true, shapes: []string{ShapeMAC}, shadows: true,
		admits: hexAdmits(MAC, macForms), canon: Hex, spelling: Hex, held: Hex, drawn: macDrawn},
	{class: IP, draw: drawIP, floor: FloorPlaceholder, carried: true,
		shapes: []string{ShapeIPv4, ShapeIPv6}, shadows: true, admits: addressAdmits,
		spelling: func(v string) string { return v }, held: heldAddress, drawn: drawnText},
	{class: Name, draw: drawName, carried: true, named: true, canon: nameCanon,
		drawn: drawnName},
	{class: Account, draw: drawAccount, carried: true, named: true},
	{class: Cert, notations: certNotations, draw: drawCert, exempt: true, multiline: true},
	{class: Freetext, draw: drawFree, exempt: true, composite: true},
	{class: Timestamp, draw: drawTimestamp, exempt: true},
	{class: Session, draw: drawSerial, carried: true, twinned: true},
	{class: Secret, notations: secretNotations, draw: drawSecret, floor: FloorNone, exempt: true,
		composite: true},
}

var byClass = func() map[Class]*info {
	m := make(map[Class]*info, len(table))
	for i := range table {
		m[table[i].class] = &table[i]
	}
	return m
}()

func (c Class) info() *info {
	if s, ok := byClass[c]; ok {
		return s
	}
	panic("identity: a class that is not in the table")
}

// Parse is the class a text names, for a text from a file or a request, which is refused when it names none.
func Parse(text string) (Class, error) {
	if c := Class(text); c.Known() {
		return c, nil
	}
	return "", errUnknownClass
}

// Classes are the classes, in the order a rule file's vocabulary lists them.
func Classes() []Class {
	out := make([]Class, len(table))
	for i := range table {
		out[i] = table[i].class
	}
	return out
}

// Known says whether c is a class.
func (c Class) Known() bool { _, ok := byClass[c]; return ok }

// Floor is how little of a value of the class is no identifier.
func (c Class) Floor() Floor { return c.info().floor }

// ListsShort says a value of the class under four letters and digits is kept where it stands and listed, as too
// short to draw.
func (c Class) ListsShort() bool { return !c.info().exempt }

// Carried says an identity map holds the class.
func (c Class) Carried() bool { return c.info().carried }

// Named says an original of the class is a name a person chose: found as a case-folded word, never as a shape.
func (c Class) Named() bool { return c.info().named }

// Twinned says the class's originals are collected twice, by a rule and by the shape scan, the rule's winning.
func (c Class) Twinned() bool { return c.info().twinned }

// Composite says a value of the class is made of other values, so it may hold them.
func (c Class) Composite() bool { return c.info().composite }

// Multiline says a value of the class is written on more than one line.
func (c Class) Multiline() bool { return c.info().multiline }

// Shadows says a kept original of the class is also what a scan finding of the matcher is.
func (c Class) Shadows(matcher string) bool {
	s := c.info()
	return s.shadows && contains(s.shapes, matcher)
}

// OfShape is the class whose originals the scan's matcher finds.
func OfShape(matcher string) (Class, bool) {
	for i := range table {
		if contains(table[i].shapes, matcher) {
			return table[i].class, true
		}
	}
	return "", false
}

// Admits says a value is well formed for the class, so collection may take it.
func (c Class) Admits(value string) bool {
	if a := c.info().admits; a != nil {
		return a(value)
	}
	return true
}

// Canon is the key of an original of the class in an identity map.
func (c Class) Canon(value string) string {
	if f := c.info().canon; f != nil {
		return f(value)
	}
	return value
}

// Spelling is what tells two spellings of a value apart for a replica's draw.
func (c Class) Spelling(value string) string {
	if f := c.info().spelling; f != nil {
		return f(value)
	}
	return strings.ToLower(value)
}

// Held is the form under which a replica holds a pseudonym of the class, so no other draws it.
func (c Class) Held(pseudonym string) [2]string {
	if f := c.info().held; f != nil {
		return [2]string{string(c), f(pseudonym)}
	}
	return [2]string{string(c), strings.ToLower(pseudonym)}
}

// Drawn says a text is a pseudonym of the class, which the scan does not report.
func (c Class) Drawn(text string) bool {
	d := c.info().drawn
	return d != nil && d(text)
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func hexForms(c Class, forms []form) func(string) ([]string, error) {
	return func(v string) ([]string, error) { return hexNotations(c, v, forms) }
}

func hexAdmits(c Class, forms []form) func(string) bool {
	return func(v string) bool { _, err := hexNotations(c, v, forms); return err == nil }
}

func addressAdmits(v string) bool {
	a, _, _, ok := ParseAddr(v)
	return ok && !Kept(a)
}

func heldAddress(p string) string {
	if a, _, _, ok := ParseAddr(p); ok {
		return a.String()
	}
	return strings.ToLower(p)
}

func nameCanon(v string) string { return strings.TrimSuffix(strings.ToLower(v), ".") }

// markedPrefix says a text starts with the digits a marked hex pseudonym starts with.
func markedPrefix(t string) bool { return len(t) >= 8 && strings.EqualFold(t[:8], "5a5a5a5a") }

func uuidDrawn(t string) bool { return strings.HasPrefix(Hex(t), "5a5a5a5a") }

// macDrawn says the marker byte after the OUI is there. The scan asks it of twelve digits.
func macDrawn(t string) bool { d := Hex(t); return len(d) >= 8 && d[6:8] == "5a" }

func drawnText(t string) bool {
	a, _, _, ok := ParseAddr(t)
	return ok && DrawnAddr(a)
}

// drawnNames are the names a certificate the sanitizer wrote holds, and nothing else.
var drawnNames = regexp.MustCompile(`^(host-[0-9a-f]{8}(\.invalid|\.dom-[0-9a-f]{8}\.invalid)?|dom-[0-9a-f]{8}\.invalid|` +
	`user-[0-9a-f]{8}@dom-[0-9a-f]{8}\.invalid)\.?$`)

func drawnName(t string) bool { return drawnNames.MatchString(t) }

// DrawnAddr says whether a is in a network pseudonym addresses are drawn from: the two reserved IPv4 networks, and
// the half of 2001:db8::/32 whose 33rd bit is clear.
func DrawnAddr(a netip.Addr) bool {
	if a.Is4() {
		return reservedNet(a) >= 0
	}
	b := a.As16()
	return b[0] == 0x20 && b[1] == 0x01 && b[2] == 0x0d && b[3] == 0xb8 && b[4]&0x80 == 0
}

func drawSerial(d *drawer, v Original) (string, error) {
	return d.unique(v.Class, ck{v.Class, v.Prefix + "\x00" + v.Value, v.Number}, func(n int) string {
		if v.Shaped && (v.Class == Session || hexRun(v.Value)) {
			return markedHex(d.key, v, n)
		}
		return serial(d.key, v, n)
	})
}

func drawHex(d *drawer, v Original) (string, error) { return d.hex(v) }

func drawIP(d *drawer, v Original) (string, error) { return d.ip(v) }

func drawName(d *drawer, v Original) (string, error) {
	if !v.Shaped {
		return d.name(v)
	}
	return d.unique(Name, ck{Name, "\x00" + v.Value, true}, func(n int) string {
		if !v.Image {
			return serial(d.key, v, n)
		}
		ext := imageExt(v.Value)
		stem := v
		stem.Value = v.Value[:len(v.Value)-len(ext)]
		return serial(d.key, stem, n) + ext
	})
}

func drawAccount(d *drawer, v Original) (string, error) {
	return d.unique(Account, ck{Account, v.Value, false}, func(n int) string {
		return "user-" + hex8(newStream(d.key, n, string(Account), v.Value))
	})
}

func drawSecret(_ *drawer, v Original) (string, error) {
	return credential.Redaction(len(v.Value)), nil
}

func drawCert(d *drawer, v Original) (string, error) { return d.cert(v) }

func drawTimestamp(d *drawer, v Original) (string, error) { return d.shift(v), nil }

func drawFree(_ *drawer, v Original) (string, error) { return v.Value, nil }
