// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/sineferro/tyto/internal/identity"
	"github.com/sineferro/tyto/internal/rules"
)

// plan is what the draws settled: the sweep, and what capture.json takes from them.
type plan struct {
	sw *sweeper
	// leaf is the new TLS leaf hash. When the leaf is a certificate the input holds, subject and issuer are the
	// regenerated one's; otherwise they are empty and rebuilt from pseudonymised parts.
	leaf, subject, issuer string
	// regenerated holds the SHA-256 of each certificate the sanitizer wrote, the only ones its scan exempts.
	regenerated map[string]bool
	// words are the pseudonyms of the word originals, which no sweep replaces; wordParts are the names that hold a
	// word as a part.
	words     map[identity.Original]string
	wordParts map[identity.Original]bool
	// unshifted are the timestamps a shift could not move, which are kept and listed for review where a rule classed
	// them.
	unshifted map[identity.Original]bool
	// numbers are the number originals, and tokens the string originals that read as numbers, by value: a number
	// token is replaced when it is a number original and kept, and listed, when it is only a string's.
	numbers, tokens map[string]bool
	set             *rules.Set
	// drawn is the pseudonym of each collected original, in collection order.
	drawn []string
	// vendor says whether a lower-case Model value is a name original left as the Model holds it.
	vendor func(string) bool
	// versions are the dotted tokens of the tree's version values, which the scan and collection take for no address.
	versions map[string]bool
	// common are the collector's, each redacted where a member named as a credential holds it alone.
	common map[string]bool
}

// versionQuad says whether v, a string standing at a member named member, holds a version's dotted quad outside a
// version member, where it is kept though it may be an address.
func (p *plan) versionQuad(member, v string) bool {
	if len(p.versions) == 0 || strings.HasSuffix(member, "Version") {
		return false
	}
	return slices.ContainsFunc(dotted.FindAllString(v, -1), func(tok string) bool {
		return strings.Count(tok, ".") == 3 && p.versions[tok]
	})
}

func colons(bare string) string {
	var b strings.Builder
	for i := 0; i+1 < len(bare); i += 2 {
		if i > 0 {
			b.WriteByte(':')
		}
		b.WriteString(bare[i : i+2])
	}
	return b.String()
}

func constant(r string) func(string) string { return func(string) string { return r } }

// styled writes r in the case a found text is written in: all lower or all upper case follows it, anything else
// takes r as drawn.
func styled(value, r string) func(string) string {
	return func(found string) string {
		low, up := strings.ToLower(found), strings.ToUpper(found)
		switch {
		case found == value:
			return r
		case found == low && found != up:
			return strings.ToLower(r)
		case found == up && found != low:
			return strings.ToUpper(r)
		}
		return r
	}
}

func hexCase(r string) func(string) string {
	return func(found string) string {
		if found != strings.ToLower(found) && found == strings.ToUpper(found) {
			return strings.ToUpper(r)
		}
		return strings.ToLower(r)
	}
}

func (p *plan) prints(oldHex, newHex string) {
	p.sw.add(oldHex, pattern{repl: hexCase(newHex), class: string(identity.Cert)})
	p.sw.add(colons(oldHex), pattern{repl: hexCase(colons(newHex)), class: string(identity.Cert)})
}

func sums(b []byte) [][]byte {
	a, c, d, e := sha1.Sum(b), sha256.Sum256(b), sha512.Sum384(b), sha512.Sum512(b)
	return [][]byte{a[:], c[:], d[:], e[:]}
}

func (p *plan) cert(oldPEM, newPEM, leaf string) {
	ob, _ := pem.Decode([]byte(oldPEM))
	nb, _ := pem.Decode([]byte(newPEM))
	if ob == nil || nb == nil {
		return
	}
	p.sw.add(oldPEM, pattern{repl: constant(newPEM), class: string(identity.Cert)})
	o, n := sums(ob.Bytes), sums(nb.Bytes)
	p.regenerated[hex.EncodeToString(n[1])] = true
	for i := range o {
		p.prints(hex.EncodeToString(o[i]), hex.EncodeToString(n[i]))
	}
	if hex.EncodeToString(o[1]) == leaf {
		p.leaf = hex.EncodeToString(n[1])
		if c, err := x509.ParseCertificate(nb.Bytes); err == nil {
			p.subject, p.issuer = c.Subject.String(), c.Issuer.String()
		}
	}
}

