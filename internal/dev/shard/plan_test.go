// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func load(shard []string, times map[string]float64) float64 {
	var sum float64
	for _, n := range shard {
		sum += times[n]
	}
	return sum
}

func TestPlanBalances(t *testing.T) {
	times := map[string]float64{"TestA": 10, "TestB": 9, "TestC": 1, "TestD": 1, "TestE": 1}
	names := []string{"TestE", "TestD", "TestC", "TestB", "TestA"}
	shards := Plan(names, times, 2)
	if len(shards) != 2 {
		t.Fatalf("got %d shards, want 2", len(shards))
	}
	if a, b := load(shards[0], times), load(shards[1], times); a != 11 || b != 11 {
		t.Errorf("loads %v and %v, want 11 and 11: %v", a, b, shards)
	}
	if one := Plan(names, times, 1); len(one) != 1 || len(one[0]) != len(names) {
		t.Errorf("one shard is %v, want all five tests", one)
	}
}

func TestPlanCoversEveryTestOnce(t *testing.T) {
	var names []string
	times := map[string]float64{}
	for i := range 23 {
		n := "Test" + strings.Repeat("x", i)
		names = append(names, n)
		if i%3 != 0 {
			times[n] = float64(i%7) + 0.5
		}
	}
	for k := 1; k <= 30; k++ {
		var all []string
		for _, s := range Plan(names, times, k) {
			if len(s) == 0 {
				t.Errorf("k=%d: an empty shard", k)
			}
			all = append(all, s...)
		}
		slices.Sort(all)
		if want := slices.Sorted(slices.Values(names)); !slices.Equal(all, want) {
			t.Errorf("k=%d: the shards hold %v, want each of %v once", k, all, want)
		}
	}
	if got := Plan(nil, nil, 3); len(got) != 0 {
		t.Errorf("no tests planned into %v", got)
	}
	if got := Plan([]string{"TestA"}, nil, 0); len(got) != 1 {
		t.Errorf("k=0 planned into %v, want one shard", got)
	}
}

func TestPlanWeighsAnUnknownTestAtTheMedian(t *testing.T) {
	// The median of 8, 6 and 2 is 6: the unknown test weighs as much as TestB, not nothing and not the heaviest.
	times := map[string]float64{"TestA": 8, "TestB": 6, "TestC": 2}
	shards := Plan([]string{"TestA", "TestB", "TestC", "TestNew"}, times, 2)
	for _, s := range shards {
		if slices.Contains(s, "TestNew") && slices.Contains(s, "TestA") {
			t.Errorf("TestNew shares a shard with the heaviest test: %v", shards)
		}
	}
	// With no times at all every test weighs the same, so the shards differ by at most one test.
	even := Plan([]string{"TestA", "TestB", "TestC", "TestD", "TestE"}, nil, 2)
	if d := len(even[0]) - len(even[1]); d < -1 || d > 1 {
		t.Errorf("unweighed shards %v are unbalanced", even)
	}
}

func TestPlanWeighsUnknownTestsAtTheMedianNotTheMaxOrMean(t *testing.T) {
	// Three unknown tests at the median (1) fill the second shard to 3, well below TestA; at the mean (7.3) or the max (20)
	// they would crowd the first shard.
	times := map[string]float64{"TestA": 20, "TestB": 1, "TestC": 1}
	shards := Plan([]string{"TestA", "TestB", "TestC", "TestN", "TestM", "TestO"}, times, 2)
	for _, s := range shards {
		if slices.Contains(s, "TestA") && len(s) != 1 {
			t.Errorf("TestA shares a shard: %v", shards)
		}
	}
}

func TestPlanIsStable(t *testing.T) {
	names := []string{"TestC", "TestA", "TestB", "TestD"}
	a := Plan(names, nil, 2)
	b := Plan(slices.Clone(slices.Sorted(slices.Values(names))), nil, 2)
	if !slices.EqualFunc(a, b, slices.Equal) {
		t.Errorf("the plan depends on the order of the list: %v and %v", a, b)
	}
}

func TestPattern(t *testing.T) {
	names := []string{"TestA", "TestAB", "Test.dot", "Test$x"}
	re := regexp.MustCompile(Pattern(names))
	for _, n := range names {
		if !re.MatchString(n) {
			t.Errorf("%s does not match %s", n, re)
		}
	}
	for _, n := range []string{"TestABC", "TestZ", "XTestA", "TestAx", "Testxdot", "Test"} {
		if re.MatchString(n) {
			t.Errorf("%s matches %s", n, re)
		}
	}
}

