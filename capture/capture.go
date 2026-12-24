// SPDX-License-Identifier: BSD-3-Clause

package capture

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"time"

	"github.com/sineferro/tyto/capture/journal"
	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/credential"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/marker"
	"github.com/sineferro/tyto/internal/wire"
)

const (
	serviceRoot       = "/redfish/v1/"
	defaultSystems    = "/redfish/v1/Systems"
	defaultCollection = "/redfish/v1/SessionService/Sessions"
)

var (
	errPin       = errors.New("capture: the leaf certificate is not the pinned one")
	errUntrusted = errors.New("capture: the leaf certificate is not trusted")
)

// Auth is how the run authenticates: one session, or Basic auth on every request.
type Auth struct {
	Basic          bool
	User, Password string
}

func (a Auth) name() string {
	if a.Basic {
		return "basic"
	}
	return "session"
}

// The defaults of the bounds on the links a crawl holds, on the members it follows per collection that is not a log, and
// on the changes its second pass keeps per resource, which the fixture builder applies as well.
const (
	DefaultMaxLinks     = 500000
	DefaultMaxLinkBytes = 256 << 20
	DefaultMaxMembers   = 2000
	DefaultPass2Changes = 10000
)

// Limits are the load-contract settings.
type Limits struct {
	Interval, Timeout, BackoffBase, BackoffCap time.Duration
	Retries                                    int
	// ErrorRun is the error answers in a row that set off a back-off wait and a health check.
	ErrorRun                  int
	MaxRequests               int
	MaxRuntime, ReloginWindow time.Duration
	MaxBody                   int64 // the most bytes of a body kept
	// LogPages and LogEntries cap each log entry collection: the pages after the first, and the entry
	// resources its pages name.
	LogPages, LogEntries int
	// MaxMembers caps the members the crawl follows of each other collection over all its pages, but for
	// the common seeds' (Registries and JsonSchemas).
	MaxMembers int
	// MaxLinks and MaxLinkBytes bound the links the crawl holds, and the bytes of their pointers, raw
	// forms and keys.
	MaxLinks     int
	MaxLinkBytes int64
	// LatencyFactor paces each send by the time the request before it took; HealthFails and MaxUnhealthy
	// stop a run whose health checks keep failing.
	LatencyFactor, HealthFails int
	MaxUnhealthy               time.Duration
	// ProbeTimeout is the time allowed to each probe, in place of Timeout.
	ProbeTimeout time.Duration
	// Pass2Delay is the wait before the second pass, and Pass2Changes the changes kept per resource.
	Pass2Delay   time.Duration
	Pass2Changes int
}

// Pass2 is what the second pass fetches again.
type Pass2 int

const (
	Pass2None    Pass2 = iota // no second pass
	Pass2Default              // the kinds of resource whose values move
	Pass2All                  // every resource it can compare
)

func (p Pass2) String() string {
	switch p {
	case Pass2Default:
		return "default"
	case Pass2All:
		return "all"
	}
	return "none"
}

// Dir is a directory that a capture is written into, as MakeDir makes one.
type Dir struct{ Path string }

// MakeDir makes the directory out for a capture, new and private to its owner. A git work tree that holds it must ignore
// it, as what a BMC answers is not to be committed by accident. An empty out names captures/raw/<label>-<now> at the root of
// the work tree that holds the working directory, else in the working directory itself.
func MakeDir(out, label string, now time.Time) (Dir, error) {
	dir, err := atrest.Open("", out, label, now)
	return Dir(dir), err
}

