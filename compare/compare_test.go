// SPDX-License-Identifier: BSD-3-Clause

package compare

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/ingest/answerer"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/testing/machines"
)

func TestLimitsFor(t *testing.T) {
	t.Parallel()
	members := 7
	rec := &capdir.Limits{LogPages: 1, LogEntries: 3, MaxMembers: &members, MaxLinks: 11, MaxLinkBytes: 13,
		IntervalMS: 9, BackoffBaseMS: 9, BackoffCapMS: 9, Retries: 9, LatencyFactor: 9}
	base := capture.DefaultLimits()
	for _, c := range []struct {
		name string
		rec  *capdir.Limits
		held int
		want func(*capture.Limits)
	}{
		{"a capture's recorded crawl caps, and none of its pacing", rec, 1 << 20, func(l *capture.Limits) {
			l.LogPages, l.LogEntries, l.MaxMembers, l.MaxLinks, l.MaxLinkBytes = 1, 3, 7, 11, 13
		}},
		{"a capture that recorded no member or link caps", &capdir.Limits{LogPages: 0, LogEntries: 0}, 1 << 20,
			func(l *capture.Limits) { l.LogPages, l.LogEntries = 0, 0 }},
		{"a machine past the defaults", nil, 1 << 20, func(l *capture.Limits) {
			l.LogPages, l.LogEntries, l.MaxMembers = 1<<20, 1<<20, 1<<20
		}},
		{"a machine within them", nil, 1, func(*capture.Limits) {}},
	} {
		want := base
		want.Interval, want.LatencyFactor, want.BackoffBase, want.BackoffCap, want.Retries = 0, 0, 0, 0, 0
		c.want(&want)
		if got := limitsFor(c.rec, c.held); got != want {
			t.Errorf("%s: limitsFor = %+v, want %+v", c.name, got, want)
		}
	}
}

func TestEnded(t *testing.T) {
	t.Parallel()
	broken := errors.New("broken")
	var stop *stopped
	if err := ended(capture.Summary{Stop: capdir.StopComplete}, nil); err != nil {
		t.Errorf("a complete capture: ended = %v, want none", err)
	}
	if err := ended(capture.Summary{Exit: 10, Stop: capdir.StopMaxRequests}, nil); !errors.As(err, &stop) ||
		stop.stop != capdir.StopMaxRequests {
		t.Errorf("a capture stopped by its request cap: ended = %v, want its stop", err)
	}
	if err := ended(capture.Summary{Exit: 12, Stop: capdir.StopComplete}, nil); !errors.Is(err, errCapture) {
		t.Errorf("a complete capture that exits otherwise: ended = %v, want errCapture", err)
	}
	if err := ended(capture.Summary{Stop: capdir.StopComplete}, broken); !errors.Is(err, broken) {
		t.Errorf("a capture that fails: ended = %v, want its error", err)
	}
}

// leaping is the real clock read an hour ahead from the first wait armed on it on, with a wait of a second or less ended at
// once: a run whose node read this clock would see an hour of its model's ticks pass while its capture was crawled.
type leaping struct {
	clock.Clock
	ahead atomic.Bool
}

func (l *leaping) Now() time.Time {
	if l.ahead.Load() {
		return l.Clock.Now().Add(time.Hour)
	}
	return l.Clock.Now()
}

func (l *leaping) AfterFunc(d time.Duration, f func()) clock.Timer {
	l.ahead.Store(true)
	if d <= time.Second {
		d = 0
	}
	return l.Clock.AfterFunc(d, f)
}

// A set's node answers as at its capture's instant, however long the run takes: the sensors a model samples over time
// read as captured.
func TestRunHeld(t *testing.T) {
	t.Parallel()
	var out strings.Builder
	err := Run(context.Background(), machines.Own(t), []string{"relay/bmc/L1"}, &out, &leaping{Clock: clock.Real()})
	if err != nil || out.String() != "relay/bmc/L1: same\n" {
		t.Errorf("Run = %v, out %q; want the set the same", err, out.String())
	}
}

