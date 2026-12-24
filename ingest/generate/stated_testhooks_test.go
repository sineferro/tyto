// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package generate_test

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/ingest/generate"
)

// Rows over bodies bind as they would were each tried at every path and pointer: a row of a literal place tried there
// alone binds the same places, and is refused the same way, beside rows of patterns and over several bodies; and a
// refusal quotes no row.
func FuzzStated(f *testing.F) {
	for _, c := range [][6]string{
		{details[thermal], details[gpuTemp], gpuTemp + "#/Reading", gpuDetails, thermal + "#/Temperatures/0/Missing", "x"},
		{details[thermal], `{"x~y":1,"a":[1,2]}`, thermal + "#/Temperatures/0/ReadingCelsius",
			"/redfish/v1/Chassis/{k}/Thermal#/Temperatures/{i}/ReadingCelsius", c1 + "/Power#/x~0y", "zq9canary"},
		{`{"a":{"b":1}}`, `{"a":{"b":2}}`, thermal + "#/a/b", c1 + "/Power#/a/b", "/redfish/v1/Chassis/1/{p}#/a/b", "q"},
	} {
		f.Add(c[0], c[1], c[2], c[3], c[4], c[5])
	}
	paths := []string{thermal, c1 + "/Power"}
	f.Fuzz(func(t *testing.T, body0, body1, at0, at1, at2, canary string) {
		rs := resources(map[string]string{paths[0]: body0, paths[1]: body1}, nil)
		var rows []platform.StatedRow
		for i, at := range []string{at0, at1, at2} {
			if at != "" {
				source := fmt.Sprintf("q:r%d%s", i, canary)
				if strings.Contains(at, "{") {
					source += "{n}"
				}
				rows = append(rows, stated(at, source))
			}
		}
		b, err := generate.Generate(rs, rows, nums)
		restore := generate.SetLiteralIndex(false)
		every, everyErr := generate.Generate(rs, rows, nums)
		restore()
		switch {
		case (err == nil) != (everyErr == nil) || err != nil && err.Error() != everyErr.Error():
			t.Fatalf("Generate = %v, tried at every place %v", err, everyErr)
		case err == nil && !maps.Equal(placed(b), placed(every)):
			t.Fatalf("bound %v, tried at every place %v", placed(b), placed(every))
		case err != nil && len(canary) > 8 && strings.Contains(err.Error(), canary):
			t.Fatalf("the refusal %q quotes a row", err)
		}
	})
}

// The room rows leave is how many more rows of a literal place each a binding reads beside them: the least of the rows
// left, the tries and the places their patterns leave, two tries and a place to each. As many as it says bind, and
// one more passes a bound; and a row of one place is literal, one with a hole or a selector not.
func TestRoom(t *testing.T) {
	const path = "/redfish/v1/Chassis/1/Sensors/S%02d"
	bodies := map[string]string{}
	var literal []platform.StatedRow
	for i := range 40 {
		at := fmt.Sprintf(path, i)
		bodies[at] = sensor(fmt.Sprintf("S%02d", i), "Temperature", "Cel", "30", 0)
		literal = append(literal, stated(at+"#/Reading", fmt.Sprintf("q:s%d.temp", i)))
	}
	rs := resources(bodies, nil)
	holed := stated("/redfish/v1/Chassis/1/Sensors/{n}#/Thresholds/UpperCritical/Reading", "q:t{n}")
	if !generate.Literal(literal[0]) || generate.Literal(holed) ||
		generate.Literal(stated(gpuDetails, "q:gpu{n}.temp0")) {
		t.Fatal("Literal does not tell a row of one place from one of a pattern")
	}
	if got, want := generate.Room(rs, literal[:3]), generate.RowsLeft(literal[:3]); got != want {
		t.Errorf("Room of literal rows = %d, want the rows left, %d", got, want)
	}
	for name, bound := range map[string]struct {
		places, tries int
		over          error
	}{
		"tries":  {1 << 16, 140, generate.ErrManyTries},
		"places": {50, 1 << 24, generate.ErrManyPlaces},
	} {
		t.Run(name, func(t *testing.T) {
			defer generate.SetStatedBounds(bound.places, bound.tries)()
			rows := []platform.StatedRow{holed}
			room := generate.Room(rs, rows)
			if room <= 0 || room >= len(literal) {
				t.Fatalf("Room = %d, want some room and less than %d", room, len(literal))
			}
			if _, err := generate.Generate(rs, append(rows, literal[:room]...), nums); err != nil {
				t.Errorf("%d literal rows in the room: %v, want them bound", room, err)
			}
			if _, err := generate.Generate(rs, append(rows, literal[:room+1]...), nums); !errors.Is(err, bound.over) {
				t.Errorf("%d literal rows past the room: %v, want them over the bound on %s", room+1, err, name)
			}
			if got := generate.Room(rs, append(rows, literal[:2]...)); got != room-2 {
				t.Errorf("Room beside two literal rows = %d, want %d", got, room-2)
			}
		})
	}
}