func v6Forms(a netip.Addr) []string {
	b := a.As16()
	var padded, short []string
	for i := 0; i < 16; i += 2 {
		w := binary.BigEndian.Uint16(b[i : i+2])
		padded, short = append(padded, fmt.Sprintf("%04x", w)), append(short, fmt.Sprintf("%x", w))
	}
	return []string{a.String(), strings.Join(padded, ":"), strings.Join(short, ":")}
}

type hexForm struct {
	class identity.Class
	pair  [2]string
}

// parents is each parent domain of a name of two or more labels, the longest first, never a top-level domain and
// never one of dots alone.
func parents(name string) []string {
	var out []string
	for rest := name; ; {
		_, r, ok := strings.Cut(rest, ".")
		if !ok || !strings.Contains(r, ".") || strings.Trim(r, ".") == "" {
			return out
		}
		out = append(out, r)
		rest = r
	}
}

// nameParts registers the parts of a name with pseudonyms consistent with its own, r: its first label, each parent
// domain, and an e-mail's local part and domain off the public namespaces; a part that is a word or too short to
// draw is none. domains holds each parent domain's pseudonym.
func (p *plan) nameParts(v identity.Original, r string, domains map[string]string, skip func(string) bool,
	word func(string) bool) {
	add := func(part, pseudo string) {
		switch {
		case part == "" || pseudo == "" || skip(part) || rules.PublicHost(part):
		case word(part):
			p.wordParts[v] = true
		default:
			p.sw.add(part, pattern{repl: styled(part, pseudo), class: string(identity.Name)})
		}
	}
	value, r := strings.TrimSuffix(v.Value, "."), strings.TrimSuffix(r, ".")
	var dom string
	switch local, d, mail := strings.Cut(value, "@"); {
	case mail && local != "":
		if rules.PublicNamespace(d) {
			return
		}
		rl, rd, _ := strings.Cut(r, "@")
		add(local, rl)
		add(d, rd)
		dom = d
	case v.Domain:
		dom = value
	default:
		label, rest, ok := strings.Cut(value, ".")
		if !ok {
			return
		}
		rl, rrest, _ := strings.Cut(r, ".")
		add(label, rl)
		if strings.Contains(rest, ".") {
			add(rest, rrest)
		}
		dom = rest
	}
	for _, d := range parents(dom) {
		add(d, domains[strings.ToLower(d)])
	}
}

// sweepForm is how the sweep finds a class's originals in text. The zero form is unused: every class is listed.
type sweepForm int

const (
	_            sweepForm = iota
	sweepText              // as written, with its aliases, in the case it was found in
	sweepSession           // as sweepText, but never as a word of the capture
	sweepName              // as sweepText, and the parts of the name, which are drawn to match its own
	sweepHex               // each notation of its digits
	sweepAddress           // as written, and an IPv4 address with its padded forms
	sweepSecret            // each notation, but the percent-encoded, which the sweep's unescaping reads
	sweepTime              // as written, where a shift changed it
	sweepCert              // by the plan's own certificate rules
	sweepNone              // nowhere: the value stands in other values
)

// sweeps is the form of every class; a test holds it to identity.Classes.
var sweeps = map[identity.Class]sweepForm{
	identity.Serial: sweepText, identity.UUID: sweepHex, identity.MAC: sweepHex, identity.IP: sweepAddress,
	identity.Name: sweepName, identity.Account: sweepText, identity.Cert: sweepCert, identity.Freetext: sweepNone,
	identity.Timestamp: sweepTime, identity.Session: sweepSession, identity.Secret: sweepSecret,
}