// A set's node is held at the instant its capture's bodies show: the later of the capture's start and the latest Timestamp
// of a metric report entry the capture holds, which a refresh during the crawl may put after the start.
func TestHeldAt(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 1, 1, 0, 0, 30, 0, time.UTC)
	report := func(stamps ...string) string {
		var es []string
		for _, s := range stamps {
			es = append(es, `{"MetricValue":"1","Timestamp":"`+s+`"}`)
		}
		return `{"@odata.type":"#MetricReport.v1_5_2.MetricReport","MetricValues":[` + strings.Join(es, ",") + `]}`
	}
	for _, c := range []struct {
		name   string
		bodies []string
		want   time.Time
	}{
		{"no report", []string{`{"Timestamp":"2026-01-01T00:01:00Z"}`}, start},
		{"entries before the start", []string{report("2026-01-01T00:00:17Z", "2026-01-01T00:00:29.999Z")}, start},
		{"an entry after the start", []string{report("2026-01-01T00:00:17Z", "2026-01-01T00:00:31.250+00:00")},
			time.Date(2026, 1, 1, 0, 0, 31, 250e6, time.UTC)},
		{"the latest of two reports", []string{report("2026-01-01T00:00:40Z"), report("2026-01-01T00:00:35Z")},
			time.Date(2026, 1, 1, 0, 0, 40, 0, time.UTC)},
		{"a Timestamp that reads as none", []string{report("2026-01-01T00:09:00", "soon", "")}, start},
		{"entries of a body that is no report", []string{`{"MetricValues":[{"Timestamp":"2026-01-01T00:09:00Z"}]}`}, start},
		{"a body that is no JSON", []string{`{"MetricValues":[{"Timestamp":"2026-01-01T00:09:00Z"}`}, start},
	} {
		t.Run(c.name, func(t *testing.T) {
			var recs []answerer.Record
			for i, b := range c.bodies {
				recs = append(recs, answerer.Record{Path: "/redfish/v1/R" + strconv.Itoa(i), Status: 200, Body: []byte(b)})
			}
			s, _, err := importer.ImportRecords(recs, importer.Options{})
			if err != nil {
				t.Fatal(err)
			}
			if got := heldAt(start, s); !got.Equal(c.want) {
				t.Errorf("held at %v, want %v", got, c.want)
			}
		})
	}
	t.Run("a report declared to give a name twice, which strict JSON refuses", func(t *testing.T) {
		const path = "/redfish/v1/R"
		body := `{"@odata.type":"#MetricReport.v1_5_2.MetricReport","MetricValues":[],` +
			`"MetricValues":[{"Timestamp":"2026-01-01T00:09:00Z"}]}`
		s, _, err := importer.ImportRecords([]answerer.Record{{Path: path, Status: 200, Body: []byte(body)}},
			importer.Options{Defects: map[string]redfish.Fault{path: redfish.DuplicateName}})
		if err != nil {
			t.Fatal(err)
		}
		if got := heldAt(start, s); !got.Equal(start) {
			t.Errorf("held at %v, want the start %v", got, start)
		}
	})
}

// A set whose capture holds a report entry other than its quantity read is served as captured: the entry, which the
// unit served until its next refresh, and its quantity alike.
func TestRunHeldAtEntries(t *testing.T) {
	t.Parallel()
	dir := machines.Crafted(t, machines.Replace("machines/relay.yaml", `MetricValue: "24.500000"`, `MetricValue: "25.000000"`))
	var out strings.Builder
	if err := Run(context.Background(), dir, []string{"relay/bmc/L1"}, &out, clock.Real()); err != nil ||
		out.String() != "relay/bmc/L1: same\n" {
		t.Errorf("Run = %v, out %q; want the set the same", err, out.String())
	}
}

// A reading beside the DataSourceUri of a sensor, captured at another value than the sensor's, read at another instant
// of the crawl, is served as captured at the capture's instant.
func TestRunHeldApart(t *testing.T) {
	t.Parallel()
	dir := machines.Crafted(t, machines.Replace("machines/counted.yaml", "CardTemp, Reading: 40.0}", "CardTemp, Reading: 41.0}"))
	var out strings.Builder
	if err := Run(context.Background(), dir, []string{"counted/bmc/L1"}, &out, clock.Real()); err != nil ||
		out.String() != "counted/bmc/L1: same\n" {
		t.Errorf("Run = %v, out %q; want the set the same", err, out.String())
	}
}