// Run is one capture of the service at Target into Out, which holds nothing yet.
type Run struct {
	Target *url.URL
	Auth   Auth
	Limits Limits
	Clock  clock.Clock
	Out    Dir
	// Dial opens every connection the run makes, and Resolver looks up a target given by name.
	Dial     func(ctx context.Context, network, addr string) (net.Conn, error)
	Resolver *net.Resolver

	Platform, Role, Note string
	// States are the named states of the platform the capture shows, which only the operator at the chassis knows.
	States []string
	// Unit is the opaque label of the unit the capture is of, which only the operator at the chassis knows.
	Unit string
	// Family are the seeds the platform's family adds, fetched after the common ones; FamilyName names that family
	// for a resume; and Relay is what a system's Name holds when the family's other controller answers for it.
	Family     []string
	FamilyName string
	Relay      string
	// Pin is the SHA-256 of the leaf certificate the target must present; nil pins nothing.
	Pin []byte
	// Insecure takes the target's certificate unverified when nothing pins it.
	Insecure bool
	// RootCAs verify the target's certificate when nothing pins it and the run is not Insecure; nil is the system store.
	RootCAs *x509.CertPool
	// Probes sends the probe catalogue once the crawl is complete.
	Probes bool
	// Pass2 is what the second pass fetches again once the probes are done.
	Pass2 Pass2
	// Log, when given, takes the lines the run writes as it goes.
	Log *slog.Logger
	// Abandon, once closed, ends the logout and any DELETE the run still owes, as a second signal does.
	Abandon <-chan struct{}
	// Hold hands the lock on Out to the caller, in the Summary of a run that ends with no error, for a phase that reads Out
	// after it.
	Hold bool

	resume *opened // the capture in Out this run goes on with
}

// Summary is how a run ended.
type Summary struct {
	Exit int
	// Stop is capdir.StopComplete or the reason the run stopped early.
	Stop capdir.Stop
	// Logout is why the session could not be deleted; nil when it was, or none was made.
	Logout error
	// Leaf is the SHA-256, in hex, of the first leaf certificate refused, as not the pinned one or not trusted; empty
	// when none was.
	Leaf string
	// Held is the lock on Out a run told to Hold hands over, which the caller closes; nil when there is none.
	Held io.Closer
	// Ended says the capture cannot be resumed: complete, or stopped for good.
	Ended bool
	// Removed says the run left no output: refused at its first connection, it held no answer.
	Removed bool
}

// stop ends the run early: why, and the exit code it carries.
type stop struct {
	reason capdir.Stop
	kind   exit.Kind
}

// stopped is the stop for reason, with the exit code it gives.
func stopped(reason capdir.Stop) *stop { return &stop{reason, exitOf(reason)} }

// precedence orders the conditions a run can end with, most severe first.
var precedence = []exit.Kind{exit.Internal, exit.Policy, ExitAuth, exit.Unreachable, ExitPartial, ExitLogout}

// state is one run under way.
// maxBodies is the most bytes a capture's bodies total, over all its runs.
var maxBodies int64 = capdir.MaxBodies

type state struct {
	pacer
	r  *Run
	tc guardedClient
	w  *capdir.Writer
	c  capdir.Capture // capture.json as it will end

	final      context.Context // the logout's: the first signal does not end it, Abandon does
	seq, sent  int
	cr         *crawler
	root       *item             // the service root's, which is read before any credentials are sent
	firsts     map[*item]*answer // each item's last first-pass answer, when the second pass could take it
	addrs      []netip.Addr      // the target's addresses, until one connects and stays alone
	dns        time.Duration
	tlsSeen    bool
	trusted    bool   // a handshake's leaf was taken
	pinFailed  string // the SHA-256, in hex, of the first leaf refused
	collection string
	systems    string
	token      string
	session    string
	lost       error // why a session a login made was not taken, so may be left on the BMC
	reloginAt  time.Time
	witness    string           // the first resource read that needs the credentials, asked again when another answers 401
	refusing   bool             // a resource was refused though the credentials were taken
	loggedIn   bool             // the login step is behind the run
	writeErr   *stop            // the first failure to write the output, held until the next request
	probes     []capdir.Probe   // one per catalogue entry once the probe phase was reached
	vol        *capdir.Volatile // volatile.json as it will end, once the second pass was reached

	lockF     *os.File
	j         journal.Journal               // the journal as last written, but for what the state above keeps
	pin       []byte                        // the leaf every handshake must present; nil pins nothing
	lastLine  int                           // the last line written
	pending   bool                          // a line was written since the journal last was
	undeleted []string                      // sessions not yet deleted, the current one first
	dropped   int                           // sessions an earlier run dropped from its journal, never to be deleted now
	stale     []string                      // sessions earlier runs left, for a resume to delete
	staleErr  error                         // why one of them was not deleted
	prior     *prior                        // what the earlier runs' lines did, for a resume
	named     probeRoot                     // what the service root named for the probes
	rebuilt   *stop                         // the stop the rebuild of the crawl met before a resume sent anything
	ids       []string                      // the Systems members, once read
	relays    []string                      // the systems the start host state found relaying
	held      []func() (*capdir.Body, bool) // write the requests sent while holding, in order, at commit
	holding   bool                          // from the root GET until the login's token is known, and a resume's root checked
	unheld    bool                          // the held bodies are dropped, not written: a token the run refused may be in them
	tookHeld  string                        // the session a held login made
	salt      []byte                        // the capture's, which the key to the runs' secrets is drawn from
	key       credential.Key
	pw        credential.Scrub   // the password's forms alone, which no digest the journal holds may be of
	issued    [][]journal.Digest // the digests of the tokens the runs issued, oldest first, for the journal
	issuedOut int                // tokens dropped from issued to bound it
	hidden    []journal.Digest   // the digests of sessions earlier runs left whose paths hold a secret
	refusal   error              // why a resume was refused once its root was read
	tookUp    bool               // takeUp ran
	// scrub replaces the run's own secrets, the password, the Basic credential and each token issued, wherever the
	// BMC echoes them, in everything the run writes of what the BMC sent.
	scrub   credential.Scrub
	takeErr error // why takeUp failed
}

