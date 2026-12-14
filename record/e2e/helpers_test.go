// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/internal/marker"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/record"
	"github.com/sineferro/tyto/testing/stubbmc"
	"github.com/sineferro/tyto/testing/testkit"
)

// epoch is years from the wall clock, so a certificate checked against the wall clock in place of the
// run's own fails.
var epoch = time.Date(2030, 6, 3, 9, 0, 0, 0, time.UTC)

// failsafe bounds every wait on an event, so a proxy that never delivers fails rather than hangs.
const failsafe = 10 * time.Second

const (
	label  = "leveller"
	mockup = "../../testing/testdata/dmtf/public-rackmount1"
	system = "/redfish/v1/Systems/437XR1138R2"
)

// bmc is a stub BMC on loopback, its clock the run's. holds reports each wait the stub arms on it, which
// the proxy's own timers on the same clock cannot be mistaken for.
type bmc struct {
	*stubbmc.Server
	holds chan time.Duration
}

func serveStub(t *testing.T, sc *stubbmc.Script, clk *clock.Driven) *bmc {
	t.Helper()
	holds := make(chan time.Duration, 64)
	s := stubbmc.New(sc, stubbmc.HoldClock{Clock: clk, Holds: holds})
	testkit.Must(t, s.Start())
	t.Cleanup(func() { s.Close() })
	return &bmc{Server: s, holds: holds}
}

// held waits until the stub arms a wait of d.
func (b *bmc) held(t *testing.T, d time.Duration) {
	t.Helper()
	select {
	case got := <-b.holds:
		if got != d {
			t.Fatalf("the stub armed a wait of %v, want %v", got, d)
		}
	case <-time.After(failsafe):
		t.Fatalf("the stub never armed its wait of %v", d)
	}
}

func (b *bmc) waitLog(t *testing.T, what string, cond func([]stubbmc.Entry) bool) {
	t.Helper()
	if err := b.WaitLog(cond, failsafe); err != nil {
		t.Fatalf("waiting for %s: %v", what, err)
	}
}

func (b *bmc) waitEvents(t *testing.T, what string, cond func([]stubbmc.ConnEvent) bool) {
	t.Helper()
	if err := b.WaitEvents(cond, failsafe); err != nil {
		t.Fatalf("waiting for %s: %v", what, err)
	}
}

func script(rules ...stubbmc.Rule) *stubbmc.Script {
	return &stubbmc.Script{Tree: mockup, Rules: rules}
}

// answer is a rule that answers method and path with status, the headers and body, and a Content-Length.
func answer(method, path string, status int, body string, headers ...wire.Header) stubbmc.Rule {
	headers = append(headers, wire.Header{Name: "Content-Length", Value: strconv.Itoa(len(body))})
	return stubbmc.Rule{Match: stubbmc.Match{Method: method, Path: path},
		Respond: stubbmc.Respond{Status: status, Reason: http.StatusText(status), Headers: headers, Body: []byte(body)}}
}

func nth(r stubbmc.Rule, n int) stubbmc.Rule {
	r.Match.Ordinal = n
	return r
}

// rig is one proxy run in front of one stub, both on one driven clock.
type rig struct {
	t      *testing.T
	clk    *clock.Driven
	bmc    *bmc
	proxy  *record.Proxy
	run    *record.Run
	out    string
	cancel context.CancelFunc

	mu      sync.Mutex
	closers []io.Closer
	waited  bool
}

// setup makes the rig's stub and proxy without starting the proxy; edit may change either.
func setup(t *testing.T, sc *stubbmc.Script) *rig {
	t.Helper()
	clk := clock.NewDriven(epoch)
	r := &rig{t: t, clk: clk, bmc: serveStub(t, sc, clk)}
	r.proxy = r.newProxy("https://" + r.bmc.Addr())
	return r
}

func (r *rig) newProxy(upstream string) *record.Proxy {
	r.t.Helper()
	u, err := url.Parse(upstream)
	if err != nil {
		r.t.Fatal(err)
	}
	out, err := atrest.Open("", filepath.Join(r.t.TempDir(), "out"), label, epoch)
	if err != nil {
		r.t.Fatal(err)
	}
	r.out = out.Path
	return &record.Proxy{Listen: testkit.Loopback(), Upstream: u, Label: label, Clock: r.clk, Out: out, InsecureUpstream: true,
		Intent: record.IntentWrite}
}

