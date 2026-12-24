// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/capture/journal"
	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/testing/stubbmc"
)

// The environment a re-executed test binary reads besides its command line: the kill point, as an event
// and a line, and whether its clock stands still at epoch.
const (
	childKill   = "CAPTURE_TEST_CHILD_KILL"
	childFrozen = "CAPTURE_TEST_CHILD_FROZEN"
)

// A child process dies at its kill point as a kill leaves it: SIGKILL, so no deferred call runs and the
// kernel drops its lock.
func init() {
	if at, ok := os.LookupEnv(childKill); ok {
		event, n, _ := strings.Cut(at, " ")
		line, _ := strconv.Atoi(n)
		capture.OnKill(func(e string, seq int) {
			if e == event && seq == line {
				_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
				select {}
			}
		})
	}
	if _, ok := os.LookupEnv(childFrozen); ok {
		capture.OnClock(clock.NewDriven(epoch))
	}
}

// child is the capture command run in a child process on a clock frozen at epoch, with the credentials
// in its environment and none of the caller's TYTO_ variables; extra adds to that environment.
func child(t *testing.T, extra []string, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool {
		return strings.HasPrefix(kv, "TYTO_") || strings.HasPrefix(kv, "CAPTURE_TEST_CHILD_")
	})
	cmd.Env = append(cmd.Env, childArgs+"="+strings.Join(args, "\n"), childFrozen+"=1", "TYTO_USER="+user,
		"TYTO_PASSWORD="+password)
	cmd.Env = append(cmd.Env, extra...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
	})
	return cmd
}

// waited waits for c to end, at most childFailsafe, and returns how.
func waited(t *testing.T, c *exec.Cmd) *os.ProcessState {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- c.Wait() }()
	select {
	case <-done:
	case <-time.After(childFailsafe):
		_ = c.Process.Kill()
		<-done
		t.Fatalf("the child %v did not end", c.Args)
	}
	return c.ProcessState
}

// exited runs the command in a child to its end and checks its exit code.
func exited(t *testing.T, code int, extra []string, args ...string) {
	t.Helper()
	c := child(t, extra, args...)
	if st := waited(t, c); st.ExitCode() != code {
		t.Fatalf("tyto capture %q exited %v, want %d (stderr %s)", args, st, code, c.Stderr)
	}
}

// killedChild runs the command in a child, env added to its environment, until the kill hook names event
// and seq, and checks that it died there by SIGKILL.
func killedChild(t *testing.T, env []string, event string, seq int, args ...string) {
	t.Helper()
	c := child(t, append([]string{childKill + "=" + event + " " + strconv.Itoa(seq)}, env...), args...)
	st := waited(t, c)
	if ws, ok := st.Sys().(syscall.WaitStatus); !ok || !ws.Signaled() || ws.Signal() != syscall.SIGKILL {
		t.Fatalf("the child ended %v, want killed at %s %d (stderr %s)", st, event, seq, c.Stderr)
	}
}

// lineView is a line of requests.jsonl as the comparison with an uninterrupted run takes it. A session
// line carries the session's identity, which differs between runs, so it is taken by its kind alone.
type lineView struct {
	phase, method, url, from, reason, body string
	status                                 int
	headers                                string
}

var (
	sessionPath  = regexp.MustCompile(`^` + regexp.QuoteMeta(coll) + `/[^/]+$`)
	sessionPaths = regexp.MustCompile(regexp.QuoteMeta(coll) + `/[^/"]+`)
)

// projection is a capture as the comparison with an uninterrupted run takes it: each resume's own
// requests, every logout and every read of the run's own session set aside, the rest without seq or
// timings; links.jsonl; probes.jsonl and volatile.json with each seq as its line's place; and
// capture.json without what a resume may change. A session's path differs between runs, so the session
// collection's body, the login's body and the session paths in its head, the links to the collection's
// members and its changes between the passes are taken without it.
type projection struct {
	lines    []lineView
	links    []capdir.Link
	probes   []capdir.Probe
	volatile capdir.Volatile
	capture  capdir.Capture
}

func project(t *testing.T, dir string) projection {
	t.Helper()
	d, err := capdir.Open(dir)
	if err != nil {
		t.Fatalf("%s does not read back: %v", dir, err)
	}
	defer d.Close()
	return projected(d)
}

// projected is the projection of a capture already read.
func projected(d *capdir.Dir) projection {
	var p projection
	place := map[int]int{}
	roots, logins := 0, 0
	for _, r := range d.Requests {
		switch {
		case r.Method == "DELETE", r.Phase == "session" && sessionPath.MatchString(r.URL):
			continue
		case r.Phase == "session" && r.URL == "/redfish/v1/":
			if roots++; roots > 1 {
				continue
			}
		case r.Method == "POST":
			if logins++; logins > 1 {
				continue
			}
		}
		v := lineView{phase: string(r.Phase), method: r.Method, url: r.URL, from: r.From, status: r.Status, reason: r.Reason}
		switch {
		case r.URL == coll: // its body lists the sessions
		case r.Method == "POST":
			v.headers = sessionPaths.ReplaceAllString(asText(r.RespHeaders), coll+"/*")
		default:
			v.headers = asText(r.RespHeaders)
			if r.Body != nil {
				v.body = r.Body.SHA256
			}
		}
		place[r.Seq] = len(p.lines) + 1
		p.lines = append(p.lines, v)
	}
	for _, l := range d.Links {
		if sessionPath.MatchString(l.Key) {
			l.Raw, l.Key = coll+"/*", coll+"/*"
		}
		p.links = append(p.links, l)
	}
	for _, pr := range d.Probes {
		if pr.Seq != nil {
			pr.Seq = new(place[*pr.Seq])
		}
		p.probes = append(p.probes, pr)
	}
	p.volatile = d.Volatile
	p.volatile.Resources = slices.Clone(d.Volatile.Resources)
	for i := range p.volatile.Resources {
		r := &p.volatile.Resources[i]
		r.First, r.Second = place[r.First], place[r.Second]
		if r.URL == coll {
			r.Changes = nil
		}
	}
	p.capture = d.Capture
	p.capture.End, p.capture.Runs, p.capture.Sessions.End, p.capture.Logout = time.Time{}, nil, nil, ""
	p.capture.Target = "" // each case's stub listens on a port of its own
	return p
}

