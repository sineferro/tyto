// SPDX-License-Identifier: BSD-3-Clause

package logx

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/config"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/wire"
)

// A non-UTC zone, so a logger that skips the UTC conversion is caught.
var epoch = time.Date(2026, 11, 21, 7, 0, 0, 0, time.FixedZone("EST", -5*3600))

func clk() *clock.Driven { return clock.NewDriven(epoch) }

func lines(t *testing.T, raw string) []map[string]any {
	t.Helper()
	var out []map[string]any
	sc := bufio.NewScanner(strings.NewReader(raw))
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("line is not one JSON object: %q: %v", sc.Text(), err)
		}
		out = append(out, m)
	}
	return out
}

func one(t *testing.T, raw string) map[string]any {
	t.Helper()
	got := lines(t, raw)
	if len(got) != 1 {
		t.Fatalf("got %d lines, want 1: %s", len(got), raw)
	}
	return got[0]
}

// logged logs one Info line with kv through a logger redacting "authorization" and "password".
func logged(t *testing.T, kv ...any) string {
	t.Helper()
	var b bytes.Buffer
	New(&b, clk(), "local", "n", "record", []string{"authorization", "password"}).Info("m", kv...)
	return b.String()
}

func TestLogger(t *testing.T) {
	t.Run("every line carries ts, level, msg, mode, node and component", func(t *testing.T) {
		var b bytes.Buffer
		l := New(&b, clk(), "local", "node-a", "record", nil)
		l.Info("listening", "addr", "127.0.0.1:8443")
		l.Error("upstream failed")
		got := lines(t, b.String())
		if len(got) != 2 {
			t.Fatalf("got %d lines, want 2", len(got))
		}
		for i, level := range []string{"info", "error"} {
			m := got[i]
			if m["mode"] != "local" || m["node"] != "node-a" || m["component"] != "record" || m["level"] != level {
				t.Fatalf("line %d = %v", i, m)
			}
		}
		if got[0]["msg"] != "listening" || got[0]["addr"] != "127.0.0.1:8443" {
			t.Fatalf("first line = %v", got[0])
		}
	})

	t.Run("ts is the injected clock in UTC, with or without groups", func(t *testing.T) {
		var b bytes.Buffer
		d := clk()
		l := New(&b, d, "local", "n", "capture", nil)
		l.Info("first")
		d.Advance(1500 * time.Millisecond)
		l.WithGroup("g").Info("second")
		got := lines(t, b.String())
		if len(got) != 2 || got[0]["ts"] != "2026-11-21T12:00:00Z" || got[1]["ts"] != "2026-11-21T12:00:01.5Z" {
			t.Fatalf("lines = %v; want ts at the driven times, in UTC", got)
		}
		for _, m := range got {
			if _, ok := m["time"]; ok {
				t.Fatalf("line %v also carries slog's wall-clock time", m)
			}
		}
	})

	t.Run("an attribute named time is an ordinary attribute", func(t *testing.T) {
		if m := one(t, logged(t, "time", "noon")); m["time"] != "noon" || m["ts"] == nil {
			t.Fatalf("line = %v", m)
		}
	})

	t.Run("an empty node is still written", func(t *testing.T) {
		var b bytes.Buffer
		New(&b, clk(), "local", "", "capture", nil).Info("start")
		if v, ok := one(t, b.String())["node"]; !ok || v != "" {
			t.Fatalf("node = %v (present %v), want an empty string", v, ok)
		}
	})
}

type selfRedacting struct{ Secret string }

func (selfRedacting) MarshalJSON() ([]byte, error) { return []byte(`{"Secret":"hidden"}`), nil }

type valuer struct{ Secret string }

func (valuer) LogValue() slog.Value { return slog.StringValue("hidden") }

type withFunc struct {
	Password string
	Path     string
	F        func()
}

