// SPDX-License-Identifier: BSD-3-Clause

package fixtures

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"io"
	"math/big"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/testing/stubbmc"
)

const (
	longWait = 10 * time.Second
	bmcName  = "bmc.example" // the BMC's name when the plant gives none, and the CN of its certificate
)

// idling is a driven clock whose waits pass at once: a timer made to wait moves the clock to its due time and is
// already fired. Timers that guard an exchange are left to the driven clock, which never fires them. A wait of
// longWait or more marks the BMC's values as moved on.
type idling struct {
	*clock.Driven
	long atomic.Bool
}

func (c *idling) NewTimer(d time.Duration) clock.Timer {
	if d >= longWait {
		c.long.Store(true)
	}
	c.Advance(max(d, 0))
	return c.Driven.NewTimer(0)
}

// bmcCert is the certificate the BMC presents: fixed, so that a build is the same every time.
var bmcCert = sync.OnceValues(func() (*tls.Certificate, error) {
	key := ed25519.NewKeyFromSeed([]byte("tyto-fixtures-bmc-certificate-32"))
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: bmcName},
		NotBefore:    time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		NotAfter:     time.Date(2036, 1, 1, 0, 0, 0, 0, time.UTC),
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
	if err != nil {
		return nil, err
	}
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, nil
})

// bmc is the answers of the BMC a build stands in for: what each request gets, from the resources it holds and the
// clock it keeps. It knows nothing of what the tools send or in what order.
type bmc struct {
	b     *builder
	clk   *clock.Driven
	moved func() bool // the BMC's values have moved on
	byKey map[string]record
	// exchanges are the requests the BMC answers as planted, which only the trace's client sends.
	exchanges []Exchange
	account   string
	session   string
	token     string

	srv   *stubbmc.Server
	mu    sync.Mutex
	conns int
}

func newBMC(b *builder, session, account string, clk *clock.Driven, moved func() bool) *bmc {
	m := &bmc{b: b, clk: clk, moved: moved, byKey: map[string]record{}, session: session, account: account,
		token: b.hex(sessionsPath, "X-Auth-Token", 32)}
	for _, r := range append(slices.Clone(b.resources), b.failures...) {
		m.byKey[redfish.ParseRef(r.path).Key] = r
	}
	return m
}

// start serves the BMC on a loopback port, on the clock.
func (m *bmc) start() (*stubbmc.Server, error) {
	cert, err := bmcCert()
	if err != nil {
		return nil, err
	}
	srv := stubbmc.New(&stubbmc.Script{
		Rules: []stubbmc.Rule{{Func: m.serve}},
		TLS:   &stubbmc.TLS{Cert: cert},
	}, m.clk)
	if err := srv.Start(); err != nil {
		return nil, err
	}
	m.srv = srv
	return srv, nil
}

// dial opens a connection to the BMC, which takes the time of a connect and then, as its answers come, the time
// they take, seeded by the connection and the answer: the clock moves as bytes arrive, so a client that stamps the
// clock when it has written reads the same times every run.
func (m *bmc) dial(ctx context.Context, network, _ string) (net.Conn, error) {
	m.mu.Lock()
	m.conns++
	id := m.conns
	m.mu.Unlock()
	m.clk.Advance(time.Duration(1+m.b.draw(strconv.Itoa(id), "connect")%20) * time.Millisecond)
	conn, err := (&net.Dialer{}).DialContext(ctx, network, m.srv.Addr())
	if err != nil {
		return nil, err
	}
	return &slow{Conn: conn, m: m, id: id}, nil
}

// slow is a connection whose first read after a write waits, on the clock, for the BMC's answer.
type slow struct {
	net.Conn
	m     *bmc
	id    int
	n     atomic.Int64
	wrote atomic.Bool
}

func (c *slow) Write(p []byte) (int, error) {
	c.wrote.Store(true)
	return c.Conn.Write(p)
}

func (c *slow) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 && c.wrote.Swap(false) {
		field := strconv.Itoa(c.id) + "." + strconv.FormatInt(c.n.Add(1), 10)
		c.m.clk.Advance(time.Duration(10+c.m.b.draw(field, "ttfb")%90) * time.Millisecond)
	}
	return n, err
}

// serve answers a request at the clock's time.
func (m *bmc) serve(e stubbmc.Entry) stubbmc.Respond {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.answer(e, m.clk.Now())
	return stubbmc.Respond{Status: r.status, Reason: http.StatusText(r.status), Headers: wireOf(r.headers), Body: r.body}
}

