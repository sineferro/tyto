// SPDX-License-Identifier: BSD-3-Clause

// Package literal writes the numbers a machine holds over the JSON literals that a capture shows in their place.
package literal

import (
	"strconv"
	"strings"

	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/machine/signal"
)

// Number is v, plain or in exponent form, written over the captured literal lit in form, and whether form writes it: as
// captured keeps lit's JSON type and its count of decimals, rounding half away from zero; shortest writes a number as bare
// does, in the fewest digits; an integer string writes a string of v rounded. Over a null, which shows no form, v is
// written as bare does, shortest where the form is. A literal in exponent form keeps that form, its mantissa's decimals,
// its exponent's sign and digits; shortest drops its mantissa's trailing zeros. A literal that is not a number, or a
// string where a number is wanted, is not written.
func Number(form profile.Number, lit []byte, v string) ([]byte, bool) {
	quoted := len(lit) > 1 && lit[0] == '"' && lit[len(lit)-1] == '"'
	inner := string(lit)
	if quoted {
		inner = string(lit[1 : len(lit)-1])
	}
	plain, ok := plainOf(v)
	if !ok || form == profile.Shortest && quoted {
		return nil, false
	}
	null := string(lit) == "null"
	if e, ok := exponentOf(inner); ok && !quoted && form != profile.IntString {
		return []byte(e.write(plain, form == profile.Shortest)), true
	}
	if !null && !decimal(inner) {
		return nil, false
	}
	if form == profile.IntString {
		return []byte(`"` + rounded(plain, 0) + `"`), true
	}
	if null || form == profile.Shortest {
		return []byte(bare(v, plain, form == profile.Shortest)), true
	}
	text := rounded(plain, decimals(inner))
	if quoted {
		text = `"` + text + `"`
	}
	return []byte(text), true
}

// exponent is how a literal in exponent form writes one: its mantissa's decimals, the letter, whether it writes a
// plus sign, and the fewest digits of its exponent.
type exponent struct {
	decimals int
	letter   byte
	plus     bool
	digits   int
}

// exponentOf reads lit as a number in exponent form.
func exponentOf(lit string) (exponent, bool) {
	i := strings.IndexAny(lit, "eE")
	if i < 0 || !decimal(lit[:i]) {
		return exponent{}, false
	}
	e := exponent{decimals: decimals(lit[:i]), letter: lit[i]}
	rest := lit[i+1:]
	if r, ok := strings.CutPrefix(rest, "+"); ok {
		e.plus, rest = true, r
	} else {
		rest = strings.TrimPrefix(rest, "-")
	}
	if rest == "" || strings.Trim(rest, "0123456789") != "" {
		return exponent{}, false
	}
	e.digits = len(rest)
	return e, true
}

// write is v, a plain decimal, in e's form, its mantissa rounded half away from zero; trim drops the mantissa's
// trailing zeros.
func (e exponent) write(v string, trim bool) string {
	neg := strings.HasPrefix(v, "-")
	whole, frac, _ := strings.Cut(strings.TrimPrefix(v, "-"), ".")
	whole = strings.TrimLeft(whole, "0")
	exp, sig := len(whole)-1, whole+frac
	if whole == "" {
		lead := len(frac) - len(strings.TrimLeft(frac, "0"))
		exp, sig = -lead-1, frac[min(lead, len(frac)):]
	}
	if strings.Trim(sig, "0") == "" {
		exp, sig, neg = 0, "0", false
	}
	m := rounded(sig[:1]+"."+sig[1:], e.decimals)
	if w, _, _ := strings.Cut(m, "."); len(w) > 1 {
		exp++
		m = rounded(w[:1]+"."+w[1:]+strings.ReplaceAll(m[len(w):], ".", ""), e.decimals)
	}
	if trim && strings.Contains(m, ".") {
		m = strings.TrimSuffix(strings.TrimRight(m, "0"), ".")
	}
	if neg {
		m = "-" + m
	}
	sign := ""
	switch {
	case exp < 0:
		sign, exp = "-", -exp
	case e.plus:
		sign = "+"
	}
	digits := strconv.Itoa(exp)
	if len(digits) < e.digits {
		digits = strings.Repeat("0", e.digits-len(digits)) + digits
	}
	return m + string(e.letter) + sign + digits
}

// maxShift bounds the exponent a value in exponent form may have, so its plain form stays short. It is a signal's bound, or
// one fixed in that form would not be written.
const maxShift = signal.MaxExponent