// buildPlan draws every pseudonym and builds the sweep. leaf is the TLS leaf's hash as recorded, lower case, or
// empty; members are the capture's member names; room is the bytes the collected-bytes cap has left, which the
// parts of names take from.
func buildPlan(key []byte, list []identity.Original, o identity.Options, leaf string, set *rules.Set,
	members names, room int, aliases map[identity.Original][]string, classedBy map[identity.Original][]rules.Origin) (*plan,
	error) {
	values := slices.Clone(list)
	seen := map[identity.Original]bool{}
	for _, v := range list {
		seen[identity.Original{Class: v.Class, Value: v.Value, Domain: v.Domain}] = true
	}
	aux := func(v identity.Original) {
		if !seen[v] {
			seen[v] = true
			values = append(values, v)
		}
	}
	for _, v := range list {
		switch sweeps[v.Class] {
		case sweepHex:
			if forms, err := identity.Notations(v.Class, v.Value); err == nil {
				for _, f := range forms {
					aux(identity.Original{Class: v.Class, Value: f})
				}
			}
		case sweepAddress:
			text, _, _ := strings.Cut(v.Value, "/")
			if a, err := netip.ParseAddr(text); err == nil && a.Zone() == "" && !a.Is4In6() {
				if a.Is6() {
					for _, f := range v6Forms(a) {
						aux(identity.Original{Class: identity.IP, Value: f})
					}
				} else {
					aux(identity.Original{Class: identity.IP, Value: text})
				}
			}
		case sweepName:
			value := strings.ToLower(strings.TrimSuffix(v.Value, "."))
			if _, d, ok := strings.Cut(value, "@"); ok {
				value = "x." + d
			} else if v.Domain {
				value = "x." + value
			}
			if room -= len(value); room < 0 {
				return nil, errTooMany
			}
			for _, d := range parents(value) {
				if room -= len(d); room < 0 {
					return nil, errTooMany
				}
				aux(identity.Original{Class: identity.Name, Value: d, Domain: true})
			}
		}
	}
	res, err := identity.Pseudonyms(key, values, o)
	if err != nil {
		return nil, err
	}
	p := &plan{regenerated: map[string]bool{}, words: map[identity.Original]string{}, wordParts: map[identity.Original]bool{},
		unshifted: map[identity.Original]bool{}, numbers: map[string]bool{}, tokens: map[string]bool{}, set: set,
		drawn: res[:len(list)]}
	p.sw = &sweeper{names: members, words: p.words}
	if members.vendor != nil {
		named := map[string]bool{}
		for _, v := range list {
			if v.Class == identity.Name && !v.Shaped {
				named[strings.ToLower(v.Value)] = true
			}
		}
		p.vendor = func(low string) bool { return named[low] && members.vendor(low) }
	}
	isWord := func(v identity.Original) bool { return members.word != nil && members.word(v) }
	domains := map[string]string{}
	for i, v := range values {
		if v.Class == identity.Name && v.Domain {
			domains[strings.ToLower(v.Value)] = res[i]
		}
	}
	for i, v := range values {
		if sweeps[v.Class] == sweepCert {
			p.cert(v.Value, res[i], leaf)
		}
	}
	if leaf != "" && p.leaf == "" {
		p.leaf = hmacHex(key, leaf)
		p.prints(leaf, p.leaf)
	}
	var order []string
	var names []int
	forms := map[string]*hexForm{}
	// A number's pseudonym is a number, so where a string original equals one, the number's is registered first.
	for i, v := range values {
		if !v.Number && number.MatchString(v.Value) {
			p.tokens[v.Value] = true
		}
		if v.Number && res[i] != v.Value {
			p.numbers[v.Value] = true
			p.sw.add(v.Value, pattern{repl: constant(res[i]), class: string(v.Class)})
		}
	}
	for i, v := range values {
		r := res[i]
		switch sweeps[v.Class] {
		case sweepText, sweepSession:
			if sweeps[v.Class] == sweepText && i < len(list) && isWord(v) {
				p.words[v] = r
			} else if !v.Number {
				p.sw.add(v.Value, pattern{repl: styled(v.Value, r), class: string(v.Class)})
				for _, f := range aliases[v] {
					p.sw.add(f, pattern{repl: styled(f, r), class: string(v.Class)})
				}
			}
		case sweepName:
			// A parent domain drawn for a name's parts is registered with them, by the name.
			if i >= len(list) {
				continue
			}
			names = append(names, i)
			if isWord(v) {
				p.words[v] = r
				continue
			}
			p.sw.add(v.Value, pattern{repl: styled(v.Value, r), class: string(v.Class)})
			for _, f := range aliases[v] {
				p.sw.add(f, pattern{repl: styled(f, r), class: string(v.Class)})
			}
		case sweepHex:
			k := string(v.Class) + strings.ToLower(v.Value)
			if forms[k] == nil {
				forms[k] = &hexForm{class: v.Class}
				order = append(order, k)
			}
			if strings.ContainsAny(v.Value, "ABCDEF") && !strings.ContainsAny(v.Value, "abcdef") {
				forms[k].pair[1] = r
			} else {
				forms[k].pair[0] = r
			}
		case sweepAddress:
			kind := 4
			if strings.Contains(v.Value, ":") {
				kind = 6
			}
			p.sw.add(v.Value, pattern{repl: constant(r), ip: kind, class: string(v.Class)})
			if kind == 4 {
				for _, f := range paddedForms(v.Value) {
					p.sw.add(f, pattern{repl: padded(r), ip: kind, class: string(v.Class)})
				}
			}
		case sweepSecret:
			word := isWord(v)
			if word {
				p.words[v] = r
			}
			// The percent-encoded form is left to the sweep's unescaping, which reads every class so. A value too long
			// to take its class is swept as written alone, so its matcher stays the size of the value.
			fs := []string{v.Value}
			var err error
			if len(v.Value) <= rules.MaxValue {
				if fs, err = identity.Notations(identity.Secret, v.Value); err != nil {
					// A value that is no valid text is written only as its bytes or as their base64.
					fs, err = []string{v.Value, base64.StdEncoding.EncodeToString([]byte(v.Value))}, nil
				} else {
					fs = slices.Delete(fs, 2, 3)
				}
			}
			if err == nil {
				for k, f := range fs {
					if !slices.Contains(fs[:k], f) {
						// Only the word as written is one; its other notations are never words.
						p.sw.add(f, pattern{repl: constant(r), class: string(v.Class), whole: word && k == 0, by: classedBy[v]})
					}
				}
			}
		case sweepTime:
			switch {
			case o.TimeShift != 0 && r == v.Value:
				p.unshifted[v] = true
			case r != v.Value && !v.Number:
				p.sw.add(v.Value, pattern{repl: constant(r), class: string(v.Class)})
			}
		}
	}
	for _, k := range order {
		f := forms[k]
		lo, up := f.pair[0], f.pair[1]
		if lo == "" {
			lo = strings.ToLower(up)
		}
		if up == "" {
			up = strings.ToUpper(lo)
		}
		p.sw.add(k[len(f.class):], pattern{class: string(f.class), repl: func(found string) string {
			if found != strings.ToLower(found) && found == strings.ToUpper(found) {
				return up
			}
			return lo
		}})
	}
	for _, i := range names {
		p.nameParts(values[i], res[i], domains, func(s string) bool { return set.Skip(identity.Name, s) },
			func(s string) bool { return isWord(identity.Original{Class: identity.Name, Value: s}) })
	}
	p.sw.build()
	return p, nil
}

