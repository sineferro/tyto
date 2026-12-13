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
	known := make([]float64, 0, len(names))
	for _, n := range names {
		if w, ok := times[n]; ok {
			known = append(known, w)
		}
	}
	unknown := 1.0
	if len(known) > 0 {
		slices.Sort(known)
		unknown = known[len(known)/2]
	}
	weight := func(n string) float64 {
		if w, ok := times[n]; ok {
			return w
		}
		return unknown
	}
	sorted := slices.Clone(names)
	slices.SortFunc(sorted, func(a, b string) int {
		if wa, wb := weight(a), weight(b); wa != wb {
			if wa > wb {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	})
	shards := make([][]string, k)
	load := make([]float64, k)
	for _, n := range sorted {
		lightest := 0
		for i := range load {
			if load[i] < load[lightest] {
				lightest = i
			}
		}
		shards[lightest] = append(shards[lightest], n)
		load[lightest] += weight(n)
	}
	return slices.DeleteFunc(shards, func(s []string) bool { return len(s) == 0 })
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