// The places rows bind are those a binding reads them to bind, a row read from a set's file as one it states: those of a
// pattern each, the places a row that does not read would bind left out, and none past the tries a binding reads within.
func TestBound(t *testing.T) {
	bodies := map[string]string{}
	for i := range 3 {
		bodies[fmt.Sprintf("/redfish/v1/Chassis/1/Sensors/S%d", i)] = sensor(fmt.Sprintf("S%d", i), "Temperature", "Cel",
			"30", 0)
	}
	rs := resources(bodies, nil)
	holed := platform.StatedRow{At: "/redfish/v1/Chassis/1/Sensors/{n}#/Thresholds/UpperCritical/Reading",
		Source: "q:t{n}"}
	want := map[string]bool{}
	for at := range bodies {
		want[at+"#/Thresholds/UpperCritical/Reading"] = true
	}
	broken := stated("/redfish/v1/Chassis/1/Sensors/S0#/Reading", "q:s0")
	broken.Transform = "no such"
	if got := generate.Bound(rs, []platform.StatedRow{holed, broken}); !maps.Equal(got, want) {
		t.Errorf("Bound = %v, want %v", got, want)
	}
	defer generate.SetStatedBounds(1<<16, 2)()
	if got := generate.Bound(rs, []platform.StatedRow{holed}); len(got) != 0 {
		t.Errorf("Bound past the tries = %v, want none", got)
	}
}

func TestStatedPlacesBounded(t *testing.T) {
	rs := resources(details, nil)
	t.Run("the places rows bind, and the pointers tried, are bounded", func(t *testing.T) {
		row := []platform.StatedRow{stated(gpuDetails, "q:gpu{n}.temp0")}
		defer generate.SetStatedBounds(2, 1<<20)()
		if _, err := generate.Generate(rs, row, nums); err != nil {
			t.Errorf("two places at a bound of two: %v", err)
		}
		generate.SetStatedBounds(1, 1<<20)
		if _, err := generate.Generate(rs, row, nums); !errors.Is(err, generate.ErrManyPlaces) ||
			!errors.Is(err, generate.ErrTooLarge) || indexed.MatchString(err.Error()) {
			t.Errorf("two places at a bound of one: %v, want the rows over the bound on places", err)
		}
		// A row whose place is literal is tried at its own path and pointer alone, so rows of one place each cost a try
		// and a pointer each, however many paths the capture holds; a row with a hole is still tried at every one.
		many := map[string]string{}
		var literal []platform.StatedRow
		for i := range 200 {
			at := fmt.Sprintf("/redfish/v1/Chassis/1/Sensors/S%03d", i)
			many[at] = sensor(fmt.Sprintf("S%03d", i), "Temperature", "Cel", "30", 0)
			literal = append(literal, stated(at+"#/Reading", fmt.Sprintf("q:s%d.temp", i)))
		}
		wide := resources(many, nil)
		generate.SetStatedBounds(1<<16, 2*len(literal))
		if _, err := generate.Generate(wide, literal, nums); err != nil {
			t.Errorf("literal rows at a bound of a try and a pointer each: %v", err)
		}
		holed := append(slices.Clone(literal[1:]),
			stated("/redfish/v1/Chassis/1/Sensors/{s}#/Thresholds/UpperCritical/Reading", "q:t{s}"))
		if _, err := generate.Generate(wide, holed, nums); !errors.Is(err, generate.ErrManyTries) {
			t.Errorf("a row with a hole at that bound: %v, want the rows over the bound", err)
		}
		// One body alone, so its pointers, not the paths after it, meet the bound.
		alone := resources(map[string]string{thermal: details[thermal]}, nil)
		for _, tries := range []int{1, 10} {
			generate.SetStatedBounds(2, tries)
			if _, err := generate.Generate(alone, row, nums); !errors.Is(err, generate.ErrManyTries) ||
				indexed.MatchString(err.Error()) {
				t.Errorf("%d paths and pointers tried at most: %v, want the rows over the bound", tries, err)
			}
		}
	})
}