// Do runs the capture. Cancelling ctx stops it as a signal does.
func (r *Run) Do(ctx context.Context) (Summary, error) {
	if r.resume != nil {
		if err := r.anchored(); err != nil {
			return Summary{Exit: int(exit.Usage)}, err
		}
	}
	s := r.started()
	begin, failed := s.begun, exit.Internal
	if r.resume != nil {
		begin, failed = s.reopen, exit.Usage
	}
	err := begin()
	held := false
	if s.lockF != nil {
		defer func() {
			if !held {
				s.lockF.Close()
			}
		}()
	}
	if err != nil {
		return Summary{Exit: int(failed)}, err
	}
	if r.Insecure && s.pin != nil && r.Log != nil {
		r.Log.Info("the leaf is pinned: --insecure changes nothing")
	}
	conf := &tls.Config{ServerName: r.Target.Hostname(), RootCAs: r.RootCAs, Time: r.Clock.Now, VerifyConnection: s.verify}
	if r.Insecure || s.pin != nil {
		// A BMC's certificate is mostly self-signed: the pin holds it, or the operator takes it as it is.
		conf.InsecureSkipVerify = true
	}
	s.tc = guardedClient{Guard: new(guard), Wire: &wire.Client{
		Addr: net.JoinHostPort(r.Target.Hostname(), port(r.Target)), Dial: s.dial, Clock: r.Clock,
		Timeout: r.Limits.Timeout, MaxBody: r.Limits.MaxBody, TLS: conf,
	}}
	defer s.tc.Wire.Close()
	final, abandon := context.WithCancel(context.WithoutCancel(ctx))
	defer abandon()
	go func() {
		select {
		case <-r.Abandon:
			abandon()
		case <-final.Done():
		}
	}()
	s.final = final

	loggedOut := false
	defer func() {
		if !loggedOut { // a panic, or a return before the logout below
			_, _, _ = s.logout()
		}
	}()
	stopped := s.crawl(ctx)
	if s.refusal != nil {
		return Summary{Exit: int(exit.Usage)}, s.refusal
	}
	if err := s.takeUp(); err != nil {
		return Summary{Exit: int(exit.Internal)}, err
	}
	if stopped != nil && s.probes == nil && len(s.j.Probes) > 0 && s.cr != nil {
		s.probe(ctx, s.named, s.prior, stopped) // what earlier runs probed, the rest unsent
	}
	loggedOut = true
	logout, refused, lerr := s.logout()
	s.flush()
	s.finish()
	reason, kinds := capdir.StopComplete, []exit.Kind{}
	for _, st := range []*stop{stopped, refused, s.writeErr} {
		if st == nil {
			continue
		}
		kinds = append(kinds, st.kind)
		if reason == capdir.StopComplete {
			reason = st.reason
		}
	}
	if s.staleErr != nil {
		lerr = errors.Join(lerr, s.staleErr)
	}
	if n := s.droppedNow(); n > 0 {
		lerr = errors.Join(lerr, fmt.Errorf("%d sessions possibly left: dropped from the journal before their DELETE", n))
		s.dropped, s.undeleted = 0, s.undeleted[:min(len(s.undeleted), journal.MaxSessions)]
	}
	if lerr != nil {
		kinds = append(kinds, ExitLogout)
	}
	s.c.End, s.c.Logout, s.c.Stop = r.Clock.Now().UTC(), logout, reason
	s.c.Exit = int(exit.Resolve(precedence, kinds...))
	s.j.Runs[len(s.j.Runs)-1].Stop = reason
	if len(s.j.Runs) > 1 {
		s.c.Runs = slices.Clone(s.j.Runs)
	}
	sum := Summary{Exit: s.c.Exit, Stop: reason, Logout: lerr, Leaf: s.pinFailed, Ended: ends(reason, len(s.j.Runs))}
	cerr := s.w.Close(s.scrubbed(s.c))
	killHook("close", s.lastLine)
	if cerr != nil && ends(reason, len(s.j.Runs)) {
		reason = capdir.StopWriteError // capture.json does not say the capture ended, so a resume ends it
		s.j.Runs[len(s.j.Runs)-1].Stop = reason
	}
	if err := errors.Join(cerr, s.ended(reason)); err != nil {
		if !s.loggedIn {
			return sum, err
		}
		sum.Stop, sum.Ended = capdir.StopWriteError, ends(reason, len(s.j.Runs))
		sum.Exit = int(exit.Resolve(precedence, append(kinds, exitOf(capdir.StopWriteError))...))
		return sum, nil
	}
	if r.resume == nil && reason == capdir.StopPin && !s.trusted {
		// Refused at its first connection, the run holds no answer, and an ended capture of nothing is only litter.
		sum.Removed = true
		return sum, os.RemoveAll(r.Out.Path)
	}
	if r.Hold {
		sum.Held, held = s.lockF, true
	}
	return sum, nil
}