// answer is the BMC's answer to e: a planted exchange as planted, the session service, and a GET by the resources it
// holds, the credentials the request carries and the query it names.
func (m *bmc) answer(e stubbmc.Entry, now time.Time) record {
	b := m.b
	path, query, _ := strings.Cut(e.Target, "?")
	key := redfish.ParseRef(path).Key
	for _, x := range m.exchanges {
		if x.Method == e.Method && x.Target == e.Target && sentWith(e.Headers, x.Headers) {
			return sentAnswer(x)
		}
	}
	switch {
	case e.Method == http.MethodPost && key == sessionsPath:
		return m.login(now)
	case e.Method == http.MethodDelete && strings.HasPrefix(key, sessionsPath+"/"):
		return record{path: path, status: http.StatusNoContent, headers: [][2]string{{"Date", now.Format(http.TimeFormat)}}}
	case e.Method != http.MethodGet:
		return record{path: path, status: http.StatusMethodNotAllowed,
			headers: [][2]string{{"Allow", "GET"}, {"Content-Length", "0"}}}
	}
	if _, held := m.byKey[key]; !held && key == sessionsPath+"/"+m.session && m.authorised(e.Headers) {
		return m.session200(now)
	}
	open := key == serviceRoot || key == metadata || path == "/redfish"
	if !open && !m.authorised(e.Headers) {
		return m.refused(path, now)
	}
	r, ok := m.byKey[key]
	// A query the BMC does not act on is ignored; any other names a page, which it has or has not.
	if _, paged := m.byKey[redfish.ParseRef(e.Target).Key]; !ok || query != "" && !paged && !ignored(query) {
		return m.missing(path, now)
	}
	if b.tree != nil {
		if reply, ok := b.treeReply(e, query, r, now); ok {
			return reply
		}
		r.headers = b.tree.Dated(r.path, r.headers, now, draws{b})
	}
	if m.moved() && r.status == http.StatusOK {
		r.body = b.changed(r.body)
		r.headers = lengthened(r.headers, len(r.body))
	}
	switch {
	case b.tree != nil:
	case m.moved():
		r.headers = b.redated(r.headers, r.path, "later.Date")
	case query != "":
		r.headers = b.redated(r.headers, r.path, "query.Date")
	}
	return r
}

// ignored says whether a query is one a BMC may leave unanswered, the probes' own.
func ignored(query string) bool {
	return query == "only" || strings.HasPrefix(query, "$select=") || strings.HasPrefix(query, "$top=") ||
		strings.HasPrefix(query, "$expand=")
}

// authorised says whether the request carries the session's token.
func (m *bmc) authorised(headers []wire.Header) bool {
	v, ok := headerOf(headers, "X-Auth-Token")
	return ok && v == m.token
}

// sessionDoc is the session the BMC holds for the client, as it answers a create and a read of it.
func (m *bmc) sessionDoc() []byte {
	return []byte(object("@odata.id", jsonText(sessionsPath+"/"+m.session), "@odata.type", `"#Session.v1_9_0.Session"`,
		"Id", jsonText(m.session), "Name", `"User Session"`, "UserName", jsonText(m.account)))
}

// login is the answer to a session create: the session of the plant, or the one the BMC issues.
func (m *bmc) login(now time.Time) record {
	doc := m.sessionDoc()
	return record{path: sessionsPath, status: http.StatusCreated, body: doc, headers: [][2]string{
		{"Date", now.Format(http.TimeFormat)}, {"Content-Type", "application/json;charset=utf-8"},
		{"Content-Length", strconv.Itoa(len(doc))}, {"Location", sessionsPath + "/" + m.session},
		{"X-Auth-Token", m.token}, {"OData-Version", "4.0"}}}
}

// session200 is the answer to a read of the client's own session.
func (m *bmc) session200(now time.Time) record {
	doc := m.sessionDoc()
	return record{path: sessionsPath + "/" + m.session, status: http.StatusOK, body: doc, headers: [][2]string{
		{"Date", now.Format(http.TimeFormat)}, {"Content-Type", "application/json;charset=utf-8"},
		{"Content-Length", strconv.Itoa(len(doc))}, {"OData-Version", "4.0"}}}
}

// refused is the answer to a request with no good credentials.
func (m *bmc) refused(path string, now time.Time) record {
	b := m.b
	if b.tree != nil {
		if r, ok := b.treeRefused(path, now); ok {
			return r
		}
	}
	return record{path: path, status: http.StatusUnauthorized, body: []byte{}, headers: [][2]string{
		{"WWW-Authenticate", `Basic realm="stubbmc"`}, {"Content-Length", "0"}}}
}

