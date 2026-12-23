// SPDX-License-Identifier: BSD-3-Clause

package record

import (
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/credential"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/internal/logx"
	"github.com/sineferro/tyto/internal/tlscert"
	"github.com/sineferro/tyto/internal/version"
)

// Exit codes a run ends with beyond the shared ones.
const (
	exitGap  exit.Kind = 10 // a line was lost, or a connection turned away at the cap
	exitAuth exit.Kind = 11 // the auth-failure limit was reached
	exitPin  exit.Kind = 12 // the upstream's certificate changed mid-run
	exitCut  exit.Kind = 13 // the drain cut a request in flight
)

// The run's certificate is valid from a little before the run starts, so a client whose clock is slow still
// takes it, until a day after it starts.
const (
	certBack = 5 * time.Minute
	certLife = 24 * time.Hour
)

// secrets are what a log line of the run may never carry.
var secrets = credential.Logged

func usage(format string, a ...any) error {
	return &exit.Error{Kind: exit.Usage, Err: fmt.Errorf(format, a...)}
}

// Run is a proxy that has started.
type Run struct {
	addr, fingerprint string
	done              chan struct{}
	code              int
	err               error
}

// Addr is the host:port the run listens on.
func (r *Run) Addr() string { return r.addr }

// Fingerprint is the lowercase hex SHA-256 of the certificate the run presents to its clients.
func (r *Run) Fingerprint() string { return r.fingerprint }

// Wait returns once the run has stopped and its trace is closed, with its exit code.
func (r *Run) Wait() (int, error) {
	<-r.done
	return r.code, r.err
}

type server struct {
	// debug is the run's debug log, nil without one; debugFile is where it writes.
	debug     *slog.Logger
	debugFile *os.File
	p         *Proxy
	clk       clock.Clock
	start     time.Time
	lim       Limits
	tm        *Templater
	w         *trace.Writer
	ln        net.Listener
	cert      tls.Certificate

	host, dialAddr, hostHeader string
	authority                  string

	seq, connID atomic.Int64
	wg          sync.WaitGroup

	mu       sync.Mutex
	conns    map[*conn]struct{}
	stopping bool
	uploads  []string
	tasks    taskTable
	pin      *[sha256.Size]byte
	pinHeld  bool
	tried    int
	reached  int
	gaps     int
	// turned says a connection past the cap was closed unread, its requests lost with it.
	turned bool
	// listenErr says the listener failed for a reason waiting would not mend.
	listenErr bool

	log      *slog.Logger
	q        *queue
	queueMax int
	stopAt   time.Time
	// cutSeqs are the requests the drain's end cut, each noted by its exchange as it ends; cutting says some were
	// still in flight when the run ended without waiting for them.
	cutSeqs []int
	cutting bool
	active  atomic.Int64 // requests in flight
	// policy says a request was refused as a relay.
	policy      bool
	authFails   int
	authLimit   bool
	maxAuth     int
	roleStarted bool
	roleCtx     context.Context
	roleCancel  context.CancelCauseFunc
	// cutNow is closed by the second signal, once the run is stopping; abortNow by the third, once it has cut.
	cutNow, abortNow chan struct{}
}

var errPin = errors.New("record: upstream certificate changed")

// Start binds the listener and writes the marker and the trace's header. Cancelling ctx stops the run.
func (p *Proxy) Start(ctx context.Context) (*Run, error) {
	s, err := p.newServer()
	if err != nil {
		return nil, err
	}
	run := &Run{addr: s.ln.Addr().String(), fingerprint: s.fingerprint(), done: make(chan struct{})}
	s.authority = run.addr
	s.log.Info("listening", "listen", run.addr, "fingerprint", run.fingerprint)
	go func() {
		run.code, run.err = s.serve(ctx)
		close(run.done)
	}()
	return run, nil
}