// newRig starts a proxy, as edit leaves it, in front of a stub serving sc.
func newRig(t *testing.T, sc *stubbmc.Script, edit func(*record.Proxy)) *rig {
	t.Helper()
	r := setup(t, sc)
	if edit != nil {
		edit(r.proxy)
	}
	r.start()
	return r
}

func (r *rig) start() {
	r.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	run, err := r.proxy.Start(ctx)
	if err != nil {
		cancel()
		r.t.Fatalf("Start: %v", err)
	}
	r.adopt(run, cancel)
}

// adopt takes a run started on the rig's proxy as the rig's own, to stop when the test ends.
func (r *rig) adopt(run *record.Run, cancel context.CancelFunc) {
	r.t.Helper()
	if run == nil {
		cancel()
		r.t.Fatal("Start returned no run")
	}
	r.run, r.cancel = run, cancel
	r.t.Cleanup(func() {
		if !r.waited {
			r.closeAll()
			cancel()
			if _, ok := r.wait(); !ok {
				r.t.Error("the run did not stop")
			}
		}
	})
}

func (r *rig) track(c io.Closer) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closers = append(r.closers, c)
}

func (r *rig) closeAll() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.closers {
		c.Close()
	}
	r.closers = nil
}

// ended is how a run ended.
type ended struct {
	code int
	err  error
}

// wait waits for the run to end, at most failsafe.
func (r *rig) wait() (ended, bool) {
	r.waited = true
	done := make(chan ended, 1)
	go func() {
		code, err := r.run.Wait()
		done <- ended{code, err}
	}()
	select {
	case e := <-done:
		return e, true
	case <-time.After(failsafe):
		return ended{}, false
	}
}

// stop closes the client's connections, stops the run, checks what it left at rest and reads its trace. Writing out
// a long queue takes a while, under the race detector above all, so the run's end is waited for with no bound of
// its own: a run that never ends is the test binary's timeout, with every goroutine's stack.
func (r *rig) stop() (*trace.Trace, ended) {
	r.t.Helper()
	r.closeAll()
	r.cancel()
	r.waited = true
	code, err := r.run.Wait()
	atRest(r.t, r.out)
	return readTrace(r.t, r.out), ended{code, err}
}

// finish is stop for a run that must end clean.
func (r *rig) finish() *trace.Trace {
	r.t.Helper()
	tr, e := r.stop()
	if e.code != 0 || e.err != nil {
		r.t.Fatalf("the run ended %d (%v), want 0", e.code, e.err)
	}
	return tr
}

// atRest checks the local record rule: the output private to its owner, with the marker.
func atRest(t *testing.T, dir string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		want := fs.FileMode(0o600)
		if d.IsDir() {
			want = 0o700
		}
		if info.Mode().Perm() != want || !d.IsDir() && !info.Mode().IsRegular() {
			t.Errorf("%s is %v, want %v", p, info.Mode(), want)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := marker.Present(os.DirFS(dir)); err != nil || !ok {
		t.Errorf("the output's marker: present %v (%v), want present", ok, err)
	}
}

func readTrace(t *testing.T, dir string) *trace.Trace {
	t.Helper()
	f, err := os.Open(filepath.Join(dir, trace.File))
	testkit.Must(t, err)
	defer f.Close()
	tr, err := trace.Read(f, trace.DefaultLimits)
	if err != nil {
		t.Fatalf("reading the trace: %v", err)
	}
	return tr
}

func fingerprint(der []byte) string {
	s := sha256.Sum256(der)
	return hex.EncodeToString(s[:])
}

func sum(b []byte) string { return fingerprint(b) }

// clientTLS trusts the run's own certificate, by its fingerprint, and nothing else.
func (r *rig) clientTLS() *tls.Config {
	want := r.run.Fingerprint()
	return &tls.Config{InsecureSkipVerify: true, VerifyConnection: func(cs tls.ConnectionState) error {
		if len(cs.PeerCertificates) == 0 || fingerprint(cs.PeerCertificates[0].Raw) != want || want == "" {
			return errors.New("not the run's certificate")
		}
		return nil
	}}
}

// dial opens a client connection to the run.
func (r *rig) dial() *tls.Conn {
	r.t.Helper()
	c, err := tls.DialWithDialer(&net.Dialer{Timeout: failsafe}, "tcp", r.run.Addr(), r.clientTLS())
	if err != nil {
		r.t.Fatalf("dialling the run: %v", err)
	}
	r.track(c)
	return c
}

// exchange sends raw on a connection of its own and reads until the connection ends.
func (r *rig) exchange(raw string) ([]byte, error) {
	r.t.Helper()
	return talk(r.t, r.dial(), raw)
}

// direct sends raw to the stub itself.
func direct(t *testing.T, b *bmc, raw string) []byte {
	t.Helper()
	c, err := tls.DialWithDialer(&net.Dialer{Timeout: failsafe}, "tcp", b.Addr(), &tls.Config{InsecureSkipVerify: true})
	testkit.Must(t, err)
	defer c.Close()
	got, err := talk(t, c, raw)
	if err != nil {
		t.Fatalf("direct: %v", err)
	}
	return got
}

// talk writes raw and reads until the far end closes: a clean end returns nil, a reset its error.
func talk(t *testing.T, c net.Conn, raw string) ([]byte, error) {
	t.Helper()
	got, err := converse(c, raw)
	if errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("no end to the answer after %v; read %d bytes", failsafe, len(got))
	}
	return got, err
}