// A controller that tags its bodies has the account collection served tagged in its body as captured, though its members
// are the node's own.
func TestRunAccountsTagged(t *testing.T) {
	t.Parallel()
	dir := machines.Crafted(t, machines.Replace("machines/relay.yaml", "    etag: {digits: 16, quoted: true}\n",
		"    etag: {digits: 16, quoted: true, inBody: true}\n"))
	var out strings.Builder
	if err := Run(context.Background(), dir, []string{"relay/bmc/L1"}, &out, clock.Real()); err != nil ||
		out.String() != "relay/bmc/L1: same\n" {
		t.Errorf("Run = %v, out %q; want the set the same", err, out.String())
	}
}

// cancelling is a writer that cancels the run it is written by once it has been written to.
type cancelling struct {
	strings.Builder
	cancel context.CancelFunc
}

func (c *cancelling) Write(p []byte) (int, error) {
	defer c.cancel()
	return c.Builder.Write(p)
}

// A run ended part way through, as a signal ends it, reports the sets it compared, leaves no capture of its own behind,
// and exits as interrupted.
func TestRunInterrupted(t *testing.T) {
	dir, tmp := machines.Own(t), t.TempDir()
	t.Setenv("TMPDIR", tmp)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := &cancelling{cancel: cancel}
	err := Run(ctx, dir, []string{"boot/bmc/L1", "stage/bmc/L1"}, out, clock.Real())
	if code := exit.Code(err); code != int(ExitInterrupted) || out.String() != "boot/bmc/L1: same\n" {
		t.Errorf("Run = %v (exit %d), out %q; want interrupted after the first set", err, code, out.String())
	}
	if left, err := os.ReadDir(tmp); err != nil || len(left) != 0 {
		t.Errorf("the run left %v behind (%v)", left, err)
	}
}

func TestLine(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		d    Difference
		want string
	}{
		{Difference{systemsAt, "/Name", Value}, "  /redfish/v1/Systems value /Name"},
		{Difference{systemsAt, "", Missing}, "  /redfish/v1/Systems missing"},
		{Difference{systemsAt, "ETag", Header}, "  /redfish/v1/Systems header ETag"},
		{Difference{"/a b", "/x\ny", Value}, `  "/a b" value "/x\ny"`},
		{Difference{"/caf\u00e9", "/\u00e9", Presence}, `  "/caf\u00e9" presence "/\u00e9"`},
	} {
		if got := line(c.d); got != c.want {
			t.Errorf("line(%q) = %q, want %q", c.d, got, c.want)
		}
	}
}

// FuzzLine holds every line to one line of printable ASCII, whatever the path and the place hold.
func FuzzLine(f *testing.F) {
	seeds := [][2]string{{systemsAt, "/Name"}, {"/a b", "/x\ny"}, {"/caf\u00e9", "/\u00e9"}, {"", ""}, {"\x7f", "\xff"}}
	for _, s := range seeds {
		f.Add(s[0], s[1])
	}
	f.Fuzz(func(t *testing.T, path, where string) {
		got := line(Difference{path, where, Value})
		if !strings.HasPrefix(got, "  ") || strings.ContainsFunc(got, func(r rune) bool { return r < 0x20 || r > 0x7e }) {
			t.Errorf("line(%q, %q) = %q, want one line of printable ASCII", path, where, got)
		}
	})
}

func TestReport(t *testing.T) {
	t.Parallel()
	var out strings.Builder
	report(&out, "a/bmc/L1", nil)
	diffs := []Difference{{"/m", "", Missing}}
	for range maxListed {
		diffs = append(diffs, Difference{"/v", "/x", Value})
	}
	report(&out, "b/bmc/L1", diffs)
	want := "a/bmc/L1: same\nb/bmc/L1: 201 differences: missing 1, value 200\n  /m missing\n" +
		strings.Repeat("  /v value /x\n", maxListed-1) + "  and 1 more\n"
	if out.String() != want {
		t.Errorf("report wrote %q, want %q", out.String(), want)
	}
}
