// SPDX-License-Identifier: BSD-3-Clause

package signal_test

import (
	"math"
	"math/big"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/machine/signal"
)

var (
	// constant is a counter of a rate written as a number, whose every tick the oracle can work out.
	constant = regexp.MustCompile(`^counter\((-?[0-9]{1,9}(\.[0-9]{1,6})?)\)$`)
	// count is a whole number as a count is written; decimal is a number as any value is.
	count   = regexp.MustCompile(`^(0|[1-9][0-9]{0,18})$`)
	decimal = regexp.MustCompile(`^-?[0-9]{1,9}(\.[0-9]{1,6})?$`)
)

// FuzzCounter holds a counter to its arithmetic. Whatever its definition and its start, a counter that compiles reads
// its start as it is where it cannot count from it, and a signal reading it then reads nothing. Of a constant rate,
// each tick reads exactly what it last read plus the rate where above zero, up to its top: 2^63-1 for a whole rate
// counting from a whole number, which it writes whole, else the most a value can be in its decimals, whatever it is
// offset by. A constant beside it offset by what Shifts takes reads its value and the offset.
func FuzzCounter(f *testing.F) {
	for _, c := range []struct {
		def, last string
		on        bool
	}{{"counter(2.5)", "", true}, {"counter(on(host.power, 300, 20))", "300", false},
		{"counter(on(host.power, 1, -1))", "7", false}, {"counter(1)", "999999999", true}, {"counter(0.5)", "999999999.9", true},
		{"counter(3)", "x", true}, {"counter()", "", true}, {"counter(1, 2)", "", true}, {"counter(counter(1))", "", true},
		{"counter(sum(999999999, 999999999))", "", true}, {"counter(-4)", "-12", true}, {"counter(0.000001)", "1e3", true},
		{"counter(5)", "9223372036854775805", true}, {"counter(on(host.power, 300, 20))", "64000000000", false},
		{"counter(1)", "9223372036854775808", true}, {"counter(0.5)", "1234567890", true},
		{"counter(999999999)", "99999999999999999999", true}, {"counter(1)", "18446744073709551615", true},
		{"counter(1)", "1.5e3", true}, {"counter(1)", "007", true}, {"counter(0.25)", "4.125", true}} {
		f.Add(c.def, c.last, c.on, "")
	}
	for _, by := range []string{"-2.5", "0.000001", "999999999", "05", "-0", "x"} {
		f.Add("counter(1)", "40", true, by)
	}
	f.Add("counter(0.5)", "40", true, "1")
	f.Fuzz(func(t *testing.T, def, last string, on bool, by string) {
		g, err := signal.Compile(map[string]string{"a.c": def, "a.r": "a.c", "a.k": "3.25"})
		if err != nil {
			return
		}
		if _, counter := g.Zero("a.c"); !counter {
			return
		}
		order := g.Order()
		c, r := slices.Index(order, "a.c"), slices.Index(order, "a.r")
		texts := make([]string, len(order))
		texts[c] = last
		k := slices.Index(order, "a.k")
		offset := map[int]string{c: by} // a counter is never offset, whatever it is offset by
		shift, shifts := new(big.Rat).SetString(by)
		if shifts = shifts && g.Shifts("a.k", by, ""); shifts {
			offset[k] = by
		}
		rate := constant.FindStringSubmatch(def)
		zero, _ := g.Zero("a.c")
		wholeRate := !strings.Contains(zero, ".") // a counter's zero is written in its rate's decimals
		for tick := range int64(3) {
			was := texts[c]
			live := []bool{true, true, true}
			texts = g.Sampler().Sample(signal.Sampling{Seed: 1, At: tick, Live: live, On: func(string) bool { return on },
				Offset: offset, Last: texts})
			if texts[c] == "" {
				t.Fatalf("from %q the counter is left out", was)
			}
			if countable := decimal.MatchString(was) || wholeRate && count.MatchString(was); !countable && was != "" {
				if texts[c] != was || texts[r] != "" {
					t.Fatalf("from %q the counter reads %q and its reader %q; want it as it is, and nothing", was, texts[c],
						texts[r])
				}
				continue
			}
			fixed := big.NewRat(13, 4)
			if shifts {
				fixed.Add(fixed, shift)
			}
			if read, ok := new(big.Rat).SetString(texts[k]); !ok || read.Cmp(fixed) != 0 {
				t.Fatalf("3.25 offset by %q reads %q", by, texts[k])
			}
			if rate == nil {
				continue
			}
			want := expected(was, rate[1])
			got, ok := new(big.Rat).SetString(texts[c])
			if !ok || got.Cmp(want) != 0 {
				t.Fatalf("%s from %q reads %q, want %s", def, was, texts[c], want.FloatString(6))
			}
			if !strings.Contains(rate[1], ".") && (was == "" || count.MatchString(was)) && strings.Contains(texts[c], ".") {
				t.Fatalf("%s from %q reads %q; want a whole count", def, was, texts[c])
			}
		}
	})
}

// expected is the count after one tick of rate from was: was plus the rate where above zero, at most the top of its
// range, and never below was.
func expected(was, rate string) *big.Rat {
	n, _ := new(big.Rat).SetString(was)
	if was == "" {
		n = new(big.Rat)
	}
	if n.Sign() < 0 {
		n = new(big.Rat)
	}
	r, _ := new(big.Rat).SetString(rate)
	if r.Sign() < 0 {
		r = new(big.Rat)
	}
	sum := new(big.Rat).Add(n, r)
	whole := !strings.Contains(rate, ".") && (was == "" || count.MatchString(was))
	top := new(big.Rat).SetInt64(math.MaxInt64)
	if !whole {
		scale := max(decimals(rate), decimals(was))
		unit := new(big.Rat).SetFrac64(1, int64(math.Pow10(scale)))
		top = new(big.Rat).Sub(big.NewRat(1_000_000_000, 1), unit)
	}
	if sum.Cmp(top) > 0 {
		sum = top
	}
	if sum.Cmp(n) < 0 {
		return n
	}
	return sum
}

func decimals(text string) int {
	if _, frac, ok := strings.Cut(text, "."); ok {
		return len(frac)
	}
	return 0
}