// converse is talk for a goroutine other than the test's.
func converse(c net.Conn, raw string) ([]byte, error) {
	if err := c.SetDeadline(time.Now().Add(failsafe)); err != nil {
		return nil, err
	}
	if _, err := io.WriteString(c, raw); err != nil {
		return nil, err
	}
	var got bytes.Buffer
	_, err := io.Copy(&got, c)
	if errors.Is(err, io.ErrUnexpectedEOF) {
		err = nil
	}
	return got.Bytes(), err
}

func isReset(err error) bool {
	return errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE)
}

// get is a GET of target on a connection the client closes after it.
func get(target, host string, extra ...string) string {
	return request("GET", target, host, "", extra...)
}

func request(method, target, host, body string, extra ...string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s HTTP/1.1\r\nHost: %s\r\n", method, target, host)
	for _, h := range extra {
		b.WriteString(h + "\r\n")
	}
	if body != "" {
		fmt.Fprintf(&b, "Content-Length: %d\r\n", len(body))
	}
	b.WriteString("Connection: close\r\n\r\n" + body)
	return b.String()
}

// withoutHost is a request's header lines but Host, which the proxy sets to the upstream's.
func withoutHost(headers []wire.Header) []string {
	var out []string
	for _, h := range headers {
		if !strings.EqualFold(h.Name, "Host") {
			out = append(out, h.Raw)
		}
	}
	return out
}

// sameArrivals checks the stub behind the proxy got what the stub the client reached directly got, with
// Host the upstream's authority.
func (p *pair) sameArrivals() {
	t := p.t
	t.Helper()
	direct, proxied := p.direct.Log(), p.bmc.Log()
	for i, e := range proxied {
		var hosts []string
		for _, h := range e.Headers {
			if strings.EqualFold(h.Name, "Host") {
				hosts = append(hosts, h.Value)
			}
		}
		if len(hosts) != 1 || hosts[0] != p.bmc.Addr() {
			t.Errorf("request %d reached the stub with Host %q, want %s alone", i+1, hosts, p.bmc.Addr())
		}
	}
	if len(direct) != len(proxied) {
		t.Fatalf("the stub behind the proxy logged %d requests, the direct one %d", len(proxied), len(direct))
	}
	for i := range direct {
		d, p := direct[i], proxied[i]
		if d.Method != p.Method || d.Target != p.Target || d.BodyLen != p.BodyLen || d.BodySHA256 != p.BodySHA256 ||
			!slices.Equal(withoutHost(d.Headers), withoutHost(p.Headers)) {
			t.Errorf("request %d reached the stub as %s %s %q (%d bytes), want %s %s %q (%d bytes)", i+1, p.Method, p.Target,
				withoutHost(p.Headers), p.BodyLen, d.Method, d.Target, withoutHost(d.Headers), d.BodyLen)
		}
	}
}

