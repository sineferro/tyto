// SPDX-License-Identifier: BSD-3-Clause

package compare

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/encoding/jsondoc"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/capture"
	"github.com/sineferro/roost/format/capdir"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/program/exit"
	"github.com/sineferro/roost/start/importer"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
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
		// A capture taken before the member cap was recorded followed every member, which its answers bound.
		{"a capture that recorded no member or link caps", &capdir.Limits{LogPages: 0, LogEntries: 0}, 1 << 20,
			func(l *capture.Limits) { l.LogPages, l.LogEntries, l.MaxMembers = 0, 0, 1<<20 }},
		{"a capture that recorded no member cap, of fewer answers than the default", &capdir.Limits{}, 1,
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

// A set's node answers as at its first sample past its capture's instant, however long the run takes: the sensors a model
// samples over time read as captured.
func TestRunHeld(t *testing.T) {
	t.Parallel()
	var out strings.Builder
	err := Run(context.Background(), alone(t, "relay"), []string{"relay/bmc/L1"}, &out, &leaping{Clock: clock.Real()})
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
			importer.Options{Defects: map[string]jsondoc.Fault{path: jsondoc.DuplicateName}})
		if err != nil {
			t.Fatal(err)
		}
		if got := heldAt(start, s); !got.Equal(start) {
			t.Errorf("held at %v, want the start %v", got, start)
		}
	})
}

// A set whose capture holds a report entry other than its quantity read is the same: the unit served the entry until its next
// refresh.
func TestRunHeldAtEntries(t *testing.T) {
	t.Parallel()
	dir := alone(t, "relay", machines.Replace("machines/relay.yaml", `MetricValue: "24.500000"`, `MetricValue: "25.000000"`))
	var out strings.Builder
	if err := Run(context.Background(), dir, []string{"relay/bmc/L1"}, &out, clock.Real()); err != nil ||
		out.String() != "relay/bmc/L1: same\n" {
		t.Errorf("Run = %v, out %q; want the set the same", err, out.String())
	}
}