func (r *Run) started() *state {
	now := r.Clock.Now()
	s := &state{pacer: pacer{lim: &r.Limits, start: now}, r: r, c: capdir.Capture{
		Tool: marker.Capture.Name(), Start: now.UTC(), Target: r.Target.String(), PlatformID: r.Platform, Role: r.Role,
		Note: r.Note, States: r.States, Unit: r.Unit,
		Auth: r.Auth.name(), Family: r.FamilyName, Logout: "none", Limits: limits(r.Limits), Caps: []capdir.Cap{},
		Probes: capdir.Probes{Catalogue: catalogue, Enabled: r.Probes}, Pass2: r.Pass2.String(),
	}}
	s.scrub.Add(r.Auth.Password)
	s.pw.Add(r.Auth.Password)
	s.pw.Add(r.Auth.User + ":" + r.Auth.Password)
	if r.Auth.Basic {
		s.scrub.Add(r.Auth.User + ":" + r.Auth.Password)
	}
	s.salt = make([]byte, 32)
	_, _ = rand.Read(s.salt) // it never returns an error
	s.key = credential.NewKey(r.Auth.Password, s.salt)
	return s
}

// port is u's port, or https's own when it names none.
func port(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	return "443"
}

func limits(l Limits) capdir.Limits {
	return capdir.Limits{
		IntervalMS: millis(l.Interval), TimeoutMS: millis(l.Timeout), BackoffBaseMS: millis(l.BackoffBase),
		BackoffCapMS: millis(l.BackoffCap), Retries: l.Retries, ErrorRun: l.ErrorRun, MaxRequests: l.MaxRequests,
		MaxRuntimeMS: millis(l.MaxRuntime), ReloginWindowMS: millis(l.ReloginWindow), MaxBody: l.MaxBody,
		LogPages: l.LogPages, LogEntries: l.LogEntries, MaxMembers: new(l.MaxMembers), MaxLinks: l.MaxLinks,
		MaxLinkBytes: l.MaxLinkBytes, LatencyFactor: l.LatencyFactor,
		Pass2DelayMS: millis(l.Pass2Delay), Pass2Changes: l.Pass2Changes,
		HealthFails: l.HealthFails, MaxUnhealthyMS: millis(l.MaxUnhealthy), ProbeTimeoutMS: millis(l.ProbeTimeout),
	}
}

