// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/internal/marker"
	"github.com/sineferro/tyto/record"
	"github.com/sineferro/tyto/testing/testkit"
)

// A run's trace is held to the limits its readers take: past them its lines are lost to one gap, the stop is still
// written, and the trace reads whole under them.
func TestTraceLimit(t *testing.T) {
	lim := trace.Limits{Lines: 12, Bytes: 1 << 30, Cost: 1 << 30}
	t.Run("lines past the trace's limits are lost to a gap before the stop, and the trace reads under them",
		func(t *testing.T) {
			defer limitTrace(t, lim)()
			var log bytes.Buffer
			r := newRig(t, script(answer("GET", "/redfish/v1/", 200, `{"a":1}`)), func(p *record.Proxy) {
				p.Log = &log
			})
			for range 10 {
				okExchange(t, r, get("/redfish/v1/", r.run.Addr()))
			}
			tr, e := r.stop()
			lost := 0
			for _, g := range tr.Gaps {
				lost += g.Lost
			}
			// The writer keeps room for a gap, the role, a gap and the stop.
			if len(tr.Lines) != 8 || lost != 2 || len(tr.Gaps) != 1 || tr.Stop == nil || e.code != 10 {
				t.Errorf("%d lines, %d lost in %d gaps, stop %v, exit %d; want 8, 2 in one gap, a stop and 10",
					len(tr.Lines), lost, len(tr.Gaps), tr.Stop != nil, e.code)
			}
			f, err := os.Open(filepath.Join(r.out, trace.File))
			testkit.Must(t, err)
			defer f.Close()
			if _, err := trace.Read(f, lim); err != nil {
				t.Errorf("the trace read under its limits: %v", err)
			}
			if !strings.Contains(log.String(), "the trace is at its limits") {
				t.Errorf("the run's log %q does not say the trace reached its limits", log.String())
			}
			es, err := os.ReadDir(filepath.Join(r.out, "bodies"))
			testkit.Must(t, err)
			if len(es) != len(tr.Lines) {
				t.Errorf("%d sidecars for the %d lines kept, each with a body; want no sidecar a line does not name",
					len(es), len(tr.Lines))
			}
		})
	t.Run("within the trace's limits every line is written", func(t *testing.T) {
		defer limitTrace(t, lim)()
		var log bytes.Buffer
		r := newRig(t, script(), func(p *record.Proxy) { p.Log = &log })
		for range 8 {
			okExchange(t, r, get("/redfish/v1/", r.run.Addr()))
		}
		tr := r.finish()
		if len(tr.Lines) != 8 || len(tr.Gaps) != 0 {
			t.Errorf("%d lines and %d gaps, want 8 and none", len(tr.Lines), len(tr.Gaps))
		}
		if strings.Contains(log.String(), "at its limits") {
			t.Errorf("the run's log %q says the trace reached its limits", log.String())
		}
	})
}

// A run serves a bounded number of client connections at once: those past them are closed unanswered and counted lost,
// so that the trace, the log and the exit say the record is not whole, and those at the cap are still served.
func TestConnectionCap(t *testing.T) {
	defer limitConns(t, 2)()
	var log bytes.Buffer
	r := newRig(t, script(), func(p *record.Proxy) { p.Log = &log })
	var held []*bufio.Reader
	var conns []net.Conn
	for range 2 {
		c := r.sent(keptGet("/redfish/v1/", r.run.Addr()))
		br := bufio.NewReader(c)
		frameOne(t, br, "GET")
		held, conns = append(held, br), append(conns, c)
	}
	for range 2 {
		if c, err := tls.DialWithDialer(&net.Dialer{Timeout: failsafe}, "tcp", r.run.Addr(), r.clientTLS()); err == nil {
			r.track(c)
			t.Error("a connection past the cap was taken")
		}
	}
	for i, c := range conns {
		send(t, c, keptGet("/redfish/v1/", r.run.Addr()))
		frameOne(t, held[i], "GET")
	}
	tr, e := r.stop()
	if len(tr.Lines) != 4 {
		t.Errorf("%d lines, want the four served", len(tr.Lines))
	}
	// A line answered before the first was turned away may yet be written between the two.
	lost := 0
	for _, g := range tr.Gaps {
		lost += g.Lost
	}
	if lost != 2 {
		t.Errorf("gaps %+v, want the two connections turned away counted lost", tr.Gaps)
	}
	if e.code != 10 || e.err == nil || !strings.Contains(e.err.Error(), "past the cap") {
		t.Errorf("the run ended %d (%v), want 10 for connections past the cap", e.code, e.err)
	}
	if got := strings.Count(log.String(), "past the cap"); got != 1 {
		t.Errorf("the run's log %q says %d times that connections were turned away, want once", log.String(), got)
	}
}

