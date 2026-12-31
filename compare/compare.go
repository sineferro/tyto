// SPDX-License-Identifier: BSD-3-Clause

package compare

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sineferro/libhootl/api/endpoint"
	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/encoding/jsondoc"
	"github.com/sineferro/libhootl/files/bounded"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/libhootl/redfish"
	"github.com/sineferro/roost/capture"
	"github.com/sineferro/roost/format/capdir"
	"github.com/sineferro/roost/format/roostdir"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/program/exit"

	"github.com/sineferro/roost/start/admission"
	"github.com/sineferro/roost/start/importer"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/internal/roostcheck"
	"github.com/sineferro/tyto/node"
)

// The exits of a run past the shared ones.
const (
	ExitDiffers     exit.Kind = 10
	ExitNotCompared exit.Kind = 11
	ExitStopped     exit.Kind = 12
	ExitInterrupted exit.Kind = 13
)

// Exits are the exit codes of tyto roost compare, as its help lists them.
var Exits = []exit.Row{
	{Kind: exit.OK, Words: "every set that lists captures serves what its primary capture holds"},
	{Kind: exit.Usage, Words: "usage error: a bad flag or argument, a set the roost does not have, a roost with no set " +
		"that lists captures, or a directory that is not there or cannot be used"},
	{Kind: exit.Policy, Words: "the roost is refused, before anything is served"},
	{Kind: exit.Internal, Words: "internal error"},
	{Kind: ExitDiffers, Words: "a set serves other than its capture holds"},
	{Kind: ExitNotCompared, Words: "a set was not compared: its capture is not in this checkout, or no bundle serves it; " +
		"no set compared differs"},
	{Kind: ExitStopped, Words: "the capture of a served set stopped before it completed, or a read of its node failed; " +
		"no set compared differs"},
	{Kind: ExitInterrupted, Words: "a signal ended the run; the sets compared before it are reported"},
}

// order ranks the ends of a run, the worst first.
var order = []exit.Kind{exit.Internal, ExitDiffers, ExitStopped, ExitNotCompared}

// maxListed is the most differences a report lists of one set; it counts them all.
const maxListed = 200

var (
	errUnknownSet = exit.Usagef("--set names a set the roost does not have: name it <tree>/<controller>/<level>")
	errNoSets     = exit.Usagef("the roost has no set that lists captures, so there is nothing to compare")
	errCapture    = errors.New("compare: the capture of the served node did not complete")
)

// set is a controller set that lists captures, and the start that serves its primary: the first bundle of its tree whose
// exposing controller takes its templates from it, at the levels the primary shows; none where no bundle serves it.
type set struct {
	name, tree, bundle string
	beside             []platform.Capture // the machines it lists after a primary that is a sanitized capture
}

// stopped is a capture of the served node that stopped before it completed, for the reason its stop names.
type stopped struct{ stop capdir.Stop }

var errInterrupted = &exit.Error{Kind: ExitInterrupted, Err: errors.New("a signal ended the run")}

func (s *stopped) Error() string {
	return "compare: the capture of the served node stopped: " + string(s.stop)
}