// opened reads the plan from root and logs in, as far as each goes: it returns the stop that ended it.
func (s *state) opened(ctx context.Context, root reply) *stop {
	if root.resp == nil {
		return stopped(capdir.StopUnreachable)
	}
	if s.cr == nil {
		if st := s.rooted(root); st != nil {
			return st
		}
		if st := s.begin(root); st != nil {
			return st
		}
	}
	if s.tc.Guard.SetCollection(s.collection) != nil {
		return stopped(capdir.StopAuth)
	}
	if !s.r.Auth.Basic {
		return s.login(ctx)
	}
	return s.keyed()
}

func (s *state) crawl(ctx context.Context) *stop {
	if st := s.resolve(ctx); st != nil {
		return st
	}
	p := cmp.Or(s.prior, &prior{})
	// Nothing is written until the login's token is known, so the root and the login's own answer are scrubbed of
	// it, nor on a resume until the live root names the recorded session collection.
	s.holding = true
	root, st := s.do(ctx, call{phase: capdir.PhaseSession, method: "GET", target: serviceRoot, keep: true})
	if s.r.resume != nil {
		if s.anchor(root); s.refusal != nil {
			return nil
		}
		if s.takeUp() != nil {
			return nil
		}
	}
	st = cmp.Or(st, s.opened(ctx, root))
	var shorter bool
	root.file, shorter = s.commit()
	if planned := s.prior == nil || s.prior.root == nil; planned && shorter {
		// Past --max-body as written, as a resume reads it back: the plan, made from it as read, ends as rooted ends one.
		st = cmp.Or(st, stopped(capdir.StopPolicy))
	} else if s.root != nil && planned {
		s.keep(s.root, root) // its body file is written only now
	}
	// A resume that logs in deletes the earlier runs' sessions even as a policy stop ends it: the run ends, and
	// its journal with it.
	if s.r.resume != nil && (st == nil || st.reason == capdir.StopPolicy && s.session != "") {
		s.reloginAt = s.r.Clock.Now()
		st = cmp.Or(st, s.deleteStale())
	}
	if st != nil {
		return st
	}
	s.loggedIn = true
	if s.c.Sessions.Start == nil {
		if s.c.Sessions.Start, st = s.snapshot(ctx); st != nil {
			return st
		}
	}
	if s.c.HostState.Start == nil {
		if s.ids, st = s.members(ctx, p.members); st != nil {
			return st
		}
		var start map[string]string
		if start, s.relays, st = s.powerStates(ctx, s.ids, p.startHost); st != nil {
			return st
		}
		s.c.HostState.Start = start
	}
	s.cr.picks.relays = s.relays
	if s.rebuilt != nil {
		return s.rebuilt
	}
	if st := s.drain(ctx); st != nil {
		return st
	}
	if s.refusing && s.witness == "" {
		return stopped(capdir.StopAuth) // a login that opens nothing is as good as refused
	}
	if s.r.Probes {
		if st := s.probe(ctx, s.named, p, nil); st != nil {
			return st
		}
	}
	if st := s.pass2(ctx, p); st != nil {
		return st
	}
	if s.c.HostState.End, _, st = s.powerStates(ctx, s.ids, p.endHost); st != nil {
		return st
	}
	changed := !maps.Equal(s.c.HostState.Start, s.c.HostState.End)
	s.c.HostState.Changed = &changed
	if p.endSnap != nil {
		s.c.Sessions.End = s.snapshotOf(*p.endSnap, p.sessions)
	} else if s.c.Sessions.End, st = s.snapshot(ctx); st != nil {
		return st
	}
	return s.writeErr
}

// resolve looks the target's name up once, with the run's resolver. A signal during the lookup
// ends the run as a signal does anywhere else.
func (s *state) resolve(ctx context.Context) *stop {
	host := s.r.Target.Hostname()
	if a, err := netip.ParseAddr(host); err == nil {
		s.addrs = []netip.Addr{a}
		return nil
	}
	t := s.r.Clock.Now()
	addrs, err := s.r.Resolver.LookupNetIP(ctx, "ip", host)
	s.dns = s.r.Clock.Now().Sub(t)
	switch {
	case ctx.Err() != nil:
		return stopped(capdir.StopSignal)
	case err != nil:
		return stopped(capdir.StopUnreachable)
	}
	s.addrs = addrs
	return nil
}

