// SPDX-License-Identifier: BSD-3-Clause

package capture

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/marker"
)

// hostLines is a capture's lines of a first run that read the Systems collection of n members and each member, its
// body padded by pad bytes, before and after a crawl line; and the writer holding them.
func hostLines(t *testing.T, n, pad int) (*capdir.Writer, []capdir.Request) {
	t.Helper()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	w, err := capdir.Create(t.TempDir(), marker.Capture,
		capdir.Capture{Tool: "x", Start: now, End: now, Logout: "none", Pass2: "none"})
	if err != nil {
		t.Fatal(err)
	}
	var lines []capdir.Request
	add := func(phase capdir.Phase, url, body string) {
		hs := [][2]string{{"Content-Type", "application/json"}}
		r := capdir.Request{Seq: len(lines) + 1, Phase: phase, Method: "GET", URL: url, Status: 200, Reason: "OK",
			ReqHeaders: [][2]string{}, RespHeaders: hs}
		if r.Body, err = w.Body(r.Seq, hs, strings.NewReader(body)); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, r)
	}
	var members []string
	for i := range n {
		members = append(members, fmt.Sprintf(`{"@odata.id":"%s/%d"}`, defaultSystems, i))
	}
	add("host", defaultSystems, `{"Members":[`+strings.Join(members, ",")+`]}`)
	system := func(i int) string {
		return fmt.Sprintf(`{"PowerState":"On","Name":"RELAY_%d","Pad":"%s"}`, i, strings.Repeat("x", pad))
	}
	for i := range n {
		add("host", fmt.Sprintf("%s/%d", defaultSystems, i), system(i))
	}
	add("crawl", "/redfish/v1/Chassis", `{}`)
	for i := range n {
		add("host", fmt.Sprintf("%s/%d", defaultSystems, i), system(i))
	}
	return w, lines
}

// A resume keeps of each system an earlier run read only what the host state is rebuilt from, so the bodies of every
// system are never held at once; the state rebuilt is the one the bodies give.
func TestResumeHoldsHostFacts(t *testing.T) {
	w, lines := hostLines(t, 3, 1<<20)
	s := &state{r: &Run{Relay: "RELAY_", Limits: Limits{MaxBody: 64 << 20, MaxLinks: 1000, MaxLinkBytes: 1 << 20}}, w: w}
	p, err := s.byStep(lines)
	if err != nil {
		t.Fatal(err)
	}
	for name, held := range map[string]map[string]*reply{"start": p.startHost, "end": p.endHost} {
		if len(held) != 3 {
			t.Fatalf("%s: %d systems, want 3", name, len(held))
		}
		for id, rep := range held {
			if rep.resp == nil || len(rep.resp.Body) > 256 {
				t.Errorf("%s %s: a body of %d bytes held, want what the state needs alone", name, id, len(rep.resp.Body))
			}
		}
		ids, _ := s.members(t.Context(), p.members)
		states, relays, _ := s.powerStates(t.Context(), ids, held)
		if len(states) != 3 || states[defaultSystems+"/1"] != "On" || len(relays) != 3 {
			t.Errorf("%s: states %v, relays %v; want each On and a relay", name, states, relays)
		}
	}
}

// A host line whose body cannot be read back refuses the resume.
func TestResumeHostUnreadable(t *testing.T) {
	w, lines := hostLines(t, 2, 16)
	lines[1].Body.SHA256 = strings.Repeat("0", 64)
	s := &state{r: &Run{Relay: "RELAY_", Limits: Limits{MaxBody: 64 << 20, MaxLinks: 1000, MaxLinkBytes: 1 << 20}}, w: w}
	if _, err := s.byStep(lines); err == nil {
		t.Error("a host body that cannot be read back was taken")
	}
}

// The host phase follows at most maxSystems members of the Systems collection; the rest have no state.
func TestSystemsFollowed(t *testing.T) {
	w, lines := hostLines(t, maxSystems+1, 0)
	s := &state{r: &Run{Relay: "RELAY_", Limits: Limits{MaxBody: 64 << 20, MaxLinks: 100000, MaxLinkBytes: 64 << 20}}, w: w}
	p, err := s.byStep(lines)
	if err != nil {
		t.Fatal(err)
	}
	ids, _ := s.members(t.Context(), p.members)
	states, _, _ := s.powerStates(t.Context(), ids, p.startHost)
	if states[ids[maxSystems-1]] != "On" || states[ids[maxSystems]] != "" {
		t.Errorf("the last member within the cap %q, the one past it %q; want On and none",
			states[ids[maxSystems-1]], states[ids[maxSystems]])
	}
}

// A run that names no relay takes none, whatever its systems are called.
func TestNoRelayNamed(t *testing.T) {
	w, lines := hostLines(t, 3, 0)
	s := &state{r: &Run{Limits: Limits{MaxBody: 64 << 20, MaxLinks: 1000, MaxLinkBytes: 1 << 20}}, w: w}
	p, err := s.byStep(lines)
	if err != nil {
		t.Fatal(err)
	}
	ids, _ := s.members(t.Context(), p.members)
	if states, relays, _ := s.powerStates(t.Context(), ids, p.startHost); len(states) != 3 || len(relays) != 0 {
		t.Errorf("states %v, relays %v; want three systems and no relay", states, relays)
	}
}