// missing is the answer for a resource the BMC does not have.
func (m *bmc) missing(path string, now time.Time) record {
	b := m.b
	if b.tree != nil {
		if r, ok := b.tree.Missing(path, now); ok {
			return recordOf(path, r)
		}
	}
	return b.failing(path, http.StatusNotFound, "", nil)
}

// sentWith says whether the headers of a request, apart from the Host and the length the client adds, are the
// planted exchange's, which tells it from the client's own request to the same target.
func sentWith(got []wire.Header, want [][2]string) bool {
	var have [][2]string
	for _, h := range got {
		if !strings.EqualFold(h.Name, "Host") && !strings.EqualFold(h.Name, "Content-Length") {
			have = append(have, [2]string{h.Name, h.Value})
		}
	}
	return slices.Equal(have, want)
}

// sentAnswer is the answer a planted exchange has, as planted.
func sentAnswer(x Exchange) record {
	r := record{path: x.Target, status: x.Status, headers: slices.Clone(x.RespHeaders), body: []byte(x.RespBody)}
	if x.RespBody != "" {
		r.headers = append(r.headers, [2]string{"Content-Length", strconv.Itoa(len(x.RespBody))})
	}
	return r
}

// redated is headers with their first Date drawn again from field, when they have one.
func (b *builder) redated(headers [][2]string, p, field string) [][2]string {
	out := slices.Clone(headers)
	for i, h := range out {
		if strings.EqualFold(h[0], "Date") {
			out[i][1] = b.now.Add(-time.Duration(b.draw(p, field)%3600) * time.Second).Format(http.TimeFormat)
			break
		}
	}
	return out
}

// lengthened is headers with each Content-Length n.
func lengthened(headers [][2]string, n int) [][2]string {
	out := slices.Clone(headers)
	for i, h := range out {
		if strings.EqualFold(h[0], "Content-Length") {
			out[i][1] = strconv.Itoa(n)
		}
	}
	return out
}

// first is the value of the first field named name in headers, matched without case, and whether there is one.
func first(headers [][2]string, name string) (string, bool) {
	i := slices.IndexFunc(headers, func(h [2]string) bool { return strings.EqualFold(h[0], name) })
	if i < 0 {
		return "", false
	}
	return headers[i][1], true
}

// changed is body with / appended to the link a member named for a planted value holds under /Oem/Planted, when it
// has one: the value the BMC moves on to.
func (b *builder) changed(body []byte) []byte {
	for _, s := range decodedStrings(body) {
		rest, ok := strings.CutPrefix(s.pointer, "/Oem/Planted/")
		name, ok2 := strings.CutSuffix(rest, "/@odata.id")
		if ok && ok2 && !s.key && slices.Contains(b.planted, redfish.Unescape(name)) {
			return slices.Concat(body[:s.end-1], []byte("/"), body[s.end-1:])
		}
	}
	return body
}

// resolver is a resolver that gives every name the BMC's address, in the time of a lookup.
func (m *bmc) resolver() *net.Resolver {
	return &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
		client, server := net.Pipe()
		go m.lookup(server)
		return client, nil
	}}
}

// lookup answers the one query on c, in DNS's stream framing: an address for an A query, none for any other.
func (m *bmc) lookup(c net.Conn) {
	defer c.Close()
	var n [2]byte
	if _, err := io.ReadFull(c, n[:]); err != nil {
		return
	}
	q := make([]byte, binary.BigEndian.Uint16(n[:]))
	if _, err := io.ReadFull(c, q); err != nil || len(q) < 12 {
		return
	}
	end := 12 // the question's name, its zero byte, then its type and class
	for end < len(q) && q[end] != 0 {
		end += int(q[end]) + 1
	}
	if end += 5; end > len(q) {
		return
	}
	m.clk.Advance(time.Duration(1+m.b.draw(string(q[12:end-4]), "dns")%20) * time.Millisecond)
	a := slices.Clone(q[:end])
	a[2], a[3], a[6], a[7], a[10], a[11] = a[2]|0x80, 0x80, 0, 0, 0, 0
	if binary.BigEndian.Uint16(q[end-4:end-2]) == 1 {
		a[7] = 1
		a = append(a, 0xc0, 0x0c, 0, 1, 0, 1, 0, 0, 0, 0, 0, 4, 192, 0, 2, 1)
	}
	_, _ = c.Write(binary.BigEndian.AppendUint16(nil, uint16(len(a)))) //nolint:gosec // an answer of a few dozen bytes
	_, _ = c.Write(a)
}
