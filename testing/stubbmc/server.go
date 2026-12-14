// SPDX-License-Identifier: BSD-3-Clause

package stubbmc

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"slices"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/testing/testkit"
)

// limits bound what the stub keeps, so a runaway client fails its test rather than exhausting the machine.
type limits struct {
	requests, requestBytes int // the log: entries, and their methods, targets and headers
	events                 int
	conns                  int // open at once
	createBody             int // a session-create body, which the stub keeps to read
}

// The bounds are far above any test's use: at most about 1500 requests, 83 MB of heads, 270 events, 20 open
// connections and a 16 KiB session-create body.
var defaultLimits = limits{requests: 1 << 16, requestBytes: 256 << 20, events: 1 << 16, conns: 1 << 10, createBody: 1 << 20}

var errOverflow = errors.New("stubbmc: a request or connection passed the stub's bounds and was refused")

// Server is the scripted HTTPS BMC. All its methods are safe for concurrent use. It is used once: New, then Start or
// StartOn, then Close.
type Server struct {
	script   *Script
	clk      clock.Clock
	lim      limits        // set by New, or before Start
	sessions *sessionStore // nil without a sessions block
	done     chan struct{} // closed by Close, to end every timed wait
	wg       sync.WaitGroup
	cert     *tls.Certificate // set by Start, then read-only
	swapCert *tls.Certificate // what a swap presents, if the script has one
	began    time.Time        // when Start ran, which a time swap counts from
	tree     *os.Root         // set by Start, then read-only
	pipes    *Pipes           // set by StartOn: the network listened on, in place of TCP

	// mu guards everything below, the session store included.
	mu        sync.Mutex
	ln        net.Listener // nil inside a refusal window
	hold      *os.File     // inside a refusal window on TCP, the socket that keeps the port
	addr      string
	started   bool
	closed    bool
	refusing  int   // window starts minus window ends seen so far
	reopenErr error // the port could not be held through a window, or taken back after it
	timers    []clock.Timer
	conns     map[net.Conn]struct{}
	connSeq   int
	log       []Entry
	logBytes  int
	events    []ConnEvent
	overflow  bool          // something past a bound was refused
	changed   chan struct{} // closed and replaced whenever the log or the events change
	counts    []int
}

// New returns a server for script on clk. It does not listen, and does not check script, until Start. The server
// reads script for as long as it runs, and sizes its rule counters from it now, so script must not change after New.
func New(script *Script, clk clock.Clock) *Server {
	s := &Server{
		script:  script,
		clk:     clk,
		lim:     defaultLimits,
		done:    make(chan struct{}),
		changed: make(chan struct{}),
		conns:   map[net.Conn]struct{}{},
		counts:  make([]int, len(script.Rules)),
	}
	if script.Sessions != nil {
		s.sessions = &sessionStore{cfg: script.Sessions}
	}
	return s
}

// Start listens on a loopback port. It returns an exit.Usage error for a script that is not valid, and an error when
// the server has been started or closed already. Edges of a refusal window that are due at Start have run before it
// returns, so a dial right after it sees them.
func (s *Server) Start() error { return s.start(nil) }

// StartOn is Start on a port of p, an in-memory network, and the same address through any refusal window.
func (s *Server) StartOn(p *Pipes) error { return s.start(p) }

func (s *Server) start(p *Pipes) error {
	s.mu.Lock()
	err := s.listen(p)
	s.mu.Unlock()
	if err != nil {
		return err
	}
	// Edges due at Start run here, not through AfterFunc: on the real clock that runs on another
	// goroutine, and a dial right after Start would race it.
	var timers []clock.Timer
	edge := func(at time.Duration, delta int) {
		if at <= 0 {
			s.refuseEdge(delta)
			return
		}
		timers = append(timers, s.clk.AfterFunc(at, func() { s.refuseEdge(delta) }))
	}
	for _, w := range s.script.Refuse {
		edge(w.From, +1)
		edge(w.From+w.For, -1)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		stopAll(timers)
		return nil
	}
	s.timers = timers
	return nil
}