func (p *Proxy) newServer() (*server, error) {
	u := p.Upstream
	if u == nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return nil, usage("the upstream is not an https URL with a host and no user information")
	}
	if p.Mode != "" && p.Mode != ModeLocal {
		return nil, usage("only the local mode is built")
	}
	if p.Intent != IntentReadOnly && p.Intent != IntentWrite {
		return nil, usage("the intent is read-only or write")
	}
	if p.MaxAuthFailures < 0 || p.Drain < 0 || p.Queue < 0 {
		return nil, usage("a limit is below zero")
	}
	if !utf8.ValidString(p.Label) {
		return nil, usage("the label is not valid UTF-8")
	}
	if !loopback(p.Listen) {
		return nil, usage("the listen address is not a loopback address")
	}
	tm, err := NewTemplater(p.PathRules)
	if err != nil {
		return nil, usage("%v", err)
	}
	clk := p.Clock
	if clk == nil {
		clk = clock.Real()
	}
	lim := p.Limits
	if lim.Body == 0 {
		lim.Body = DefaultLimits.Body
	}
	if lim.Stored == 0 {
		lim.Stored = DefaultLimits.Stored
	}
	start := clk.Now()
	cert, err := newCertificate(start)
	if err != nil {
		return nil, &exit.Error{Kind: exit.Internal, Err: err}
	}
	listening()
	ln, err := net.Listen("tcp", p.Listen)
	if err != nil {
		return nil, usage("the listen address cannot be listened on")
	}
	s := &server{p: p, clk: clk, start: start, lim: lim, tm: tm, ln: ln, cert: cert, host: u.Hostname(),
		hostHeader: u.Host, dialAddr: net.JoinHostPort(u.Hostname(), portOf(u)), conns: map[*conn]struct{}{},
		queueMax: cmp.Or(p.Queue, DefaultQueue), maxAuth: cmp.Or(p.MaxAuthFailures, DefaultMaxAuthFailures),
		cutNow: make(chan struct{}), abortNow: make(chan struct{})}
	s.roleCtx, s.roleCancel = context.WithCancelCause(context.Background())
	out := io.Discard
	if p.Log != nil {
		out = p.Log
	}
	s.log = logx.New(out, clk, "record", "local", "record", secrets)
	h := trace.Header{Format: trace.Format, Proxy: "tyto record " + version.String(), Mode: "local", Label: p.Label,
		Start: start, DownstreamSHA256: s.fingerprint(), Upstream: u.Host, Intent: string(p.Intent)}
	if s.w, err = trace.Create(p.Out.Path, h, lim.Stored); err != nil {
		_ = ln.Close()
		return nil, &exit.Error{Kind: atrest.Kind(err), Err: errors.New("the trace cannot be made in the output directory")}
	}
	s.w.Limit(traceLimits)
	if p.Debug {
		// The marker is in place before the debug log, which goes under the same rules at rest as the trace.
		f, err := os.OpenFile(filepath.Join(p.Out.Path, DebugFile), os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
		if err != nil {
			_ = ln.Close()
			_ = s.w.Close()
			return nil, &exit.Error{Kind: atrest.Kind(err),
				Err: errors.New("the debug log cannot be made in the output directory")}
		}
		s.debugFile, s.debug = f, logx.New(f, clk, "record", "local", "record", secrets)
	}
	s.q = newQueue(s)
	return s, nil
}

// traceLimits are what a run's trace is held to: what the tools that read a trace whole take. maxConns bounds the
// client connections a run serves at once; one past it is closed unanswered. Variables, so a test may lower them.
var (
	traceLimits = trace.RunLimits
	maxConns    = 128
)

// loopback says whether listen is host:port with host a loopback address, written as one.
func loopback(listen string) bool {
	host, _, err := net.SplitHostPort(listen)
	ip := net.ParseIP(host)
	return err == nil && ip != nil && ip.IsLoopback()
}

func portOf(u *url.URL) string {
	if port := u.Port(); port != "" {
		return port
	}
	return "443"
}

