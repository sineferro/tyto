// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// feed is a shard's stream: each name runs and passes, in the order given, and the package ends as result says.
func feed(pkg, result string, names ...string) []string {
	lines := []string{`{"Action":"start","Package":"` + pkg + `"}`}
	for _, n := range names {
		lines = append(lines,
			`{"Action":"run","Package":"`+pkg+`","Test":"`+n+`"}`,
			`{"Action":"pass","Package":"`+pkg+`","Test":"`+n+`","Elapsed":0.5}`)
	}
	return append(lines, `{"Action":"output","Package":"`+pkg+`","Output":"PASS\n"}`,
		`{"Action":"output","Package":"`+pkg+`","Output":"ok  \t`+pkg+`\t1.0s\n"}`,
		`{"Action":"`+result+`","Package":"`+pkg+`","Elapsed":1.5}`)
}

func collect(t *testing.T, s *state, streams ...[]string) (out []event, problems []string) {
	t.Helper()
	var buf bytes.Buffer
	sink := &jsonSink{w: &buf}
	for _, lines := range streams {
		for _, l := range lines {
			if err := s.handle([]byte(l), sink); err != nil {
				t.Fatal(err)
			}
		}
	}
	problems = s.finish(sink)
	for _, l := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		var ev event
		if err := json.Unmarshal([]byte(l), &ev); err != nil {
			t.Fatalf("line %q: %v", l, err)
		}
		out = append(out, ev)
	}
	return out, problems
}

func packageResults(out []event) (actions []string) {
	for _, ev := range out {
		if ev.Test == "" && (ev.Action == "pass" || ev.Action == "fail" || ev.Action == "skip" || ev.Action == "start") {
			actions = append(actions, ev.Action)
		}
	}
	return actions
}

func TestMergeOneResultForShards(t *testing.T) {
	s := newState("p", []string{"TestA", "TestB", "TestC"})
	out, problems := collect(t, s, feed("p", "pass", "TestA", "TestC"), feed("p", "pass", "TestB"))
	if len(problems) != 0 {
		t.Fatalf("problems %v", problems)
	}
	if got := packageResults(out); len(got) != 1 || got[0] != "pass" {
		t.Errorf("package events %v, want one pass", got)
	}
	var tests, oks int
	for _, ev := range out {
		if ev.Test != "" && ev.Action == "pass" {
			tests++
		}
		if strings.HasPrefix(ev.Output, "ok  \t") {
			oks++
		}
		if ev.Output == "PASS\n" {
			t.Error("a shard's PASS line was passed on")
		}
	}
	if tests != 3 || oks != 1 {
		t.Errorf("%d test results and %d ok lines, want 3 and 1", tests, oks)
	}
}

func TestMergeFailsWhatTheShardsDoNotCover(t *testing.T) {
	for name, c := range map[string]struct {
		streams [][]string
		want    string
	}{
		"a test no shard ran": {[][]string{feed("p", "pass", "TestA"), feed("p", "pass", "TestB")}, "TestC ran 0 times"},
		"a test run twice": {
			[][]string{feed("p", "pass", "TestA", "TestB"), feed("p", "pass", "TestB", "TestC")}, "TestB ran 2 times"},
		"a shard that failed":  {[][]string{feed("p", "pass", "TestA", "TestB", "TestC"), feed("p", "fail")}, ""},
		"a shard without exit": {[][]string{feed("p", "pass", "TestA", "TestB", "TestC")[:5]}, "TestC ran 0 times"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newState("p", []string{"TestA", "TestB", "TestC"})
			out, problems := collect(t, s, c.streams...)
			if got := packageResults(out); got[len(got)-1] != "fail" {
				t.Errorf("package events %v, want a final fail", got)
			}
			if c.want != "" && (len(problems) == 0 || !strings.Contains(strings.Join(problems, "\n"), c.want)) {
				t.Errorf("problems %v, want one saying %q", problems, c.want)
			}
		})
	}
}

func TestMergeKeepsAFailingTest(t *testing.T) {
	s := newState("p", []string{"TestA"})
	lines := []string{
		`{"Action":"run","Package":"p","Test":"TestA"}`,
		`{"Action":"fail","Package":"p","Test":"TestA","Elapsed":0.1}`,
		`{"Action":"fail","Package":"p","Elapsed":0.2}`,
	}
	out, problems := collect(t, s, lines)
	if len(problems) != 0 {
		t.Errorf("problems %v for a test that ran once", problems)
	}
	var seen bool
	for _, ev := range out {
		seen = seen || ev.Test == "TestA" && ev.Action == "fail"
	}
	if got := packageResults(out); !seen || len(got) != 1 || got[0] != "fail" {
		t.Errorf("test fail seen %v, package events %v", seen, got)
	}
}

func TestMergeTimes(t *testing.T) {
	s := newState("p", []string{"TestA", "TestB"})
	collect(t, s, feed("p", "pass", "TestA"), feed("p", "pass", "TestB"))
	if got := s.elapsed["TestA"]; got != 0.5 {
		t.Errorf("TestA took %v, want 0.5", got)
	}
}