// Run compares the sets of the roost at dir that names lists, or every set that lists captures where it lists none, and
// writes what it found to out. Only a set's primary capture is compared: the others it lists are those no start serves. A
// machine among them is held to list whole each collection that the primary does.
// A roost that roost check refuses is refused, with the check's error, before any set is served. Its error carries the
// exit code (exit.Code); one that carries none is the roost's refusal, as roost check's is.
func Run(ctx context.Context, dir string, names []string, out io.Writer, clk clock.Clock) error {
	// A signal ends the capture under way, so that its directory is removed on the way out.
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	if _, err := roostcheck.CheckRoost(ctx, dir); err != nil {
		if ctx.Err() != nil {
			return errInterrupted
		}
		return err
	}
	r, err := roostdir.Open(dir)
	if err != nil {
		return err
	}
	defer r.Close()
	all, err := setsOf(r)
	switch {
	case err != nil:
		return err
	case len(all) == 0:
		return errNoSets
	}
	chosen := all
	if len(names) > 0 {
		chosen = nil
		for _, n := range names {
			i := slices.IndexFunc(all, func(s set) bool { return s.name == n })
			if i < 0 {
				return errUnknownSet
			}
			if !slices.ContainsFunc(chosen, func(s set) bool { return s.name == n }) {
				chosen = append(chosen, all[i])
			}
		}
	}
	var ends []exit.Kind
	halted := false
	for _, s := range chosen {
		if s.bundle == "" {
			fmt.Fprintf(out, "%s: not compared: no bundle serves it\n", s.name)
			ends = append(ends, ExitNotCompared)
			continue
		}
		diffs, err := compared(ctx, r, s, clk)
		setCompared(s.name)
		var ref *admission.Refusal
		var stop *stopped
		switch {
		case err == nil:
			// A set compared whole is reported though a signal landed after it.
			report(out, s.name, diffs)
			// A read that failed proves nothing of what is served: it leaves the set's compare incomplete.
			ends = append(ends, endOf(diffs))
			if ctx.Err() != nil {
				return errInterrupted
			}
			continue
		case ctx.Err() != nil:
			return errInterrupted
		case errors.As(err, &ref) && ref.Kind == admission.KindCapture && errors.Is(err, importer.ErrAbsent):
			fmt.Fprintf(out, "%s: not compared: its capture is not in this checkout\n", s.name)
			ends = append(ends, ExitNotCompared)
			continue
		case errors.As(err, &ref):
			return err
		case errors.As(err, &stop):
			fmt.Fprintf(out, "%s: not compared: the capture of the served node stopped: %s\n", s.name, shown(string(stop.stop)))
			ends, halted = append(ends, ExitStopped), true
			continue
		default:
			return &exit.Error{Kind: exit.Internal, Err: err}
		}
	}
	switch k := exit.Resolve(order, ends...); k {
	case exit.OK:
		return nil
	case ExitDiffers:
		return &exit.Error{Kind: k, Err: errors.New("a set serves other than its capture holds")}
	case ExitStopped:
		if !halted {
			return &exit.Error{Kind: k, Err: errors.New("a read of a served set failed")}
		}
		return &exit.Error{Kind: k, Err: errors.New("the capture of a served set stopped before it completed")}
	default:
		return &exit.Error{Kind: k, Err: errors.New("a set was not compared")}
	}
}

// endOf is how a set compared whole ends the run.
func endOf(diffs []Difference) exit.Kind {
	switch {
	case slices.ContainsFunc(diffs, func(d Difference) bool { return d.Class != Failed }):
		return ExitDiffers
	case len(diffs) > 0:
		return ExitStopped
	}
	return exit.OK
}

// setsOf are the sets of r whose files list captures, by tree and then by set, each with the first start that serves its
// primary, in the order roost check takes them.
func setsOf(r *roostdir.Roost) ([]set, error) {
	ch, err := r.Checked()
	if err != nil {
		return nil, err
	}
	names, err := r.CaptureSets()
	if err != nil {
		return nil, err
	}
	out := make([]set, len(names))
	for i, n := range names {
		out[i].name = n
	}
	for _, l := range ch.Starts() {
		p, err := r.Platform(l.Tree, l.Bundle)
		if err != nil {
			return nil, err
		}
		_, s := p.Exposing()
		i := slices.IndexFunc(out, func(have set) bool { return have.name == l.Tree+"/"+s.CaptureSet })
		if i >= 0 && out[i].bundle == "" && s.Primary().StartsAt(&p.Bundle) {
			out[i].tree, out[i].bundle = l.Tree, l.Bundle
			if s.Primary().Machine == "" {
				out[i].beside = slices.DeleteFunc(slices.Clone(s.Captures),
					func(c platform.Capture) bool { return c.Machine == "" })
			}
		}
	}
	return out, nil
}