// sameProjection compares two projections part by part, so a failure names what differs.
func sameProjection(t *testing.T, got, want projection) {
	t.Helper()
	if !slices.Equal(got.lines, want.lines) {
		for i := range max(len(got.lines), len(want.lines)) {
			if i >= len(got.lines) || i >= len(want.lines) || got.lines[i] != want.lines[i] {
				var g, w lineView
				if i < len(got.lines) {
					g = got.lines[i]
				}
				if i < len(want.lines) {
					w = want.lines[i]
				}
				t.Errorf("requests.jsonl differs first at place %d of %d (want %d): %+v, want %+v", i+1, len(got.lines),
					len(want.lines), g, w)
				break
			}
		}
	}
	if !slices.Equal(got.links, want.links) {
		t.Errorf("links.jsonl: %d links, want %d, or they differ", len(got.links), len(want.links))
	}
	if !slices.EqualFunc(got.probes, want.probes, sameProbe) {
		t.Errorf("probes.jsonl %v, want %v", probeText(got.probes), probeText(want.probes))
	}
	if asText(got.volatile) != asText(want.volatile) {
		t.Errorf("volatile.json %s, want %s", asText(got.volatile), asText(want.volatile))
	}
	if asText(got.capture) != asText(want.capture) {
		t.Errorf("capture.json %s, want %s", asText(got.capture), asText(want.capture))
	}
}

func sameProbe(a, b capdir.Probe) bool {
	return a.ID == b.ID && a.Target == b.Target && a.Outcome == b.Outcome && (a.Seq == nil) == (b.Seq == nil) &&
		(a.Seq == nil || *a.Seq == *b.Seq)
}

func probeText(ps []capdir.Probe) []string {
	var out []string
	for _, p := range ps {
		s := string(p.ID) + " " + string(p.Outcome) + " " + p.Target
		if p.Seq != nil {
			s += " " + strconv.Itoa(*p.Seq)
		}
		out = append(out, s)
	}
	return out
}

// interruptedAt is want with the probe at line place lost to a kill: its line gone, it interrupted.
func interruptedAt(want projection, place int) projection {
	out := want
	out.lines = slices.Delete(slices.Clone(want.lines), place-1, place)
	out.probes = nil
	for _, p := range want.probes {
		switch {
		case p.Seq != nil && *p.Seq == place:
			p.Outcome, p.Seq = "interrupted", nil
		case p.Seq != nil && *p.Seq > place:
			p.Seq = new(*p.Seq - 1)
		}
		out.probes = append(out.probes, p)
	}
	out.volatile.Resources = slices.Clone(want.volatile.Resources)
	for i := range out.volatile.Resources {
		r := &out.volatile.Resources[i]
		r.First, r.Second = r.First-btoi(r.First > place), r.Second-btoi(r.Second > place)
	}
	return out
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// killedLines reads a killed directory's lines and its journal's seq.
func killedLines(t *testing.T, dir string) ([]capdir.Request, int) {
	t.Helper()
	d, err := capdir.Open(dir)
	if err != nil {
		t.Fatalf("the killed capture does not read back: %v", err)
	}
	defer d.Close()
	j, err := journal.Read(dir)
	if err != nil {
		t.Fatalf("the killed capture's journal: %v", err)
	}
	return d.Requests, j.Seq
}

func bodyFiles(t *testing.T, dir string) []string {
	t.Helper()
	names, err := filepath.Glob(filepath.Join(dir, "bodies", "*"))
	if err != nil {
		t.Fatal(err)
	}
	for i, n := range names {
		names[i] = filepath.Base(n)
	}
	return names
}

// inFlight runs the command in a child until the stub's log holds what cond looks for, a request a rule
// holds back, and kills it there by its PID.
func inFlight(t *testing.T, b *bmc, what string, cond func([]stubbmc.Entry) bool, args ...string) {
	t.Helper()
	c := child(t, nil, args...)
	done := make(chan struct{})
	go func() { defer close(done); _ = c.Wait() }()
	waitedFor := make(chan error, 1)
	go func() { waitedFor <- b.WaitLog(cond, childFailsafe) }()
	select {
	case err := <-waitedFor:
		if err != nil {
			t.Fatalf("waiting for %s: %v", what, err)
		}
	case <-done:
		t.Fatalf("the child ended before %s (stderr %s)", what, c.Stderr)
	}
	if err := c.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-done
}

// logHolds is whether the stub's log holds n requests.
func logHolds(n int) func([]stubbmc.Entry) bool {
	return func(log []stubbmc.Entry) bool { return len(log) >= n }
}