// A reading beside the DataSourceUri of a sensor, captured at another value than the sensor's, read at another instant
// of the crawl, is no difference.
func TestRunHeldApart(t *testing.T) {
	t.Parallel()
	dir := alone(t, "counted", machines.Replace("machines/counted.yaml", "CardTemp, Reading: 40.0}", "CardTemp, Reading: 41.0}"))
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
	dir := alone(t, "relay", machines.Replace("machines/relay.yaml", "    etag: {digits: 16, quoted: true}\n",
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
	// Ended before, it ends in the check of the roost, and never comes to the set that the roost lacks.
	if code := exit.Code(Run(ctx, dir, []string{"no/such/set"}, io.Discard, clock.Real())); code != int(ExitInterrupted) {
		t.Errorf("a run that had ended exits %d, want %d", code, ExitInterrupted)
	}
}

// hangingUp is an output that has the process sent a hangup at each write, and goes on once it came.
type hangingUp struct{ came chan os.Signal }

func (h hangingUp) Write(p []byte) (int, error) {
	if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
		return 0, err
	}
	<-h.came
	return len(p), nil
}

// A terminal that closes ends a run as an interrupt does, so that no capture is left behind.
func TestRunHungUp(t *testing.T) {
	came := make(chan os.Signal, 1)
	signal.Notify(came, syscall.SIGHUP) // or a hangup that Run does not take would end the tests
	defer signal.Stop(came)
	err := Run(t.Context(), machines.Own(t), []string{"boot/bmc/L1", "stage/bmc/L1"}, hangingUp{came}, clock.Real())
	if code := exit.Code(err); code != int(ExitInterrupted) {
		t.Errorf("Run = %v (exit %d), want interrupted", err, code)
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

// alone is a copy of tyto's own test roost that holds the platform tree named, the machines of it, and no scenario or site, with
// the changes made, so that a case about one set neither checks nor starts the rest.
func alone(t *testing.T, tree string, changes ...machines.Change) string {
	t.Helper()
	rest := func(dir string) error {
		for _, d := range []string{"scenarios", "tools", "goldens", "plants", "halls", "racks", "devices"} {
			if err := os.RemoveAll(filepath.Join(dir, d)); err != nil {
				return err
			}
		}
		trees, err := filepath.Glob(filepath.Join(dir, "platforms", "*"))
		if err != nil {
			return err
		}
		for _, d := range trees {
			if filepath.Base(d) != tree {
				if err := os.RemoveAll(d); err != nil {
					return err
				}
			}
		}
		files, err := filepath.Glob(filepath.Join(dir, "machines", "*.yaml"))
		if err != nil {
			return err
		}
		for _, f := range files {
			b, err := os.ReadFile(f)
			if err != nil {
				return err
			}
			if !strings.Contains("\n"+string(b), "\nplatform: "+tree+"\n") {
				if err := os.Remove(f); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return machines.Crafted(t, append([]machines.Change{rest}, changes...)...)
}

// stageEdited is tyto's own roost with the stage tree's primary capture a sanitized crawl of the stage machine, the machine
// gone, and the capture's lines as edit leaves them, given the capture's directory.
func stageEdited(t *testing.T, edit func(capture string, lines []capdir.Request) []capdir.Request) string {
	t.Helper()
	return capturedEdited(t, "stage", "plain", "captures: [{machine: stage}]", "captures: [{sanitized: stagecap}]", edit)
}

// capturedEdited is stageEdited of tree m, whose set's captures read listed until they read held, of a crawl of the
// machine m read as family.
func capturedEdited(t *testing.T, m, family, listed, held string,
	edit func(capture string, lines []capdir.Request) []capdir.Request) string {
	t.Helper()
	dir := alone(t, m, machines.Captured(m, m+"cap", family),
		machines.Replace("platforms/"+m+"/controllers/bmc/L1.yaml", listed, held), machines.Remove("machines/"+m+".yaml"))
	capture := filepath.Join(dir, "captures", "sanitized", m+"cap")
	data, err := os.ReadFile(filepath.Join(capture, "requests.jsonl"))
	testkit.Must(t, err)
	var lines []capdir.Request
	for l := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
		var r capdir.Request
		testkit.Must(t, json.Unmarshal([]byte(l), &r))
		lines = append(lines, r)
	}
	var out bytes.Buffer
	for _, r := range edit(capture, lines) {
		l, err := json.Marshal(r)
		testkit.Must(t, err)
		out.Write(append(l, '\n'))
	}
	testkit.Must(t, os.WriteFile(filepath.Join(capture, "requests.jsonl"), out.Bytes(), 0o600))
	return dir
}

// rewritten writes body as the body of the line r of the capture, and gives r its length as the length that came.
func rewritten(t *testing.T, capture string, r *capdir.Request, body []byte) {
	t.Helper()
	testkit.Must(t, os.WriteFile(filepath.Join(capture, r.Body.File), body, 0o600))
	sum := sha256.Sum256(body)
	r.Body.Len, r.Body.SHA256 = len(body), hex.EncodeToString(sum[:])
	for i, h := range r.RespHeaders {
		if strings.EqualFold(h[0], "Content-Length") {
			r.RespHeaders[i][1] = strconv.Itoa(len(body))
		}
	}
}

// systemsLine is the index of the crawl's read of the systems collection among lines.
func systemsLine(t *testing.T, lines []capdir.Request) int {
	t.Helper()
	i := slices.IndexFunc(lines, func(r capdir.Request) bool {
		return r.Phase == capdir.PhaseCrawl && r.URL == "/redfish/v1/Systems" && r.Body != nil
	})
	if i < 0 {
		t.Fatal("the capture never read the systems collection")
	}
	return i
}

// pagedStage is the roost whose capture holds the systems collection over held pages of a collection of three, each page
// linking the next.
func pagedStage(t *testing.T, held int) string {
	t.Helper()
	return stageEdited(t, func(capture string, lines []capdir.Request) []capdir.Request {
		i := systemsLine(t, lines)
		var members struct{ Members []json.RawMessage }
		b, err := os.ReadFile(filepath.Join(capture, lines[i].Body.File))
		testkit.Must(t, err)
		testkit.Must(t, json.Unmarshal(b, &members))
		body := func(skip int) []byte {
			member := string(members.Members[0])
			if skip > 0 {
				member = `{"@odata.id": "` + systemsAt + `/` + strconv.Itoa(skip+1) + `"}`
			}
			p := `{"@odata.id": "` + systemsAt + `", "Name": "Systems", "Members@odata.count": 3, "Members": [` + member + `]`
			if skip < 2 {
				p += `, "Members@odata.nextLink": "` + systemsAt + `?$skip=` + strconv.Itoa(skip+1) + `"`
			}
			return []byte(p + "}")
		}
		rewritten(t, capture, &lines[i], body(0))
		seq := lines[len(lines)-1].Seq
		for skip := 1; skip < held; skip++ {
			p := lines[i]
			seq++
			p.Seq, p.URL = seq, systemsAt+"?$skip="+strconv.Itoa(skip)
			p.RespHeaders = slices.Clone(lines[i].RespHeaders)
			p.Body = &capdir.Body{File: "bodies/" + strconv.Itoa(seq) + ".json"}
			rewritten(t, capture, &p, body(skip))
			lines = append(lines, p)
		}
		return lines
	})
}

func TestRunPaged(t *testing.T) {
	t.Parallel()
	t.Run("T-ROOST-078", func(t *testing.T) {
		for _, c := range []struct {
			name string
			held int
			want string
		}{
			{"a collection captured over three pages, each held to its own page", 3, "stage/bmc/L1: same\n"},
			{"a page the capture never held, which the page before links", 2,
				"stage/bmc/L1: 1 differences: query 1\n  " + systemsAt + "?$skip=2 query\n"},
		} {
			t.Run(c.name, func(t *testing.T) {
				t.Parallel()
				var out strings.Builder
				err := Run(context.Background(), pagedStage(t, c.held), []string{"stage/bmc/L1"}, &out, clock.Real())
				if out.String() != c.want {
					t.Errorf("Run = %v, out %q; want %q", err, out.String(), c.want)
				}
			})
		}
	})
}

// A machine beside a sanitized capture is held to list as many members of a collection as the capture does on all its pages,
// where its own body says that more belong to it.
func TestRunCutMachine(t *testing.T) {
	t.Parallel()
	const listed = "collection: {type: ComputerSystemCollection, name: Systems, members: [/redfish/v1/Systems/1]}"
	first := `body: {"@odata.type": "#ComputerSystemCollection.ComputerSystemCollection", Name: Systems, ` +
		`Members: [{"@odata.id": /redfish/v1/Systems/1}], "Members@odata.count": 3, ` +
		`"Members@odata.nextLink": "/redfish/v1/Systems?$skip=1"}`
	const cut = "stage/bmc/L1: 1 differences: cut 1\n  " + systemsAt + " cut machines/beside.yaml\n"
	for _, c := range []struct {
		name, captures, systems, want string
		held                          int
		code                          exit.Kind
	}{
		{"its first page alone", "{sanitized: stagecap}, {machine: beside}", first, cut, 3, ExitDiffers},
		{"fewer members and no more by its own count", "{sanitized: stagecap}, {machine: beside}", listed,
			"stage/bmc/L1: same\n", 3, exit.OK},
		{"its first page, which is all the capture has", "{sanitized: stagecap}, {machine: beside}", first,
			"stage/bmc/L1: 1 differences: query 1\n  " + systemsAt + "?$skip=1 query\n", 1, ExitDiffers},
		{"its first page, as the primary itself", "{machine: beside}, {sanitized: stagecap}", first,
			"stage/bmc/L1: 1 differences: query 1\n  " + systemsAt + "?$skip=1 query\n", 3, ExitDiffers},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			machine, err := os.ReadFile(filepath.Join(machines.Own(t), "machines", "stage.yaml"))
			testkit.Must(t, err)
			if strings.Count(string(machine), listed) != 1 {
				t.Fatal("the stage machine lists its systems otherwise")
			}
			dir := pagedStage(t, c.held)
			testkit.Must(t, os.WriteFile(filepath.Join(dir, "machines", "beside.yaml"),
				[]byte(strings.Replace(string(machine), listed, c.systems, 1)), 0o600))
			file := filepath.Join(dir, "platforms/stage/controllers/bmc/L1.yaml")
			set, err := os.ReadFile(file)
			testkit.Must(t, err)
			testkit.Must(t, os.WriteFile(file, []byte(strings.Replace(string(set), "{sanitized: stagecap}", c.captures, 1)),
				0o600))
			var out strings.Builder
			err = Run(context.Background(), dir, []string{"stage/bmc/L1"}, &out, clock.Real())
			if out.String() != c.want || exit.Code(err) != int(c.code) {
				t.Errorf("Run = %v, out %q; want %d, %q", err, out.String(), c.code, c.want)
			}
		})
	}
}

// A family that answers its queries only after a delay is compared on its pages as they are captured: the node's time
// stands still through a compare, and a query that waited on it would never be answered.
func TestRunPagedAfterDelay(t *testing.T) {
	t.Parallel()
	dir := pagedStage(t, 3)
	family := filepath.Join(dir, "families", "plain.yaml")
	b, err := os.ReadFile(family)
	testkit.Must(t, err)
	delayed := strings.Replace(string(b), "defaults:\n", "defaults:\n  queries:\n"+
		"    all: {value: {status: 400, form: empty}, from: manual}\n    allAfter: {value: 10s, from: manual}\n", 1)
	testkit.Must(t, os.WriteFile(family, []byte(delayed), 0o600))
	var out strings.Builder
	if err := Run(context.Background(), dir, []string{"stage/bmc/L1"}, &out, clock.Real()); err != nil ||
		out.String() != "stage/bmc/L1: same\n" {
		t.Errorf("Run = %v, out %q; want the set the same", err, out.String())
	}
}

func TestRunCoded(t *testing.T) {
	t.Parallel()
	t.Run("T-ROOST-079", func(t *testing.T) {
		dir := stageEdited(t, func(capture string, lines []capdir.Request) []capdir.Request {
			i := systemsLine(t, lines)
			b, err := os.ReadFile(filepath.Join(capture, lines[i].Body.File))
			testkit.Must(t, err)
			var coded bytes.Buffer
			w := gzip.NewWriter(&coded)
			_, err = w.Write(b)
			testkit.Must(t, errors.Join(err, w.Close()))
			rewritten(t, capture, &lines[i], coded.Bytes())
			lines[i].RespHeaders = append(lines[i].RespHeaders, [2]string{"Content-Encoding", "gzip"})
			return lines
		})
		var out strings.Builder
		if err := Run(context.Background(), dir, []string{"stage/bmc/L1"}, &out, clock.Real()); err != nil ||
			out.String() != "stage/bmc/L1: same\n" {
			t.Errorf("a body captured gzip-coded, its coding in its head: Run = %v, out %q; want the set the same", err,
				out.String())
		}
	})
}

func TestRunCodedAsWritten(t *testing.T) {
	t.Parallel()
	t.Run("T-ROOST-080", func(t *testing.T) {
		dir := stageEdited(t, func(capture string, lines []capdir.Request) []capdir.Request {
			i := systemsLine(t, lines)
			b, err := os.ReadFile(filepath.Join(capture, lines[i].Body.File))
			testkit.Must(t, err)
			var coded bytes.Buffer
			w := gzip.NewWriter(&coded)
			_, err = w.Write(b)
			testkit.Must(t, errors.Join(err, w.Close()))
			lines[i].Body.Coding = "gzip"
			for j, h := range lines[i].RespHeaders {
				if strings.EqualFold(h[0], "Content-Length") {
					lines[i].RespHeaders[j][1] = strconv.Itoa(coded.Len())
				}
			}
			return lines
		})
		var out strings.Builder
		if err := Run(context.Background(), dir, []string{"stage/bmc/L1"}, &out, clock.Real()); err != nil ||
			out.String() != "stage/bmc/L1: same\n" {
			t.Errorf("a body tyto's capture wrote decoded from gzip: Run = %v, out %q; want the set the same", err,
				out.String())
		}
	})
}

// A capture whose answers came chunked is served framed by length, as a node frames every answer it gives: the framing
// headers describe the transport, which a client reads either way, and the body is compared whole.
func TestRunChunked(t *testing.T) {
	t.Parallel()
	t.Run("T-ROOST-086", func(t *testing.T) {
		dir := stageEdited(t, func(_ string, lines []capdir.Request) []capdir.Request {
			for i := range lines {
				for j, h := range lines[i].RespHeaders {
					if strings.EqualFold(h[0], "Content-Length") {
						lines[i].RespHeaders[j] = [2]string{"Transfer-Encoding", "chunked"}
					}
				}
			}
			return lines
		})
		var out strings.Builder
		if err := Run(context.Background(), dir, []string{"stage/bmc/L1"}, &out, clock.Real()); err != nil ||
			out.String() != "stage/bmc/L1: same\n" {
			t.Errorf("a capture whose answers came chunked: Run = %v, out %q; want the set the same", err, out.String())
		}
	})
}

// added is lines with a crawl line of url, from the resource at from, answered as the line like answered but with body.
func added(t *testing.T, capture string, lines []capdir.Request, like capdir.Request, url, from, body string) []capdir.Request {
	t.Helper()
	r := like
	r.Seq, r.URL, r.From = lines[len(lines)-1].Seq+1, url, from
	r.RespHeaders = slices.Clone(like.RespHeaders)
	r.Body = &capdir.Body{File: "bodies/" + strconv.Itoa(r.Seq) + ".json"}
	rewritten(t, capture, &r, []byte(body))
	return append(lines, r)
}

// A crawl reads what its capture read: a tree the capture reached from a seed its family named then, which the family
// it is read as now does not, as when a capture is tagged with another family, and every member of a collection a
// capture taken before the member cap was recorded followed.
func TestRunAsCrawled(t *testing.T) {
	t.Parallel()
	t.Run("T-ROOST-087", func(t *testing.T) {
		const extra = "/redfish/v1/Extra"
		dir := stageEdited(t, func(capture string, lines []capdir.Request) []capdir.Request {
			like := lines[systemsLine(t, lines)]
			lines = added(t, capture, lines, like, extra, "",
				`{"@odata.id": "`+extra+`", "Name": "E", "Members": [{"@odata.id": "`+extra+`/1"}]}`)
			lines = added(t, capture, lines, like, extra+"/1", extra,
				`{"@odata.id": "`+extra+`/1", "Name": "E1", "Child": {"@odata.id": "`+extra+`/1/C"}}`)
			return added(t, capture, lines, like, extra+"/1/C", extra+"/1", `{"@odata.id": "`+extra+`/1/C", "Name": "C"}`)
		})
		var out strings.Builder
		if err := Run(context.Background(), dir, []string{"stage/bmc/L1"}, &out, clock.Real()); err != nil ||
			out.String() != "stage/bmc/L1: same\n" {
			t.Errorf("a tree reached from a seed of the capture's: Run = %v, out %q; want the set the same", err, out.String())
		}
	})
	t.Run("T-ROOST-094", func(t *testing.T) {
		const systems = "/redfish/v1/Systems"
		n := capture.DefaultMaxMembers + 2
		dir := stageEdited(t, func(captured string, lines []capdir.Request) []capdir.Request {
			i := systemsLine(t, lines)
			like := lines[i]
			var held struct{ Members []json.RawMessage }
			b, err := os.ReadFile(filepath.Join(captured, like.Body.File))
			testkit.Must(t, err)
			testkit.Must(t, json.Unmarshal(b, &held))
			members := []string{string(held.Members[0])}
			for k := range n {
				members = append(members, `{"@odata.id": "`+systems+`/x`+strconv.Itoa(k)+`"}`)
			}
			rewritten(t, captured, &lines[i], []byte(`{"@odata.id": "`+systems+`", "Name": "Systems", "Members@odata.count": `+
				strconv.Itoa(n+1)+`, "Members": [`+strings.Join(members, ",")+`]}`))
			for k := range n {
				at := systems + "/x" + strconv.Itoa(k)
				lines = added(t, captured, lines, like, at, systems, `{"@odata.id": "`+at+`", "Name": "S"}`)
			}
			file := filepath.Join(captured, "capture.json")
			data, err := os.ReadFile(file)
			testkit.Must(t, err)
			uncapped := strings.Replace(string(data), `"maxMembers":`+strconv.Itoa(capture.DefaultMaxMembers)+`,`, "", 1)
			if uncapped == string(data) {
				t.Fatal("the capture records no member cap to take out")
			}
			testkit.Must(t, os.WriteFile(file, []byte(uncapped), 0o600))
			return lines
		})
		var out strings.Builder
		if err := Run(context.Background(), dir, []string{"stage/bmc/L1"}, &out, clock.Real()); err != nil ||
			out.String() != "stage/bmc/L1: same\n" {
			t.Errorf("a collection of more members than the default cap, captured with none: Run = %v, out %q; want the "+
				"set the same", err, out.String())
		}
	})
}

// A capture whose account collection came with no tag is served with none: the node's tag of its own accounts follows
// the capture's head, as a client reads the head it was given.
func TestRunAccountsUntagged(t *testing.T) {
	t.Parallel()
	t.Run("T-ROOST-097", func(t *testing.T) {
		const accounts = "/redfish/v1/AccountService/Accounts"
		dir := capturedEdited(t, "boot", "plain", "captures: [{machine: boot}]", "captures: [{sanitized: bootcap}]",
			func(_ string, lines []capdir.Request) []capdir.Request {
				found := false
				for i := range lines {
					if strings.TrimSuffix(lines[i].URL, "/") != accounts {
						continue
					}
					n := len(lines[i].RespHeaders)
					lines[i].RespHeaders = slices.DeleteFunc(lines[i].RespHeaders, func(h [2]string) bool {
						return strings.EqualFold(h[0], "ETag")
					})
					found = found || len(lines[i].RespHeaders) < n
				}
				if !found {
					t.Fatal("the capture holds no tagged account collection to untag")
				}
				return lines
			})
		var out strings.Builder
		if err := Run(context.Background(), dir, []string{"boot/bmc/L1"}, &out, clock.Real()); err != nil ||
			out.String() != "boot/bmc/L1: same\n" {
			t.Errorf("an account collection captured untagged: Run = %v, out %q; want the set the same", err, out.String())
		}
	})
}

// A capture records the log caps its crawl kept to, so a relayed tree compared with a capture of its own machine follows
// the log entries the capture holds, and is the same.
func TestRunRelayedLogs(t *testing.T) {
	t.Parallel()
	t.Run("T-ROOST-101", func(t *testing.T) {
		dir := capturedEdited(t, "relay", "relayed", "captures: [{machine: relay, levels: {satellite: L1}}]",
			"captures: [{sanitized: relaycap, levels: {satellite: L1}}]",
			func(_ string, lines []capdir.Request) []capdir.Request { return lines })
		var out strings.Builder
		if err := Run(context.Background(), dir, []string{"relay/bmc/L1"}, &out, clock.Real()); err != nil ||
			out.String() != "relay/bmc/L1: same\n" {
			t.Errorf("Run = %v, out %q; want the set the same", err, out.String())
		}
	})
}

// diffedStandIn captures a stand-in that serves served, as a compare captures its node, and diffs it against a store of
// held. The stand-in drops the reads of one path, or cuts them short in the body, during the capture, and after it too
// where it stays broken.
func diffedStandIn(t *testing.T, held, served map[string]string, broken string, cut, stays bool) []Difference {
	t.Helper()
	// The capture scrubs both from what it records, so neither may be a part of a head.
	const user, password = "stand-in-user", "stand-in-secret"
	var recs []answerer.Record
	for p, b := range held {
		recs = append(recs, answerer.Record{Path: p, Status: 200, Body: []byte(b), Headers: []answerer.Header{
			{Name: "Content-Length", Value: strconv.Itoa(len(b))}, {Name: "Content-Type", Value: "application/json"}}})
	}
	s, _, err := importer.ImportRecords(recs, importer.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var failing atomic.Bool
	failing.Store(true)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, ok := served[strings.TrimSuffix(r.URL.Path, "/")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		drop := failing.Load() && r.URL.Path == broken
		if drop && !cut {
			panic(http.ErrAbortHandler)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", strconv.Itoa(len(b)))
		if drop {
			_, _ = w.Write([]byte(b[:len(b)/2]))
			_ = http.NewResponseController(w).Flush()
			panic(http.ErrAbortHandler)
		}
		_, _ = w.Write([]byte(b))
	}))
	t.Cleanup(srv.Close)
	target, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	lim := limitsFor(nil, len(recs))
	dir, err := capture.MakeDir(filepath.Join(t.TempDir(), "capture"), "compare", clock.Real().Now())
	if err != nil {
		t.Fatal(err)
	}
	run := &capture.Run{Target: target, Auth: capture.Auth{Basic: true, User: user, Password: password}, Limits: lim,
		Clock: clock.Real(), Out: dir, Dial: (&net.Dialer{}).DialContext, Resolver: &net.Resolver{}, Platform: "compare",
		Role: "bmc", Insecure: true}
	if err := ended(run.Do(context.Background())); err != nil {
		t.Fatal(err)
	}
	failing.Store(stays)
	d, err := capdir.OpenCapture(dir.Path, capdir.DefaultTotal)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	c := &wire.Client{Addr: target.Host, Clock: clock.Real(), Timeout: lim.Timeout,
		MaxBody: lim.MaxBody,
		//nolint:gosec // the test's own stand-in
		TLS: &tls.Config{InsecureSkipVerify: true}}
	t.Cleanup(func() { c.Close() })
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+password))
	diffs, err := Diff(s, Crawled(d), reader(context.Background(), c, target.Host, basic), nil,
		Bounds{Body: lim.MaxBody, Total: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	return diffs
}

func TestDiffFailedReads(t *testing.T) {
	t.Parallel()
	const (
		one = "/redfish/v1/Systems/1"
		two = "/redfish/v1/Systems/2"
		sub = one + "/Sub"
	)
	held := map[string]string{
		"/redfish/v1":         `{"@odata.id": "/redfish/v1", "Systems": {"@odata.id": "/redfish/v1/Systems"}}`,
		"/redfish/v1/Systems": `{"Members": [{"@odata.id": "` + one + `"}, {"@odata.id": "` + two + `"}]}`,
		one:                   `{"Sub": {"@odata.id": "` + sub + `"}}`,
		two:                   `{"Name": "two"}`,
		sub:                   `{"Name": "sub"}`,
	}
	// less serves one link fewer and not what lies below one.
	less := maps.Clone(held)
	less["/redfish/v1/Systems"] = `{"Members": [{"@odata.id": "` + one + `"}]}`
	delete(less, sub)
	for _, c := range []struct {
		name       string
		served     map[string]string
		cut, stays bool
		want       []Difference
	}{
		{name: "a read dropped once is read again, and what it links with it", served: held},
		{name: "a read always dropped is failed, and what it links is compared", served: held, stays: true,
			want: []Difference{{one, "", Failed}}},
		{name: "a read always cut in its body is failed", served: held, cut: true, stays: true,
			want: []Difference{{one, "", Failed}}},
		{name: "beside a failed read, what is not served is missing", served: less, stays: true,
			want: []Difference{{"/redfish/v1/Systems", "/Members", Length}, {"/redfish/v1/Systems", "Content-Length", Header},
				{one, "", Failed}, {sub, "", Missing}, {two, "", Missing}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := diffedStandIn(t, held, c.served, one, c.cut, c.stays); !slices.Equal(got, c.want) {
				t.Errorf("Diff = %v, want %v", got, c.want)
			}
		})
	}
}

func TestRetried(t *testing.T) {
	t.Parallel()
	dropped := errors.New("dropped")
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	for _, c := range []struct {
		name  string
		ctx   context.Context
		fails int
		calls int
		want  Read
		err   error
	}{
		{"a read that fails short of the tries is given", context.Background(), 2, 3, Read{Status: 200}, nil},
		{"one that fails them all is a failed read", context.Background(), 3, 3, Read{Failed: true}, nil},
		{"one once the run has ended is its error", ended, 3, 1, Read{}, dropped},
	} {
		calls := 0
		got, err := retried(c.ctx, 3, func() (Read, error) {
			if calls++; calls <= c.fails {
				return Read{}, dropped
			}
			return Read{Status: 200}, nil
		})
		if !errors.Is(err, c.err) || calls != c.calls || got.Status != c.want.Status || got.Failed != c.want.Failed {
			t.Errorf("%s: retried = %+v, %v in %d calls, want %+v, %v in %d", c.name, got, err, calls, c.want, c.err, c.calls)
		}
	}
}

func TestEndOf(t *testing.T) {
	t.Parallel()
	failed, differs := Difference{Class: Failed}, Difference{Class: Missing}
	for _, c := range []struct {
		diffs []Difference
		want  exit.Kind
	}{{nil, exit.OK}, {[]Difference{failed}, ExitStopped}, {[]Difference{failed, differs}, ExitDiffers}} {
		if got := endOf(c.diffs); got != c.want {
			t.Errorf("endOf(%v) = %d, want %d", c.diffs, got, c.want)
		}
	}
}