// dial tries the target's addresses in order and keeps the first that connects for every later
// connection. The address the wire client was given is the name, which is not dialled again. Of several,
// each has its share of the exchange's time, so one that never connects leaves the next its turn.
func (s *state) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	share := s.r.Limits.Timeout / time.Duration(max(len(s.addrs), 1))
	var errs []error
	for _, a := range s.addrs {
		conn, err := s.dialWithin(ctx, share, len(s.addrs) > 1, network, net.JoinHostPort(a.String(), port))
		if err == nil {
			s.addrs = []netip.Addr{a}
			return conn, nil
		}
		errs = append(errs, err)
	}
	return nil, errors.Join(errs...)
}

// dialWithin dials addr, given up after d when bounded.
func (s *state) dialWithin(ctx context.Context, d time.Duration, bounded bool, network, addr string) (net.Conn, error) {
	if !bounded {
		return s.r.Dial(ctx, network, addr)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	t := s.r.Clock.AfterFunc(d, cancel)
	defer t.Stop()
	return s.r.Dial(ctx, network, addr)
}

// verify records the first handshake's facts, warning then when the leaf is taken unverified, and holds every
// leaf to the pin.
func (s *state) verify(cs tls.ConnectionState) error {
	leaf := cs.PeerCertificates[0]
	sum := sha256.Sum256(leaf.Raw)
	fingerprint := hex.EncodeToString(sum[:])
	if !s.tlsSeen {
		s.tlsSeen = true
		s.c.TLS = capdir.TLSFacts{Version: tls.VersionName(cs.Version), Cipher: tls.CipherSuiteName(cs.CipherSuite),
			LeafSHA256: fingerprint, Subject: leaf.Subject.String(), Issuer: leaf.Issuer.String()}
		if s.pin == nil && s.r.Insecure {
			if s.r.Log != nil {
				s.r.Log.Warn("the leaf certificate is not pinned: pass its leafSha256 as --tls-fingerprint to pin it",
					"leafSha256", fingerprint)
			}
			// Unverified, the first leaf is all the run knows of the BMC: a later connection must present it too.
			s.pin = sum[:]
		}
	}
	if s.pin != nil && !bytes.Equal(sum[:], s.pin) {
		if s.pinFailed == "" {
			s.pinFailed = fingerprint
		}
		return errPin
	}
	s.trusted = true
	return nil
}

// untrusted notes the first leaf a verification refused, as verify notes one the pin refused. It logs the leaf's
// SHA-256 and never the verifier's words, which quote the certificate's names.
func (s *state) untrusted(e *tls.CertificateVerificationError) error {
	if s.pinFailed == "" && len(e.UnverifiedCertificates) > 0 {
		sum := sha256.Sum256(e.UnverifiedCertificates[0].Raw)
		s.pinFailed = hex.EncodeToString(sum[:])
		if s.r.Log != nil {
			s.r.Log.Error("the leaf certificate is not trusted: check its leafSha256 against the BMC and pass it as "+
				"--tls-fingerprint, or give the CAs that sign it as ca", "leafSha256", s.pinFailed)
		}
	}
	return errUntrusted
}

// scrubbed is c with what it holds of the BMC's scrubbed of the run's secrets: the paths it names, the host states
// and the certificate's names.
func (s *state) scrubbed(c capdir.Capture) capdir.Capture {
	states := func(m map[string]string) map[string]string {
		if m == nil {
			return nil
		}
		out := make(map[string]string, len(m))
		for k, v := range m {
			out[s.scrub.String(k)] = s.scrub.String(v)
		}
		return out
	}
	c.HostState.Start, c.HostState.End = states(c.HostState.Start), states(c.HostState.End)
	c.TLS = s.scrubbedTLS(c.TLS)
	c.Caps = slices.Clone(c.Caps)
	for i := range c.Caps {
		c.Caps[i].Collection = s.scrub.String(c.Caps[i].Collection)
	}
	return c
}

// scrubbedTLS is t with the certificate's names scrubbed of the run's secrets.
func (s *state) scrubbedTLS(t capdir.TLSFacts) capdir.TLSFacts {
	t.Subject, t.Issuer = s.scrub.String(t.Subject), s.scrub.String(t.Issuer)
	return t
}