// compared serves s's primary capture as tyto serve serves its tree at its bundle, captures the node, and diffs the two.
// The node's time stands at the first instant past the one the capture shows at which its machine samples every signal: up to
// it a node answers as captured, whatever its tree states, and one whose time ran on would sample them anew while the crawl
// read them.
func compared(ctx context.Context, r *roostdir.Roost, s set, clk clock.Clock) ([]Difference, error) {
	res, err := admission.Resolve(r, admission.Request{Platform: s.tree, Bundle: s.bundle})
	if err != nil {
		return nil, err
	}
	held := clock.NewDriven(beforeSample(heldAt(res.Taken(), res.Store())))
	sampling, err := samplingOf(res, held)
	if err != nil {
		return nil, err
	}
	// The roost's bundles share the hardware, so the signals are put back.
	hw := &res.Platform().Hardware
	defer func(was map[string]platform.Signal) { hw.Signals = was }(hw.Signals)
	hw.Signals = sampling.signals
	token, password := secret(), secret()
	account := controller.Account{UserName: "compare", Password: password, RoleID: "Administrator"}
	n, err := node.New(res, node.Config{RedfishAddr: "127.0.0.1:0",
		Admin: endpoint.Config{Address: "127.0.0.1:0", Token: token}, IPMIAddr: "127.0.0.1:0",
		Seed: []byte("compare"), Accounts: []controller.Account{account}, Undelayed: true}, held)
	if err != nil {
		return nil, err
	}
	held.Advance(1)
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = n.Serve(ctx) // it ends with the context, and nothing is left to tell of how
	}()
	defer func() {
		cancel()
		<-done
	}()
	tmp, err := os.MkdirTemp("", "tyto-compare-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	target := &url.URL{Scheme: "https", Host: n.RedfishAddr().String()}
	auth := capture.Auth{Basic: true, User: account.UserName, Password: password}
	lim := limitsFor(res.Report().Crawl, len(slices.Collect(res.Store().Lent()))+len(res.Store().Failures()))
	d, err := recaptured(ctx, target, auth, res, lim, filepath.Join(tmp, "capture"), clk)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	client := &wire.Client{Addr: target.Host, Clock: clk, Timeout: lim.Timeout,
		MaxBody: lim.MaxBody,
		//nolint:gosec // the run's own node, its certificate made for the run
		TLS: &tls.Config{InsecureSkipVerify: true}}
	defer client.Close()
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte(auth.User+":"+auth.Password))
	diffs, err := Diff(res.Store(), Crawled(d), reader(ctx, client, target.Host, basic), sampling.live(Served(n.Running())),
		Bounds{Body: lim.MaxBody, Total: maxDecoded})
	if err != nil {
		return nil, err
	}
	for _, id := range sampling.outside {
		diffs = append(diffs, Difference{Path: "platforms/" + s.tree + "/hardware.yaml", Where: "/signals/" + id + "/from",
			Class: Outside})
	}
	cuts, err := cutBeside(r, s, res.Store())
	return append(diffs, cuts...), err
}

// cutBeside is a difference for each collection that a machine beside s's primary holds cut short of it.
func cutBeside(r *roostdir.Roost, s set, primary *importer.Store) ([]Difference, error) {
	var out []Difference
	for _, m := range s.beside {
		res, err := admission.Resolve(r, admission.Request{Capture: &admission.Capture{Machine: m.Machine, On: m.On}})
		if err != nil {
			return nil, err
		}
		for _, path := range importer.CutBeside(res.Store(), primary) {
			out = append(out, Difference{Path: path, Where: "machines/" + m.Machine + ".yaml", Class: Cut})
		}
	}
	return out, nil
}

// maxDecoded is the most a compare decodes of coded bodies in all, as the sanitizer bounds its own run.
const maxDecoded = 1 << 30

// secret is the run's own token or password, which no output carries.
func secret() string { return rand.Text() }

// limitsFor are the limits of the capture of a node serving a capture that recorded the crawl caps rec, or none, and holds
// held answers. They are the capture's own defaults, which still end a node that hangs or never stops answering, with
// pacing, back-off and retries off: they spare a BMC, the node is the run's own, and a failure it replays answers the
// same every time. The crawl's caps are those the capture records, so that the crawl reads what it read; a machine,
// which records none, takes caps no fewer than its answers, nor than the defaults, and so does a capture taken before
// its member cap was recorded, which followed every member.
func limitsFor(rec *capdir.Limits, held int) capture.Limits {
	l := capture.DefaultLimits()
	l.Interval, l.LatencyFactor, l.BackoffBase, l.BackoffCap, l.Retries = 0, 0, 0, 0, 0
	if rec == nil {
		l.LogPages, l.LogEntries, l.MaxMembers = max(l.LogPages, held), max(l.LogEntries, held), max(l.MaxMembers, held)
		return l
	}
	l.LogPages, l.LogEntries = rec.LogPages, rec.LogEntries
	l.MaxLinks, l.MaxLinkBytes = cmp.Or(rec.MaxLinks, l.MaxLinks), cmp.Or(rec.MaxLinkBytes, l.MaxLinkBytes)
	l.MaxMembers = max(l.MaxMembers, held)
	if rec.MaxMembers != nil {
		l.MaxMembers = *rec.MaxMembers
	}
	return l
}

// recaptured is a capture of the node at target, its family's seeds and the capture's own crawled, into out, which it
// opens once the run ends.
func recaptured(ctx context.Context, target *url.URL, auth capture.Auth, res *admission.Resolved, lim capture.Limits,
	out string, clk clock.Clock) (*capdir.Dir, error) {
	dir, err := capture.MakeDir(out, "compare", clk.Now())
	if err != nil {
		return nil, err
	}
	family := res.Store().Family()
	rules := res.Table().Rules[family]
	run := &capture.Run{Target: target, Auth: auth, Limits: lim, Clock: clk, Out: dir, Dial: (&net.Dialer{}).DialContext,
		Resolver: &net.Resolver{}, Platform: "compare", Role: "bmc", Family: seedsOf(res.Store(), rules.Seeds),
		FamilyName: family, Relay: rules.RelayName(), Insecure: true} // the run's own node, its certificate made for it
	if err := ended(run.Do(ctx)); err != nil {
		return nil, err
	}
	return capdir.OpenCapture(dir.Path, capdir.DefaultTotal)
}

