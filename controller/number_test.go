// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"math/big"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/machinetest"
	"github.com/sineferro/tyto/platform/profile"
)

func TestNumber(t *testing.T) {
	for _, c := range []struct {
		what, lit, v string
		form         profile.Number
		want         string
		ok           bool
	}{
		{"a reading keeps the captured count of decimals, rounded half away from zero", "12.18", "-9.995",
			profile.AsCaptured, "-10.00", true},
		{"an integer literal rounds the reading to a whole number", "44", "45.5", profile.AsCaptured, "46", true},
		{"a quoted literal stays quoted", `"41.625000"`, "41.6", profile.AsCaptured, `"41.600000"`, true},
		{"an unterminated quoted literal is not written", `"0.00`, "0", profile.AsCaptured, "", false},
		{"the shortest form drops trailing zeros", "41.625", "42.000", profile.Shortest, "42", true},
		{"the shortest form writes no string", `"41.6"`, "1", profile.Shortest, "", false},
		{"an integer string writes a rounded string", "41.6", "41.6", profile.IntString, `"42"`, true},
		{"a literal in exponent form keeps it", "3e5", "1", profile.AsCaptured, "1e0", true},
		{"an exponent keeps its mantissa's decimals and its sign and digits", "2.50e+1", "12", profile.AsCaptured, "1.20e+1",
			true},
		{"the shortest form drops an exponent literal's trailing zeros", "2.50e+1", "12", profile.Shortest, "1.2e+1", true},
		{"an exponent literal writes a plain decimal as an exponent", "1.2346e+09", "999996000", profile.AsCaptured,
			"1.0000e+09", true},
		{"a null literal writes the reading as it reads", "null", "1.50", profile.AsCaptured, "1.50", true},
		{"a null literal under the shortest form writes the fewest digits", "null", "1.50", profile.Shortest, "1.5", true},
		{"a literal that is no number is not written", `"abc"`, "1", profile.AsCaptured, "", false},
		{"a lone quote is not written", `"`, "1", profile.AsCaptured, "", false},
		{"a reading that is no plain decimal is not written", "44", "9e401", profile.AsCaptured, "", false},
		{"a negative zero is written without its sign", "-0.4", "-0.0", profile.AsCaptured, "0.0", true},
	} {
		t.Run(c.what, func(t *testing.T) {
			got, ok := number(c.form, []byte(c.lit), c.v)
			if ok != c.ok || string(got) != c.want {
				t.Errorf("number(%q, %q) = %q, %v; want %q, %v", c.lit, c.v, got, ok, c.want, c.ok)
			}
		})
	}
}

func TestWrittenScalars(t *testing.T) {
	for _, c := range []struct {
		what, body, v string
		kind          Kind
		want          string
	}{
		{"a bool is not written as a string", `{"0":true}`, "0", Text, `{"0":true}`},
		{"a number and a quoted number are each written in their own form", `{"A":44,"B":"41.625000"}`, "45.5", Number,
			`{"A":46,"B":"45.500000"}`},
	} {
		t.Run(c.what, func(t *testing.T) {
			m := machinetest.New(clock.NewDriven(time.Unix(0, 0)), map[machine.Key]machine.Value{
				"q": {Text: c.v, Validity: machine.Valid}})
			at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
			var bs []Bound
			for _, p := range []string{"/0", "/A", "/B"} {
				bs = append(bs, Bound{Pointer: p, Key: "q", Kind: c.kind})
			}
			s := &Sim{binding: &Binding{At: func(string) []Bound { return bs },
				Report: func(string) (machine.Value, time.Time, bool) {
					return machine.Value{Text: c.v, Validity: machine.Valid}, at, true
				}}}
			if got := string(s.withReadings("/x", []byte(c.body), m.View(), nil)); got != c.want {
				t.Errorf("written %s = %s, want %s", c.body, got, c.want)
			}
		})
	}
}

func TestPlain(t *testing.T) {
	for _, c := range []struct {
		lit, want string
		ok        bool
	}{
		{"2.5e+01", "25", true},
		{"2.50e+1", "25", true},
		{"-1.25e-02", "-0.0125", true},
		{"1.0000000e-1", "0.1", true},
		{"1.2346E+09", "1234600000", true},
		{"0.00e+00", "0", true},
		{"9e-7", "0.0000009", true},
		{"12.5e1", "", false},
		{"0.5e1", "", false},
		{"-0.0e+00", "", false},
		{"1e401", "", false},
		{"1e99999999999999999999", "", false},
		{"25", "", false},
		{"null", "", false},
		{`"2.5e+01"`, "", false},
		{"e1", "", false},
		{"", "", false},
	} {
		if got, ok := Plain(c.lit); got != c.want || ok != c.ok {
			t.Errorf("Plain(%q) = %q, %v; want %q, %v", c.lit, got, ok, c.want, c.ok)
		}
	}
}

func FuzzPlain(f *testing.F) {
	for _, s := range []string{"2.5e+01", "1.0000000e-1", "-1.25E-02", "0e0", "1e401", "12.5e1", "25", "1e+-5", "1e++5"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, lit string) {
		v, ok := Plain(lit)
		if !ok {
			return
		}
		want, isNum := new(big.Rat).SetString(lit)
		got, plain := new(big.Rat).SetString(v)
		if !isNum || !plain || want.Cmp(got) != 0 {
			t.Fatalf("Plain(%q) = %q, which is another number", lit, v)
		}
		if back, ok := number(profile.AsCaptured, []byte(lit), v); !ok || string(back) != lit {
			t.Fatalf("%q is written over %q as %q", v, lit, back)
		}
	})
}