// pair is a stub the client reaches directly and an identical one it reaches through the proxy.
type pair struct {
	*rig
	direct *bmc
}

func newPair(t *testing.T, sc func() *stubbmc.Script, edit func(*record.Proxy)) *pair {
	t.Helper()
	r := newRig(t, sc(), edit)
	return &pair{rig: r, direct: serveStub(t, sc(), r.clk)}
}

// both sends a request to each stub, its Host the authority the client reaches, and returns both answers.
func (p *pair) both(raw func(host string) string) (straight, proxied []byte) {
	p.t.Helper()
	d := direct(p.t, p.direct, raw(p.direct.Addr()))
	got, err := p.exchange(raw(p.run.Addr()))
	if err != nil {
		p.t.Fatalf("through the proxy: %v after %d bytes", err, len(got))
	}
	return d, got
}

var odataID = regexp.MustCompile(`"@odata\.id"\s*:\s*"(/redfish/v1[^"#]*)"`)

// links are the resource paths a body names.
func links(body []byte) []string {
	var out []string
	for _, m := range odataID.FindAllSubmatch(body, -1) {
		out = append(out, string(m[1]))
	}
	return out
}

// lineFor is the trace's one line for method and raw path.
func lineFor(t *testing.T, tr *trace.Trace, method, rawPath string) trace.Line {
	t.Helper()
	var found []trace.Line
	for _, l := range tr.Lines {
		if string(l.Method) == method && string(l.RawPath) == rawPath {
			found = append(found, l)
		}
	}
	if len(found) != 1 {
		t.Fatalf("the trace holds %d lines for %s %s, want 1", len(found), method, rawPath)
	}
	return found[0]
}

// sidecar is what the output holds for b.
func sidecar(t *testing.T, dir string, b *trace.Body) []byte {
	t.Helper()
	if b == nil || b.File == "" {
		t.Fatal("no sidecar recorded")
	}
	got, err := os.ReadFile(filepath.Join(dir, b.File))
	testkit.Must(t, err)
	return got
}