// listen requires s.mu held.
func (s *Server) listen(p *Pipes) error {
	switch {
	case s.closed:
		return errors.New("stubbmc: server closed")
	case s.started:
		return errors.New("stubbmc: server already started")
	}
	if err := validate(s.script); err != nil {
		return &exit.Error{Kind: exit.Usage, Err: err}
	}
	s.began = s.clk.Now()
	cert, swapCert, err := certificates(s.script.TLS, s.began)
	if err != nil {
		return err
	}
	s.pipes = p
	addr := testkit.Loopback()
	if s.script.Host != "" {
		addr = net.JoinHostPort(s.script.Host, "0")
	}
	ln, err := s.listenAt(addr)
	if err != nil {
		return err
	}
	if s.script.Tree != "" {
		if s.tree, err = os.OpenRoot(s.script.Tree); err != nil {
			ln.Close()
			return err
		}
	}
	s.cert, s.swapCert = cert, swapCert
	s.ln, s.addr, s.started = ln, ln.Addr().String(), true
	s.wg.Add(1)
	go s.acceptLoop(ln)
	return nil
}

// refuseEdge counts a window's start (+1) or end (-1) and sets the listener to match. Counting
// rather than toggling keeps overlapping windows, and edges that fire out of order, right.
func (s *Server) refuseEdge(delta int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refusing += delta
	switch {
	case s.closed:
	case s.refusing > 0 && s.ln != nil:
		// The port is held before the listener goes, so no other listener can take it inside the window.
		if s.pipes == nil {
			hold, err := holdPort(s.addr)
			if err != nil {
				s.reopenErr = errors.Join(s.reopenErr,
					fmt.Errorf("stubbmc: holding %s through a refusal window: %w", s.addr, err))
			}
			s.hold = hold
		}
		s.ln.Close()
		s.ln = nil
	case s.refusing <= 0 && s.ln == nil:
		ln, err := s.listenAt(s.addr)
		if err != nil {
			s.reopenErr = errors.Join(s.reopenErr, fmt.Errorf("stubbmc: taking back %s after a refusal window: %w", s.addr, err))
			return
		}
		s.releaseHold()
		s.ln = ln
		s.wg.Add(1)
		go s.acceptLoop(ln)
	}
}

// releaseHold requires s.mu held.
func (s *Server) releaseHold() {
	if s.hold != nil {
		s.hold.Close()
		s.hold = nil
	}
}

// listenAt listens on addr. On TCP the listener shares its port with the socket that holds it through a refusal
// window, so the port changes hands without ever being free.
func (s *Server) listenAt(addr string) (net.Listener, error) {
	if s.pipes != nil {
		return s.pipes.Listen(addr)
	}
	lc := net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) error {
		var err error
		cerr := c.Control(func(fd uintptr) { err = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_REUSEPORT, 1) })
		return errors.Join(cerr, err)
	}}
	return lc.Listen(context.Background(), "tcp", addr)
}

// holdPort binds a TCP socket to addr, an IPv4 address and port, without listening: a dial meets a refusal, as at a
// closed port, yet no listener that does not share the port can take it. The net package cannot bind without
// listening.
func holdPort(addr string) (*os.File, error) {
	ap, err := netip.ParseAddrPort(addr)
	if err != nil {
		return nil, err
	}
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM, 0)
	if err != nil {
		return nil, os.NewSyscallError("socket", err)
	}
	unix.CloseOnExec(fd)
	f := os.NewFile(uintptr(fd), "hold "+addr)
	if err := unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_REUSEPORT, 1); err != nil {
		f.Close()
		return nil, os.NewSyscallError("setsockopt", err)
	}
	if err := unix.Bind(fd, &unix.SockaddrInet4{Port: int(ap.Port()), Addr: ap.Addr().As4()}); err != nil {
		f.Close()
		return nil, os.NewSyscallError("bind", err)
	}
	return f, nil
}