func TestTimes(t *testing.T) {
	in := map[string]map[string]float64{"p/a": {"TestB": 1.5, "TestA": 0.25}, "p/b": {"TestC": 12}}
	text := FormatTimes(in)
	if want := "p/a TestA 0.250\np/a TestB 1.500\np/b TestC 12.000\n"; text != want {
		t.Errorf("formatted as %q, want %q", text, want)
	}
	back, err := ParseTimes(strings.NewReader("# a comment\n\n" + text))
	if err != nil || back["p/a"]["TestB"] != 1.5 || back["p/b"]["TestC"] != 12 || len(back) != 2 {
		t.Errorf("parsed %v, %v", back, err)
	}
	for _, bad := range []string{"p TestA\n", "p TestA fast\n", "p TestA -1\n", "p TestA 1 extra\n"} {
		if _, err := ParseTimes(strings.NewReader(bad)); err == nil {
			t.Errorf("parsed %q", bad)
		}
	}
}

func TestPartitionCoversEveryItemOnce(t *testing.T) {
	var items []item
	for i := range 17 {
		items = append(items, item{w: float64(i%5) + 0.5, key: "p/" + strings.Repeat("k", i)})
	}
	for n := 1; n <= 20; n++ {
		var got []string
		for _, p := range partition(items, n) {
			for _, it := range p {
				got = append(got, it.key)
			}
		}
		var want []string
		for _, it := range items {
			want = append(want, it.key)
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("n=%d: the parts hold %v, want each of %v once", n, got, want)
		}
	}
}

func TestPartitionBalances(t *testing.T) {
	items := []item{{w: 10, key: "a"}, {w: 9, key: "b"}, {w: 1, key: "c"}, {w: 1, key: "d"}, {w: 1, key: "e"}}
	parts := partition(items, 2)
	var sums []float64
	for _, p := range parts {
		var sum float64
		for _, it := range p {
			sum += it.w
		}
		sums = append(sums, sum)
	}
	if sums[0] != 11 || sums[1] != 11 {
		t.Errorf("loads %v, want 11 and 11: %v", sums, parts)
	}
	reversed := slices.Clone(items)
	slices.Reverse(reversed)
	sameKeys := func(a, b []item) bool {
		return slices.EqualFunc(a, b, func(x, y item) bool { return x.key == y.key })
	}
	if !slices.EqualFunc(parts, partition(reversed, 2), sameKeys) {
		t.Errorf("the parts depend on the order of the items")
	}
}

func TestWholeItemsWeighUnrecordedAtTheMedian(t *testing.T) {
	recorded := map[string]map[string]float64{"x": {".": 8}, "y": {".": 6}, "z": {".": 2}}
	got := wholeItems([]string{"x", "y", "z", "new"}, recorded)
	if got[3].w != 6 || got[0].w != 8 {
		t.Errorf("weights %v, want the unrecorded package at 6", got)
	}
	if got := wholeItems([]string{"new"}, nil); got[0].w != 1 {
		t.Errorf("with nothing recorded a package weighs %v, want 1", got[0].w)
	}
}

func TestTimesFrom(t *testing.T) {
	run := `{"Action":"start","Package":"p/s"}
{"Action":"run","Package":"p/s","Test":"TestA"}
{"Action":"output","Package":"p/s","Test":"TestA","Output":"x\n"}
{"Action":"pass","Package":"p/s","Test":"TestA/sub","Elapsed":50}
{"Action":"pass","Package":"p/s","Test":"TestA","Elapsed":4.5}
{"Action":"skip","Package":"p/s","Test":"TestB","Elapsed":0}
{"Action":"pass","Package":"p/s","Test":"TestA","Elapsed":1}
{"Action":"pass","Package":"p/s","Elapsed":70}
{"Action":"pass","Package":"p/w","Test":"TestC","Elapsed":3}
{"Action":"pass","Package":"p/w","Elapsed":8}
{"Action":"skip","Package":"p/none"}
`
	got, err := TimesFrom(strings.NewReader(run), map[string]bool{"p/s": true})
	want := map[string]map[string]float64{"p/s": {"TestA": 4.5, "TestB": 0}, "p/w": {".": 8}, "p/none": {".": 0}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("TimesFrom = %v, %v; want %v", got, err, want)
	}
	for name, bad := range map[string]string{
		"a failed test":    `{"Action":"fail","Package":"p/w","Test":"TestC","Elapsed":3}`,
		"a failed package": `{"Action":"fail","Package":"p/w","Elapsed":3}`,
		"not json":         `ok  	p/w	0.1s`,
	} {
		if _, err := TimesFrom(strings.NewReader(run+bad+"\n"), nil); err == nil {
			t.Errorf("%s: read as times", name)
		}
	}
}