func TestRedaction(t *testing.T) {
	hdr := wire.Header{Name: "AUTHORIZATION", Value: "Basic SECRET", Raw: "AUTHORIZATION: Basic SECRET"}
	type entry struct {
		Method  string
		Headers []wire.Header
	}
	shapes := map[string][]any{
		"key, any case":          {"Password", "SECRET"},
		"map key":                {"v", map[string]string{"PASSWORD": "SECRET"}},
		"header":                 {"v", hdr},
		"*header":                {"v", &hdr},
		"nested header list":     {"v", [][]wire.Header{{hdr}}},
		"struct field":           {"v", entry{Method: "GET", Headers: []wire.Header{hdr}}},
		"*request":               {"v", &wire.Request{Method: "GET", Target: "/x", Headers: []wire.Header{hdr}}},
		"beside a func field":    {"v", withFunc{Password: "SECRET", Path: "/x", F: func() {}}},
		"group named for it":     {slog.Group("password", slog.String("value", "SECRET"))},
		"nested self-rendering":  {"v", map[string]any{"in": selfRedacting{"SECRET"}}},
		"nested LogValuer":       {"v", struct{ In valuer }{valuer{"SECRET"}}},
		"top-level LogValuer":    {"v", valuer{"SECRET"}},
		"top-level self-renders": {"v", selfRedacting{"SECRET"}},
		"a resolved config":      {"cfg", config.Effective{"token": {Val: "SECRET", From: "env", Secret: true}}},
	}
	for name, kv := range shapes {
		t.Run(name, func(t *testing.T) {
			out := logged(t, kv...)
			if strings.Contains(out, "SECRET") {
				t.Fatalf("secret in output: %s", out)
			}
			one(t, out)
		})
	}
	t.Run("a WithGroup named for a key", func(t *testing.T) {
		var b bytes.Buffer
		New(&b, clk(), "local", "n", "record", []string{"password"}).WithGroup("password").Info("m", "value", "SECRET")
		if strings.Contains(b.String(), "SECRET") {
			t.Fatalf("secret in output: %s", b.String())
		}
	})
	t.Run("everything not secret is kept", func(t *testing.T) {
		out := logged(t, "v", withFunc{Password: "SECRET", Path: "/redfish/v1"}, "h", hdr, "user", "admin")
		for _, kept := range []string{"/redfish/v1", "AUTHORIZATION", "admin", `"Password"`} {
			if !strings.Contains(out, kept) {
				t.Errorf("%s missing: %s", kept, out)
			}
		}
	})
}

func TestValues(t *testing.T) {
	type node struct{ Next *node }
	loop := &node{}
	loop.Next = loop
	var typedNil *wire.Header
	cases := []struct {
		name string
		v    any
		want any // the "v" field, as JSON
	}{
		{"integers keep full precision", struct {
			N int64
			U uint64
		}{-(1<<60 + 1), 1<<60 + 1},
			map[string]any{"N": json.Number("-1152921504606846977"), "U": json.Number("1152921504606846977")}},
		{"an error is its message", errors.New("dial: unexpected EOF"), "dial: unexpected EOF"},
		{"a nested time is UTC", struct{ T time.Time }{epoch}, map[string]any{"T": "2026-11-21T12:00:00Z"}},
		{"bytes are base64", []byte("ab"), "YWI="},
		{"a text marshaler is its text", netip.MustParseAddr("192.0.2.1"), "192.0.2.1"},
		{"json:\"-\" and unexported fields are left out", struct {
			A string `json:"-"`
			b string
			C string `json:"c"`
		}{"x", "y", "z"}, map[string]any{"c": "z"}},
		{"a nil pointer is null", typedNil, nil},
		{"a nil pointer to an error type is null, not a panic", (*exit.Error)(nil), nil},
		{"a value JSON cannot encode is a placeholder", struct {
			F  float64
			Ch chan int
		}{math.NaN(), make(chan int)}, map[string]any{"F": "NaN", "Ch": "[chan]"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			raw := logged(t, "v", c.v)
			dec := json.NewDecoder(strings.NewReader(raw))
			dec.UseNumber() // so precision loss in the test cannot hide one in the logger
			var m map[string]any
			if err := dec.Decode(&m); err != nil {
				t.Fatalf("not JSON: %s", raw)
			}
			if got, _ := json.Marshal(m["v"]); string(got) != mustJSON(t, c.want) {
				t.Fatalf("v = %s, want %s", got, mustJSON(t, c.want))
			}
		})
	}
	t.Run("a cycle ends in a placeholder", func(t *testing.T) {
		if out := logged(t, "v", loop); !strings.Contains(out, "[too deep]") {
			t.Fatalf("output %s lacks the depth placeholder", out)
		}
	})
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
