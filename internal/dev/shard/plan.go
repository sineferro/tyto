// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Plan splits names into at most k sets of disjoint tests, each about as slow as the others by the recorded times, longest
// first onto the lightest set. A test with no recorded time weighs the median of the recorded ones, or 1 when none is.
// The result depends on the names and times, not on the order names come in, so an unchanged package keeps its sets and
// its test cache.
func Plan(names []string, times map[string]float64, k int) [][]string {
	k = max(1, min(k, len(names)))
	sets := make([][]string, 0, k)
	for _, part := range partition(weighed(names, func(n string) (float64, bool) { w, ok := times[n]; return w, ok }), k) {
		var set []string
		for _, it := range part {
			set = append(set, it.key)
		}
		sets = append(sets, set)
	}
	return slices.DeleteFunc(sets, func(s []string) bool { return len(s) == 0 })
}

// weighed is an item for each key, of its recorded time, or where it has none of the median of the others', or 1.
func weighed(keys []string, recorded func(key string) (float64, bool)) []item {
	var known []float64
	for _, k := range keys {
		if w, ok := recorded(k); ok {
			known = append(known, w)
		}
	}
	unknown := 1.0
	if len(known) > 0 {
		slices.Sort(known)
		unknown = known[len(known)/2]
	}
	items := make([]item, len(keys))
	for i, k := range keys {
		w, ok := recorded(k)
		if !ok {
			w = unknown
		}
		items[i] = item{w: w, key: k}
	}
	return items
}

// Pattern is the -run expression that selects exactly the named top-level tests.
func Pattern(names []string) string {
	quoted := make([]string, len(names))
	for i, n := range names {
		quoted[i] = regexp.QuoteMeta(n)
	}
	return "^(" + strings.Join(quoted, "|") + ")$"
}

// ParseTimes reads recorded times: one "package test seconds" line each, blank lines and # comments skipped.
func ParseTimes(r io.Reader) (map[string]map[string]float64, error) {
	times := map[string]map[string]float64{}
	sc := bufio.NewScanner(r)
	for line := 1; sc.Scan(); line++ {
		text := strings.TrimSpace(sc.Text())
		if text == "" || text[0] == '#' {
			continue
		}
		f := strings.Fields(text)
		if len(f) != 3 {
			return nil, fmt.Errorf("line %d: want package, test and seconds", line)
		}
		secs, err := strconv.ParseFloat(f[2], 64)
		if err != nil || secs < 0 {
			return nil, fmt.Errorf("line %d: %q is not a time", line, f[2])
		}
		if times[f[0]] == nil {
			times[f[0]] = map[string]float64{}
		}
		times[f[0]][f[1]] = secs
	}
	return times, sc.Err()
}

// FormatTimes is ParseTimes's inverse, sorted so that a rerun changes only the numbers.
func FormatTimes(times map[string]map[string]float64) string {
	var b strings.Builder
	for _, pkg := range slices.Sorted(maps.Keys(times)) {
		names := slices.Collect(maps.Keys(times[pkg]))
		sort.Strings(names)
		for _, n := range names {
			fmt.Fprintf(&b, "%s %s %.3f\n", pkg, n, times[pkg][n])
		}
	}
	return b.String()
}

// TimesFrom reads the times of a go test -json run: each top-level test of a sharded package, and the whole run of any
// other package as the test ".". A run that failed is refused, as a failed run records nothing.
func TimesFrom(r io.Reader, sharded map[string]bool) (map[string]map[string]float64, error) {
	times := map[string]map[string]float64{}
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, 1<<20)
	for line := 1; sc.Scan(); line++ {
		var ev event
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			return nil, fmt.Errorf("line %d is not go test -json", line)
		}
		if ev.Action == "fail" {
			return nil, fmt.Errorf("line %d: the run failed", line)
		}
		name := ev.Test
		switch {
		case ev.Action != "pass" && ev.Action != "skip", strings.Contains(name, "/"), sharded[ev.Package] == (name == ""):
			continue
		case name == "":
			name = "."
		}
		if times[ev.Package] == nil {
			times[ev.Package] = map[string]float64{}
		}
		times[ev.Package][name] = max(times[ev.Package][name], ev.Elapsed)
	}
	return times, sc.Err()
}