// newCertificate is a self-signed certificate for loopback, good for a day from now less a few minutes' leeway,
// with a key that exists only in memory.
func newCertificate(now time.Time) (tls.Certificate, error) {
	return tlscert.SelfSigned(x509.Certificate{
		Subject: pkix.Name{CommonName: "tyto record"}, NotBefore: now.Add(-certBack), NotAfter: now.Add(certLife),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames: []string{"localhost"}, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback},
	})
}

func (s *server) fingerprint() string {
	sum := sha256.Sum256(s.cert.Certificate[0])
	return hex.EncodeToString(sum[:])
}

// serve accepts clients until ctx ends, lets the requests in flight finish, closes the trace and says how the
// run ended.
func (s *server) serve(ctx context.Context) (int, error) {
	stopped, over := make(chan struct{}), make(chan struct{})
	defer close(over)
	go func() {
		select {
		case <-ctx.Done():
		case <-stopped:
		}
		s.stop()
	}()
	go func() {
		select {
		case <-s.p.Cut:
			// A cut closed before the run was told to stop is no second signal.
			if ctx.Err() == nil && !s.isStopping() {
				return
			}
			close(s.cutNow)
		case <-over:
			return
		}
		select {
		case <-s.p.Abort:
			close(s.abortNow)
		case <-over:
		}
	}()
	conf := &tls.Config{Certificates: []tls.Certificate{s.cert}, MinVersion: tls.VersionTLS12}
	var pause time.Duration
	for {
		nc, err := accept(s.ln)
		if err != nil && !s.isStopping() && transient(err) {
			// Out of descriptors: wait for some to be freed, longer each time, rather than spin or stop.
			pause = min(max(2*pause, 5*time.Millisecond), time.Second)
			t := s.clk.NewTimer(pause)
			select {
			case <-t.C():
			case <-ctx.Done():
				t.Stop()
			}
			continue
		}
		if err != nil {
			if !s.isStopping() {
				s.mu.Lock()
				s.listenErr = true
				s.mu.Unlock()
				s.stop()
			}
			break
		}
		pause = 0
		c, full := s.track(nc, conf)
		if c == nil {
			if full {
				s.q.turnAway(s.clk.Now().Sub(s.start).Seconds())
			}
			_ = nc.Close()
			continue
		}
		s.wg.Add(1)
		go c.serve()
	}
	close(stopped)
	return s.shutdown()
}

// shutdown gives what is in flight the drain to finish, then cuts it, and writes the stop line and closes the
// trace. Past the drain's deadline or the cut, the writer has WriterGrace to finish: a disk that holds it longer
// ends the run without the lines it holds. A signal after the cut ends it at once.
func (s *server) shutdown() (int, error) {
	timer := s.clk.NewTimer(cmp.Or(s.p.Drain, DefaultDrain))
	defer timer.Stop()
	flight := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(flight)
	}()
	var next <-chan struct{} // the signal after the cut, which gives up on the writer
	cut := true
	select {
	case <-flight:
		cut = false
	case <-timer.C():
		next = s.cutNow
	case <-s.cutNow:
		next = s.abortNow
	}
	if cut {
		s.cutFlight()
		s.w.Abandon()
		select {
		case <-flight:
		case <-next:
			// Ending before what it cut has, the run counts it cut.
			s.mu.Lock()
			s.cutting = s.cutting || s.active.Load() > 0
			s.mu.Unlock()
			return s.giveUp()
		}
	}
	s.mu.Lock()
	cuts := slices.Clone(s.cutSeqs)
	s.mu.Unlock()
	slices.Sort(cuts)
	s.q.finish(trace.Stop{T: s.stopAt.Sub(s.start).Seconds(), Cut: cuts[:min(len(cuts), trace.MaxCut)],
		CutMore: max(0, len(cuts)-trace.MaxCut)})
	var grace clock.Timer
	defer func() {
		if grace != nil {
			grace.Stop()
		}
	}()
	var deadline, graceEnd <-chan time.Time
	if cut {
		grace = s.clk.NewTimer(WriterGrace)
		graceEnd = grace.C()
	} else {
		deadline, next = timer.C(), s.cutNow
	}
	for {
		select {
		case <-s.q.done:
			return s.finish(s.w.Close())
		case <-deadline:
			deadline = nil
			grace = s.clk.NewTimer(WriterGrace)
			graceEnd = grace.C()
		case <-next:
			if grace != nil {
				return s.giveUp()
			}
			// The second signal with nothing left in flight: the writer's grace starts, and a third ends it.
			next = s.abortNow
			deadline = nil
			grace = s.clk.NewTimer(WriterGrace)
			graceEnd = grace.C()
		case <-graceEnd:
			return s.giveUp()
		}
	}
}