func hmacHex(key []byte, leaf string) string {
	h := hmac.New(sha256.New, key)
	h.Write(identity.Message("leaf", leaf))
	return hex.EncodeToString(h.Sum(nil))
}

// paddedForms are the other ways a dotted quad, and any prefix length after it, is written with zeros before the
// octets of fewer than three digits.
func paddedForms(value string) []string {
	quad, length, prefixed := strings.Cut(value, "/")
	parts := strings.Split(quad, ".")
	if len(parts) != 4 || slices.ContainsFunc(parts, func(o string) bool { return o == "" || len(o) > 3 }) {
		return nil
	}
	forms := []string{""}
	for _, o := range parts {
		var next []string
		for _, f := range forms {
			for w := len(o); w <= 3; w++ {
				next = append(next, f+"."+strings.Repeat("0", w-len(o))+o)
			}
		}
		forms = next
	}
	for i := range forms {
		forms[i] = forms[i][1:]
		if prefixed {
			forms[i] += "/" + length
		}
	}
	return forms[1:]
}

// padded is r with every octet of three digits, the form of an address written with zeros before its octets; a
// prefix length after it is kept.
func padded(r string) func(string) string {
	return func(found string) string {
		quad, _, _ := strings.Cut(found, "/")
		zeros := false
		for _, o := range strings.Split(quad, ".") {
			zeros = zeros || len(o) > 1 && o[0] == '0'
		}
		addr, length, prefixed := strings.Cut(r, "/")
		parts := strings.Split(addr, ".")
		if !zeros || len(parts) != 4 {
			return r
		}
		for i, o := range parts {
			parts[i] = strings.Repeat("0", max(0, 3-len(o))) + o
		}
		if prefixed {
			return strings.Join(parts, ".") + "/" + length
		}
		return strings.Join(parts, ".")
	}
}