func TestTextSinkShowsOnlyFailures(t *testing.T) {
	var buf bytes.Buffer
	sink := &textSink{w: &buf, bufs: map[string][]string{}}
	for _, l := range []string{
		`{"Action":"run","Package":"p","Test":"TestA"}`,
		`{"Action":"output","Package":"p","Test":"TestA","Output":"quiet\n"}`,
		`{"Action":"pass","Package":"p","Test":"TestA"}`,
		`{"Action":"run","Package":"p","Test":"TestB"}`,
		`{"Action":"output","Package":"p","Test":"TestB","Output":"loud\n"}`,
		`{"Action":"fail","Package":"p","Test":"TestB"}`,
		`{"Action":"output","Package":"p","Output":"PASS\n"}`,
		`{"Action":"output","Package":"p","Output":"FAIL\tp\t0.1s\n"}`,
	} {
		var ev event
		if err := json.Unmarshal([]byte(l), &ev); err != nil {
			t.Fatal(err)
		}
		sink.emit(ev, []byte(l))
	}
	if got, want := buf.String(), "loud\nFAIL\tp\t0.1s\n"; got != want {
		t.Errorf("printed %q, want %q", got, want)
	}
}

func TestTextSinkPrintsBuildOutput(t *testing.T) {
	var buf bytes.Buffer
	sink := &textSink{w: &buf, bufs: map[string][]string{}}
	line := `{"ImportPath":"p [p.test]","Action":"build-output","Output":"x.go:3:1: undefined: y\n"}`
	var ev event
	if err := json.Unmarshal([]byte(line), &ev); err != nil {
		t.Fatal(err)
	}
	sink.emit(ev, []byte(line))
	if got, want := buf.String(), "x.go:3:1: undefined: y\n"; got != want {
		t.Errorf("printed %q, want %q", got, want)
	}
}

func TestTextSinkKeepsTestsOfTwoPackagesApart(t *testing.T) {
	var buf bytes.Buffer
	sink := &textSink{w: &buf, bufs: map[string][]string{}}
	for _, l := range []string{
		`{"Action":"output","Package":"p","Test":"TestA","Output":"from p\n"}`,
		`{"Action":"output","Package":"q","Test":"TestA","Output":"from q\n"}`,
		`{"Action":"pass","Package":"q","Test":"TestA"}`,
		`{"Action":"fail","Package":"p","Test":"TestA"}`,
	} {
		var ev event
		if err := json.Unmarshal([]byte(l), &ev); err != nil {
			t.Fatal(err)
		}
		sink.emit(ev, []byte(l))
	}
	if got, want := buf.String(), "from p\n"; got != want {
		t.Errorf("printed %q, want %q", got, want)
	}
}

func TestMergePrintsFailOnce(t *testing.T) {
	failing := []string{
		`{"Action":"output","Package":"p","Output":"FAIL\n"}`,
		`{"Action":"output","Package":"p","Output":"FAIL\tp\t0.1s\n"}`,
		`{"Action":"fail","Package":"p","Elapsed":0.1}`,
	}
	s := newState("p", nil)
	out, _ := collect(t, s, failing, failing)
	var fails int
	for _, ev := range out {
		if strings.HasPrefix(ev.Output, "FAIL") {
			fails++
		}
	}
	if fails != 1 {
		t.Errorf("%d FAIL lines, want the merged package's one", fails)
	}
}

func TestMergeShowsCachedOnlyWhenEveryShardWas(t *testing.T) {
	shard := func(took string) []string {
		return []string{
			`{"Action":"output","Package":"p","Output":"ok  \tp\t` + took + `\n"}`,
			`{"Action":"pass","Package":"p","Elapsed":0}`,
		}
	}
	for name, c := range map[string]struct {
		streams [][]string
		want    string
	}{
		"all cached": {[][]string{shard("(cached)"), shard("(cached)")}, "ok  \tp\t(cached)\n"},
		"one ran":    {[][]string{shard("(cached)"), shard("0.4s")}, "ok  \tp\t0.000s\n"},
	} {
		t.Run(name, func(t *testing.T) {
			out, _ := collect(t, newState("p", nil), c.streams...)
			var got string
			for _, ev := range out {
				if strings.HasPrefix(ev.Output, "ok  ") {
					got = ev.Output
				}
			}
			if got != c.want {
				t.Errorf("printed %q, want %q", got, c.want)
			}
		})
	}
}

// A test the binary's timeout cut short never ends, so its output, the timeout's goroutine dump among it, shows only
// when its package fails; a package that passes drops it, as no test can be left running then.
func TestTextSinkShowsUnfinishedTestsOfAFailedPackage(t *testing.T) {
	for _, c := range []struct {
		end, want string
	}{
		{`{"Action":"output","Package":"p","Output":"FAIL\tp\t600.1s\n"}`, "hung\ndump\nFAIL\tp\t600.1s\n"},
		{`{"Action":"output","Package":"p","Output":"ok  \tp\t0.1s\n"}`, "ok  \tp\t0.1s\n"},
	} {
		var buf bytes.Buffer
		sink := &textSink{w: &buf, bufs: map[string][]string{}}
		for _, l := range []string{
			`{"Action":"run","Package":"p","Test":"TestA"}`,
			`{"Action":"output","Package":"p","Test":"TestA","Output":"hung\n"}`,
			`{"Action":"output","Package":"p","Test":"TestA","Output":"dump\n"}`,
			`{"Action":"output","Package":"q","Test":"TestB","Output":"other package\n"}`,
			c.end,
		} {
			var ev event
			if err := json.Unmarshal([]byte(l), &ev); err != nil {
				t.Fatal(err)
			}
			sink.emit(ev, []byte(l))
		}
		if got := buf.String(); got != c.want {
			t.Errorf("printed %q, want %q", got, c.want)
		}
	}
}