// giveUp ends the run without waiting for the writer, which takes no more: what it has not written is lost.
func (s *server) giveUp() (int, error) {
	s.q.giveUp()
	s.lost()
	_ = s.w.Close()
	return s.finish(nil)
}

// cutFlight ends every connection; each request it cuts notes itself as it ends.
func (s *server) cutFlight() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.conns {
		c.cancel(errDrain)
	}
}

func transient(err error) bool {
	return errors.Is(err, syscall.EMFILE) || errors.Is(err, syscall.ENFILE)
}

// track takes nc on as a connection of the run, nil when the run is stopping or, as full says, at its cap. Only a
// connection taken on is read, which starts its handshake: one turned away is closed before any.
func (s *server) track(nc net.Conn, conf *tls.Config) (c *conn, full bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping {
		return nil, false
	}
	if len(s.conns) >= maxConns {
		s.turned = true
		return nil, true
	}
	c = s.newConn(nc, conf)
	s.conns[c] = struct{}{}
	return c, false
}

func (s *server) untrack(c *conn) {
	s.mu.Lock()
	delete(s.conns, c)
	s.mu.Unlock()
}

func (s *server) isStopping() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stopping
}

// stop ends the listening and the connections that wait for a request; those with one in flight finish it. The
// role read, which no client waits for, is cut.
func (s *server) stop() {
	s.mu.Lock()
	if !s.stopping {
		s.stopping, s.stopAt = true, s.clk.Now()
	}
	s.mu.Unlock()
	s.roleCancel(errDrain)
	_ = s.ln.Close()
	s.mu.Lock()
	var idle []*conn
	for c := range s.conns {
		if c.state.CompareAndSwap(waiting, ended) {
			idle = append(idle, c)
		}
	}
	s.mu.Unlock()
	for _, c := range idle {
		c.end()
	}
}

func (s *server) finish(closeErr error) (int, error) {
	if s.debugFile != nil {
		closeErr = errors.Join(closeErr, s.debugFile.Close())
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var kinds []exit.Kind
	why := map[exit.Kind]string{}
	note := func(k exit.Kind, what string) {
		kinds = append(kinds, k)
		why[k] = what
	}
	if closeErr != nil {
		note(exit.Internal, "the trace did not close")
	}
	if s.listenErr {
		note(exit.Internal, "the listener failed")
	}
	if s.pinHeld {
		note(exitPin, "the upstream's certificate changed")
	}
	if s.tried > 0 && s.reached == 0 {
		note(exit.Unreachable, "no connection to the upstream succeeded")
	}
	if s.gaps > 0 {
		what := "lines were lost"
		if s.turned {
			what += ", connections past the cap among them"
		}
		note(exitGap, what)
	}
	if s.authLimit {
		note(exitAuth, "the auth-failure limit was reached")
	}
	if s.policy {
		note(exit.Policy, "a request was refused as a relay")
	}
	if len(s.cutSeqs) > 0 || s.cutting {
		note(exitCut, "the drain cut requests in flight")
	}
	k := exit.Resolve([]exit.Kind{exit.Internal, exitPin, exitCut, exit.Policy, exitAuth, exit.Unreachable, exitGap}, kinds...)
	if k == exit.OK {
		return 0, nil
	}
	return int(k), &exit.Error{Kind: k, Err: errors.New(why[k])}
}