func stopAll(timers []clock.Timer) {
	for _, t := range timers {
		t.Stop()
	}
}

// Addr is the host:port the server listens on, the same through any refusal window. It is empty before Start.
func (s *Server) Addr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addr
}

// Log returns a copy of every request received so far, in arrival order, refused ones included. A request is logged
// once its head is read, before its body or answer, and one past the stub's bounds is not logged.
func (s *Server) Log() []Entry {
	log, _ := s.logSnapshot()
	return log
}

// logSnapshot copies the log with the channel that closes when it next changes.
func (s *Server) logSnapshot() ([]Entry, <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Entry, len(s.log))
	for i, e := range s.log {
		e.Headers = append([]wire.Header(nil), e.Headers...)
		out[i] = e
	}
	return out, s.changed
}

// logChanged requires s.mu held.
func (s *Server) logChanged() {
	close(s.changed)
	s.changed = make(chan struct{})
}

// WaitLog waits until cond holds for the log, and returns an error after timeout. The timeout runs on the time
// package's clock, which is a synctest bubble's own in one, and never on the injected clock, so advancing a Driven
// clock does not end it. cond is called with a snapshot, and again after each change. The stub
// reads on its own goroutines, so a test that sends a request must wait for it to be logged.
func (s *Server) WaitLog(cond func([]Entry) bool, timeout time.Duration) error {
	return waitFor(s.logSnapshot, "the log", cond, timeout)
}

func waitFor[T any](snapshot func() ([]T, <-chan struct{}), what string, cond func([]T) bool, timeout time.Duration) error {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		items, changed := snapshot()
		if cond(items) {
			return nil
		}
		select {
		case <-changed:
		case <-deadline.C:
			return fmt.Errorf("stubbmc: timed out waiting for %s", what)
		}
	}
}

// Close stops listening, ends every timed wait, closes every open connection and waits for the stub's goroutines. It
// returns the errors of holding the port through a refusal window or taking it back after, and of any request or
// connection the stub refused for passing its bounds, so a test that checks it also checks the bounds. A second call
// does nothing and returns nil.
func (s *Server) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	close(s.done)
	stopAll(s.timers)
	ln := s.ln
	s.ln = nil
	s.releaseHold()
	err := s.reopenErr
	if s.overflow {
		err = errors.Join(err, errOverflow)
	}
	open := make([]net.Conn, 0, len(s.conns))
	for c := range s.conns {
		open = append(open, c)
	}
	s.mu.Unlock()

	if ln != nil {
		err = errors.Join(err, ln.Close())
	}
	for _, c := range open {
		c.Close()
	}
	s.wg.Wait()
	if s.tree != nil {
		s.tree.Close()
	}
	return err
}

// Events returns a copy of every connection event so far, in order: each connection opens, may handshake, and closes.
func (s *Server) Events() []ConnEvent {
	events, _ := s.eventSnapshot()
	return events
}

func (s *Server) eventSnapshot() ([]ConnEvent, <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.events), s.changed
}

// WaitEvents is WaitLog for the connection events.
func (s *Server) WaitEvents(cond func([]ConnEvent) bool, timeout time.Duration) error {
	return waitFor(s.eventSnapshot, "the connection events", cond, timeout)
}

// logEvent requires s.mu held.
func (s *Server) logEvent(e ConnEvent) {
	if len(s.events) >= s.lim.events {
		s.overflow = true
		return
	}
	e.At = s.clk.Now()
	s.events = append(s.events, e)
	s.logChanged()
}

func (s *Server) certificate() *tls.Certificate {
	if s.swapCert == nil {
		return s.cert
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sw := s.script.TLS.Swap
	if sw.Ordinal > 0 && len(s.log) >= sw.Ordinal-1 || sw.At > 0 && !s.clk.Now().Before(s.began.Add(sw.At)) {
		return s.swapCert
	}
	return s.cert
}