// nowhere checks no file of the output holds any of needles.
func nowhere(t *testing.T, dir string, needles ...string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, n := range needles {
			if bytes.Contains(data, []byte(n)) {
				t.Errorf("%s holds %q", p, n)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func fields(headers []wire.Header) []trace.Field {
	out := make([]trace.Field, len(headers))
	for i, h := range headers {
		out[i] = trace.Field{Name: trace.Text(h.Name), Value: trace.Text(h.Value)}
	}
	return out
}

// sentFields are the header lines of a raw request, as a trace records them.
func sentFields(raw string) []trace.Field {
	head, _, _ := strings.Cut(raw, "\r\n\r\n")
	lines := strings.Split(head, "\r\n")[1:]
	out := make([]trace.Field, len(lines))
	for i, l := range lines {
		name, value, _ := strings.Cut(l, ":")
		out[i] = trace.Field{Name: trace.Text(name), Value: trace.Text(strings.Trim(value, " \t"))}
	}
	return out
}

// wireClient keeps one connection to the run alive across requests.
func (r *rig) wireClient() *wire.Client {
	c := &wire.Client{Addr: r.run.Addr(), Dial: (&net.Dialer{Timeout: failsafe}).DialContext, TLS: r.clientTLS(),
		Clock: clock.Real(), Timeout: failsafe, MaxBody: 1 << 30}
	r.track(c)
	return c
}

func (r *rig) do(c *wire.Client, method, target string) (*wire.Response, []byte) {
	r.t.Helper()
	var body []byte
	resp, _, err := c.Do(context.Background(), &wire.Request{Method: method, Target: target, Proto: "HTTP/1.1",
		Headers: []wire.Header{{Name: "Host", Value: r.run.Addr()}}}, func(_ *wire.Response, b io.Reader) error {
		var err error
		body, err = io.ReadAll(b)
		return err
	})
	if err != nil {
		r.t.Fatalf("%s %s: %v", method, target, err)
	}
	return resp, body
}

// bytesSeen collects what a stream delivers, for a test to wait on by what has arrived.
type bytesSeen struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	ended   bool
	changed chan struct{}
}

func newBytesSeen() *bytesSeen { return &bytesSeen{changed: make(chan struct{})} }

func (s *bytesSeen) read(c io.Reader) {
	b := make([]byte, 4096)
	for {
		n, err := c.Read(b)
		s.mu.Lock()
		s.buf.Write(b[:n])
		s.ended = err != nil
		close(s.changed)
		s.changed = make(chan struct{})
		s.mu.Unlock()
		if err != nil {
			return
		}
	}
}

// until waits for at least n bytes.
func (s *bytesSeen) until(t *testing.T, n int) {
	t.Helper()
	deadline := time.After(failsafe)
	for {
		s.mu.Lock()
		got, changed, ended := s.buf.Len(), s.changed, s.ended
		s.mu.Unlock()
		switch {
		case got >= n:
			return
		case ended:
			t.Fatalf("the stream ended after %d bytes, want %d", got, n)
		}
		select {
		case <-changed:
		case <-deadline:
			t.Fatalf("the stream holds %d bytes after %v, want %d", got, failsafe, n)
		}
	}
}

func (s *bytesSeen) bytes() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return bytes.Clone(s.buf.Bytes())
}

// frameOne reads one answer to a request of method off br and returns its bytes as sent. It knows only the
// framings the stub's tree and answers use: Content-Length, none for HEAD, 1xx, 204 and 304.
func frameOne(t *testing.T, br *bufio.Reader, method string) []byte {
	t.Helper()
	var raw bytes.Buffer
	length, status := 0, 0
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("reading a head: %v after %q", err, raw.String())
		}
		raw.WriteString(line)
		if status == 0 {
			if _, err := fmt.Sscanf(line, "HTTP/1.1 %d", &status); err != nil {
				t.Fatalf("status line %q", line)
			}
			continue
		}
		if line == "\r\n" {
			break
		}
		name, value, ok := strings.Cut(strings.TrimSuffix(line, "\r\n"), ":")
		if ok && strings.EqualFold(name, "Content-Length") {
			if length, err = strconv.Atoi(strings.TrimSpace(value)); err != nil {
				t.Fatalf("Content-Length %q", value)
			}
		}
	}
	if method == "HEAD" || status < 200 || status == 204 || status == 304 {
		return raw.Bytes()
	}
	body := make([]byte, length)
	if _, err := io.ReadFull(br, body); err != nil {
		t.Fatalf("reading a body of %d: %v", length, err)
	}
	raw.Write(body)
	return raw.Bytes()
}

// pump runs f, stepping the clock by each wait the stub arms until f returns: for answers the stub trickles.
func (r *rig) pump(f func()) {
	r.t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f()
	}()
	for {
		select {
		case <-done:
			return
		case d := <-r.bmc.holds:
			r.clk.Advance(d)
		case <-time.After(failsafe):
			r.t.Fatal("neither an end nor a wait of the stub")
		}
	}
}

// send writes raw to c.
func send(t *testing.T, c io.Writer, raw string) {
	t.Helper()
	if _, err := io.WriteString(c, raw); err != nil {
		t.Fatal(err)
	}
}

// bounded sets c's deadline failsafe from now.
func bounded(t *testing.T, c net.Conn) {
	t.Helper()
	testkit.Must(t, c.SetDeadline(time.Now().Add(failsafe)))
}

// connClosed waits for the stub's connection id to close.
func (b *bmc) connClosed(t *testing.T, id int) {
	t.Helper()
	b.waitEvents(t, "the upstream connection to close", func(ev []stubbmc.ConnEvent) bool {
		return slices.ContainsFunc(ev, func(e stubbmc.ConnEvent) bool { return e.ConnID == id && e.Kind == stubbmc.EventClose })
	})
}

// wantStatus checks the one line for method and path was recorded with status.
func wantStatus(t *testing.T, tr *trace.Trace, method, path string, status trace.Status) {
	t.Helper()
	if l := lineFor(t, tr, method, path); l.Status != status {
		t.Errorf("%s %s recorded %+v, want %+v", method, path, l.Status, status)
	}
}

// wantExit checks the run ended with code.
func wantExit(t *testing.T, e ended, code int) {
	t.Helper()
	if e.code != code {
		t.Errorf("the run ended %d (%v), want %d", e.code, e.err, code)
	}
}