// A run stores at most what verify takes: its trace and its sidecars together held to the trace's bytes.
func TestStoredLimit(t *testing.T) {
	t.Run("bodies past the bytes of the trace and its sidecars stop the recording as the trace's limits do; verify takes it",
		func(t *testing.T) { storedToLimit(t, nil) })
	t.Run("a run's bodies are stored to no more than verify takes, the trace's bytes", func(t *testing.T) {
		if record.DefaultLimits.Stored > trace.RunLimits.Bytes {
			t.Errorf("a run stores %d bytes of bodies, past the %d verify takes", record.DefaultLimits.Stored,
				trace.RunLimits.Bytes)
		}
	})
}

// storedToLimit has ten answers whose bodies together pass the trace's bytes recorded, with stall, where given, holding
// the run's writer back until it releases it once they are done, and checks that the first are kept and the rest lost
// in one gap, that the run stops at the limit and says so, that the trace and its sidecars keep within it, and that
// verify takes them.
func storedToLimit(t *testing.T, stall func(*testing.T) (release func())) {
	t.Helper()
	const most = 64 << 10
	defer limitTrace(t, trace.Limits{Lines: 1 << 20, Bytes: most, Cost: 1 << 30})()
	var log bytes.Buffer
	r := newRig(t, script(answer("GET", "/redfish/v1/", 200, `{"a":"`+strings.Repeat("plain words ", 1<<10)+`"}`)),
		func(p *record.Proxy) { p.Log = &log })
	release := func() {}
	if stall != nil {
		release = stall(t)
	}
	for range 10 {
		okExchange(t, r, get("/redfish/v1/", r.run.Addr()))
	}
	release()
	tr, e := r.stop()
	lost := 0
	for _, g := range tr.Gaps {
		lost += g.Lost
	}
	if len(tr.Lines) == 0 || len(tr.Lines)+lost != 10 || len(tr.Gaps) != 1 || tr.Stop == nil || e.code != 10 {
		t.Errorf("%d lines, %d lost in %d gaps, stop %v, exit %d; want some kept, the rest in one gap, a stop, 10",
			len(tr.Lines), lost, len(tr.Gaps), tr.Stop != nil, e.code)
	}
	if !strings.Contains(log.String(), "the trace is at its limits") {
		t.Errorf("the run's log %q does not say the trace reached its limits", log.String())
	}
	heldTo(t, r.out, most)
}

// heldTo fails t when the trace in dir and its sidecars hold more than most bytes, or verify does not pass it.
func heldTo(t *testing.T, dir string, most int64) {
	t.Helper()
	var total int64
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() == marker.Name || d.Name() == record.DebugFile {
			return err
		}
		info, err := d.Info()
		total += info.Size()
		return err
	})
	if err != nil || total > most {
		t.Errorf("the trace and its sidecars hold %d bytes (%v), past %d", total, err, most)
	}
	if code, stderr := vetted(t, dir); code != 0 {
		t.Errorf("verify exited %d (%q), want 0", code, stderr)
	}
}