// plainOf is the number v as a plain decimal, and whether v is a number: plain already, or in exponent form with an
// exponent within maxShift.
func plainOf(v string) (string, bool) {
	if decimal(v) {
		return v, true
	}
	i := strings.IndexAny(v, "eE")
	if i < 0 || !decimal(v[:i]) {
		return "", false
	}
	e := strings.TrimPrefix(v[i+1:], "+")
	shift, err := strconv.Atoi(e)
	if err != nil || shift < -maxShift || shift > maxShift || strings.HasPrefix(e, "+") || strings.HasPrefix(v[i+1:], "+-") {
		return "", false
	}
	neg := strings.HasPrefix(v, "-")
	whole, frac, _ := strings.Cut(strings.TrimPrefix(v[:i], "-"), ".")
	digits, point := whole+frac, len(whole)+shift
	switch {
	case point <= 0:
		digits, point = strings.Repeat("0", 1-point)+digits, 1
	case point > len(digits):
		digits += strings.Repeat("0", point-len(digits))
	}
	out := digits[:point]
	if point < len(digits) {
		out += "." + digits[point:]
	}
	if neg {
		out = "-" + out
	}
	return out, true
}

// Plain is lit, a captured JSON number in exponent form, as a plain decimal with no trailing zeros to its fraction, and
// whether lit is one that, written as captured over lit, gives lit again: one whose reading a plain signal holds.
func Plain(lit string) (string, bool) {
	if _, ok := exponentOf(lit); !ok {
		return "", false
	}
	v, ok := plainOf(lit)
	if !ok {
		return "", false
	}
	if strings.Contains(v, ".") {
		v = strings.TrimSuffix(strings.TrimRight(v, "0"), ".")
	}
	back, ok := Number(profile.AsCaptured, []byte(lit), v)
	if !ok || string(back) != lit {
		return "", false
	}
	return v, true
}

// Floored is the number v rounded down to an integer, and whether v is a number; a form's rounding drops a negative zero.
func Floored(v string) (string, bool) {
	plain, ok := plainOf(v)
	whole, frac, _ := strings.Cut(strings.TrimPrefix(plain, "-"), ".")
	if !ok || !strings.HasPrefix(plain, "-") {
		return whole, ok
	}
	if strings.Trim(frac, "0") != "" {
		whole = rounded(whole+".9", 0)
	}
	return "-" + whole, true
}

// decimal says whether s is a decimal number with no exponent: an optional minus, digits, and an optional fraction.
func decimal(s string) bool {
	s = strings.TrimPrefix(s, "-")
	whole, frac, dotted := strings.Cut(s, ".")
	digits := func(d string) bool { return d != "" && strings.Trim(d, "0123456789") == "" }
	return digits(whole) && (!dotted || digits(frac))
}

// rounded is the plain number v with d decimals, rounded half away from zero, never a negative zero.
func rounded(v string, d int) string {
	neg := strings.HasPrefix(v, "-")
	whole, frac, _ := strings.Cut(strings.TrimPrefix(v, "-"), ".")
	up := len(frac) > d && frac[d] >= '5'
	frac = (frac + strings.Repeat("0", d))[:d]
	digits := []byte(whole + frac)
	for i := len(digits) - 1; up && i >= 0; i-- {
		if digits[i] == '9' {
			digits[i] = '0'
			continue
		}
		digits[i]++
		up = false
	}
	if up {
		digits = append([]byte{'1'}, digits...)
	}
	text := strings.TrimLeft(string(digits[:len(digits)-d]), "0")
	if text == "" {
		text = "0"
	}
	if d > 0 {
		text += "." + string(digits[len(digits)-d:])
	}
	if neg && strings.Trim(string(digits), "0") != "" {
		text = "-" + text
	}
	return text
}

func decimals(n string) int {
	if i := strings.IndexByte(n, '.'); i >= 0 {
		return len(n) - i - 1
	}
	return 0
}

// EntryNumber is v written as a report entry's value, which is a string whatever its form: in lit's exponent form where
// the captured value held one, else as bare writes it, shortest, where the form says so or lit, a string or null, holds no
// number to take its decimals from.
func EntryNumber(form profile.Number, lit []byte, v string) ([]byte, bool) {
	inner := ""
	if lit[0] == '"' {
		inner = string(lit[1 : len(lit)-1])
	}
	plain, ok := plainOf(v)
	e, exp := exponentOf(inner)
	switch {
	case !ok:
		return nil, false
	case form == profile.IntString:
		return []byte(`"` + rounded(plain, 0) + `"`), true
	case exp:
		return []byte(`"` + e.write(plain, form == profile.Shortest) + `"`), true
	case form == profile.Shortest || !decimal(inner):
		return []byte(`"` + bare(v, plain, true) + `"`), true
	}
	return Number(form, lit, v)
}

// bare is v, plain as a plain decimal, written where its place gives it no count of decimals: as it reads, in the fewest
// digits where shortest. One a signal is fixed at stays in exponent form, which may be hundreds of digits long without it.
func bare(v, plain string, shortest bool) string {
	if fixed, ok := signal.Fixed(v); ok {
		return fixed
	}
	if shortest && strings.Contains(plain, ".") {
		plain = strings.TrimSuffix(strings.TrimRight(plain, "0"), ".")
	}
	return rounded(plain, decimals(plain))
}