// issued is a P-256 certificate made from tmpl, signed by parent's key or, with no parent, its own.
func issued(t *testing.T, tmpl, parent *x509.Certificate, parentKey *ecdsa.PrivateKey) (*x509.Certificate, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	testkit.Must(t, err)
	if parent == nil {
		parent, parentKey = tmpl, key
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, &key.PublicKey, parentKey)
	testkit.Must(t, err)
	cert, err := x509.ParseCertificate(der)
	testkit.Must(t, err)
	return cert, key
}

// selfSigned is a certificate for loopback valid around epoch, and its key.
func selfSigned(t *testing.T) tls.Certificate {
	t.Helper()
	cert, key := issued(t, &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "hostile"},
		NotBefore: epoch.Add(-time.Hour), NotAfter: epoch.Add(time.Hour), IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}},
		nil, nil)
	return tls.Certificate{Certificate: [][]byte{cert.Raw}, PrivateKey: key}
}

// authority is a CA and the leaf it signs, both valid from an hour before a time to a day after it.
type authority struct {
	ca   *x509.Certificate
	pool *x509.CertPool
	leaf tls.Certificate
}

// newAuthority is an authority around epoch whose leaf names bmc.test.
func newAuthority(t *testing.T) authority {
	t.Helper()
	return newAuthorityAt(t, epoch, &x509.Certificate{DNSNames: []string{"bmc.test"}})
}

// newAuthorityAt is an authority around at whose leaf names what names does.
func newAuthorityAt(t *testing.T, at time.Time, names *x509.Certificate) authority {
	t.Helper()
	from, to := at.Add(-time.Hour), at.Add(24*time.Hour)
	ca, caKey := issued(t, &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"},
		NotBefore: from, NotAfter: to, IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}, nil, nil)
	leaf, key := issued(t, &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "bmc"},
		DNSNames: names.DNSNames, IPAddresses: names.IPAddresses, NotBefore: from, NotAfter: to,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}, ca, caKey)
	pool := x509.NewCertPool()
	pool.AddCert(ca)
	return authority{ca: ca, pool: pool, leaf: tls.Certificate{Certificate: [][]byte{leaf.Raw}, PrivateKey: key}}
}

// sent opens a client connection to the run and writes raw on it.
func (r *rig) sent(raw string) *tls.Conn {
	r.t.Helper()
	c := r.dial()
	send(r.t, c, raw)
	return c
}

// runEnded waits for a run already told to stop to end, and reads its trace.
func (r *rig) runEnded() (*trace.Trace, ended) {
	r.t.Helper()
	e, ok := r.wait()
	if !ok {
		r.t.Fatal("the run did not end")
	}
	return readTrace(r.t, r.out), e
}

// reading collects what c delivers from now on.
func reading(c io.Reader) *bytesSeen {
	s := newBytesSeen()
	go s.read(c)
	return s
}

// exit stops the run as stop does and returns how it ended.
func (r *rig) exit() ended {
	r.t.Helper()
	_, e := r.stop()
	return e
}

// verdict fails the test, which goes on, when a check of the stub's log returns an error.
func verdict(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Error(err)
	}
}

// closedAddr is a loopback address nothing listens on. Its port stays bound, never listening, until the test ends:
// freed, it could go to the next listener, the run's own among them, and the run would proxy to itself. A port-0
// listen never takes a bound port, whatever its SO_REUSEADDR; the option lets this bind, like net.Listen's, reuse a
// port a closed connection holds in TIME_WAIT.
func closedAddr(t *testing.T) string {
	t.Helper()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	testkit.Must(t, err)
	syscall.CloseOnExec(fd)
	t.Cleanup(func() { syscall.Close(fd) })
	testkit.Must(t, syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1))
	host, _, err := net.SplitHostPort(testkit.Loopback())
	testkit.Must(t, err)
	ip := netip.MustParseAddr(host)
	testkit.Must(t, syscall.Bind(fd, &syscall.SockaddrInet4{Addr: ip.As4()}))
	sa, err := syscall.Getsockname(fd)
	testkit.Must(t, err)
	in, ok := sa.(*syscall.SockaddrInet4)
	if !ok {
		t.Fatalf("bound to %T, want an IPv4 address", sa)
	}
	return net.JoinHostPort(host, strconv.Itoa(in.Port))
}