// ended is what a capture run's summary and error say of the capture of a served node: none where it completed.
func ended(sum capture.Summary, err error) error {
	switch {
	case err != nil:
		return err
	case sum.Stop != capdir.StopComplete:
		return &stopped{sum.Stop}
	case sum.Exit != 0:
		return errCapture
	}
	return nil
}

// reader is how Diff reads a target of the node: as fetched, retried as often as a capture retries by default.
func reader(ctx context.Context, c *wire.Client, host, basic string) func(string) (Read, error) {
	return func(path string) (Read, error) {
		return retried(ctx, capture.DefaultLimits().Retries, func() (Read, error) {
			return fetched(ctx, c, host, basic, path)
		})
	}
}

// retried is what read gives, tried again while it fails, tries times in all, past which it is a Failed read. The
// capture's own retries stay off: they would also retry a failure the node replays, and wait as it says to. An answer
// past the body's bound, and a read once the run has ended, are errors.
func retried(ctx context.Context, tries int, read func() (Read, error)) (Read, error) {
	for left := tries; ; left-- {
		r, err := read()
		switch {
		case err == nil:
			return r, nil
		case ctx.Err() != nil || errors.Is(err, bounded.ErrTooLong):
			return Read{}, err
		case left <= 1:
			return Read{Failed: true}, nil
		}
	}
}

// fetched is a GET of path from the node, as the capture sends one, read whole within the capture's bound of one body.
func fetched(ctx context.Context, c *wire.Client, host, basic, path string) (Read, error) {
	req := &wire.Request{Method: "GET", Target: path,
		Headers: []wire.Header{{Name: "Host", Value: host}, {Name: "Authorization", Value: basic}}}
	var body []byte
	resp, _, err := c.Do(ctx, req, func(_ *wire.Response, b io.Reader) error {
		var err error
		body, err = io.ReadAll(b)
		return err
	})
	if err != nil {
		return Read{}, err
	}
	r := Read{Path: path, Status: resp.Status, Body: body}
	for _, h := range resp.Headers {
		if !strings.EqualFold(h.Name, "Date") {
			r.Head = append(r.Head, h.Name+": "+h.Value)
		}
	}
	return r, nil
}

// report writes what a set's compare found: a line that says the set is the same, or that counts its differences by
// class, then a line for each, up to maxListed.
func report(out io.Writer, name string, diffs []Difference) {
	if len(diffs) == 0 {
		fmt.Fprintf(out, "%s: same\n", name)
		return
	}
	var counts []string
	for _, c := range Classes {
		if n := len(slices.DeleteFunc(slices.Clone(diffs), func(d Difference) bool { return d.Class != c })); n > 0 {
			counts = append(counts, string(c)+" "+strconv.Itoa(n))
		}
	}
	fmt.Fprintf(out, "%s: %d differences: %s\n", name, len(diffs), strings.Join(counts, ", "))
	for _, d := range diffs[:min(len(diffs), maxListed)] {
		fmt.Fprintln(out, line(d))
	}
	if len(diffs) > maxListed {
		fmt.Fprintf(out, "  and %d more\n", len(diffs)-maxListed)
	}
}

// line is the report's line for d: its path, its class and where it is, each printable ASCII on one line.
func line(d Difference) string {
	s := "  " + shown(d.Path) + " " + string(d.Class)
	if d.Where != "" {
		s += " " + shown(d.Where)
	}
	return s
}

// shown is s as it is, or quoted in ASCII where it holds a byte that is not printable ASCII or a space.
func shown(s string) string {
	if s != "" && !strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return s
	}
	return strconv.QuoteToASCII(s)
}

// heldAt is the instant the capture s shows, which began at start: start, or the latest Timestamp of a metric report entry
// s holds where that is later, since a refresh during the crawl stamps an entry after the start, and a node serves an entry
// stamped after its own start as its quantity reads, not as captured.
func heldAt(start time.Time, s *importer.Store) time.Time {
	at := start
	for r := range s.Lent() {
		var report struct {
			MetricValues []struct{ Timestamp string }
		}
		if redfish.ResourceTypeOf(r.Body) != "MetricReport" || jsondoc.Decode(r.Body, &report) != nil {
			continue
		}
		for _, e := range report.MetricValues {
			if t, err := time.Parse(time.RFC3339Nano, e.Timestamp); err == nil && t.After(at) {
				at = t
			}
		}
	}
	return at
}
