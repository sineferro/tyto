// SPDX-License-Identifier: BSD-3-Clause

package nodetest

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/platform/answerer"
	"github.com/sineferro/tyto/testing/testkit"
)

// WireClient is a client of the Redfish listener at addr that keeps each answer's head as it came.
func WireClient(t *testing.T, addr string) *wire.Client {
	c := &wire.Client{Addr: addr, Dial: (&net.Dialer{}).DialContext, TLS: &tls.Config{InsecureSkipVerify: true},
		Clock: clock.Real(), Timeout: time.Minute, MaxBody: 64 << 20}
	t.Cleanup(func() { c.Close() })
	return c
}

// Head is a header list as name and value, Date and Content-Length left out.
func Head(hs []wire.Header) []string {
	var out []string
	for _, h := range hs {
		if !strings.EqualFold(h.Name, "Date") {
			out = append(out, h.Name+": "+h.Value)
		}
	}
	return out
}

// Value is the one value of header name, and how many it has.
func Value(hs []wire.Header, name string) (string, int) {
	v, n := "", 0
	for _, h := range hs {
		if strings.EqualFold(h.Name, name) {
			v, n = h.Value, n+1
		}
	}
	return v, n
}

// Date is the answer's one Date, which must be in RFC 7231 form.
func Date(t *testing.T, resp *wire.Response) time.Time {
	t.Helper()
	v, n := Value(resp.Headers, "Date")
	d, err := time.Parse(http.TimeFormat, v)
	if n != 1 || err != nil || d.Format(http.TimeFormat) != v {
		t.Fatalf("Date %q (%d of them), want one in RFC 7231 form", v, n)
	}
	return d
}

// CrawlAt is crawl of the Redfish listener at addr, reading as a.
func CrawlAt(t *testing.T, addr string, a controller.Account) (*capdir.Dir, []capdir.Request) {
	t.Helper()
	d := CrawlRun(t, addr, capture.Auth{Basic: true, User: a.UserName, Password: a.Password}, false)
	var reqs []capdir.Request
	for _, q := range d.Requests {
		if slices.Contains([]capdir.Phase{"crawl", "session", "host"}, q.Phase) && q.Method == "GET" && q.Status != 0 {
			reqs = append(reqs, q)
		}
	}
	return d, reqs
}

// CrawlRun captures the Redfish listener at addr as tyto capture does, sending its probes once the crawl is done when
// probes is set, and returns the capture.
func CrawlRun(t *testing.T, addr string, auth capture.Auth, probes bool) *capdir.Dir {
	t.Helper()
	out, err := atrest.Open("", filepath.Join(t.TempDir(), "recrawl"), "replay", Epoch)
	testkit.Must(t, err)
	run := &capture.Run{
		Target: &url.URL{Scheme: "https", Host: addr}, Auth: auth, Probes: probes, Insecure: true,
		Limits: capture.Limits{Timeout: time.Minute, ErrorRun: 1 << 20, MaxRequests: 1 << 16, MaxRuntime: time.Hour,
			ReloginWindow: time.Minute, MaxBody: 64 << 20, LogPages: 4, LogEntries: 1 << 10, MaxMembers: 1 << 12,
			MaxLinks: 1 << 20, MaxLinkBytes: 256 << 20, HealthFails: 3, MaxUnhealthy: time.Hour, ProbeTimeout: time.Minute},
		Clock: clock.Real(), Out: out, Dial: (&net.Dialer{}).DialContext, Platform: "replay", Role: "bmc",
		Resolver: &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
			return nil, errors.New("no name server in tests")
		}},
	}
	sum, err := run.Do(context.Background())
	if err != nil || sum.Exit != 0 || sum.Stop != "complete" {
		t.Fatalf("the crawl ended exit %d, stop %q: %v; want a complete crawl", sum.Exit, sum.Stop, err)
	}
	d, err := capdir.OpenCapture(out.Path, 1<<30)
	testkit.Must(t, err)
	t.Cleanup(func() { d.Close() })
	return d
}

// AdminGet reads path from the node's operator listener, over TCP or its unix socket, with token as its bearer, and
// returns the status and the body, whatever the status.
func AdminGet(t testing.TB, n Admin, path, token string) (int, []byte) {
	t.Helper()
	a := n.AdminAddr()
	host := a.String()
	if tcp, ok := a.(*net.TCPAddr); ok && tcp.IP.IsUnspecified() {
		host = net.JoinHostPort("127.0.0.1", strconv.Itoa(tcp.Port))
	}
	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		if _, ok := a.(*net.UnixAddr); ok {
			return d.DialContext(ctx, "unix", a.String())
		}
		return d.DialContext(ctx, "tcp", host)
	}}}
	t.Cleanup(client.CloseIdleConnections)
	req, err := http.NewRequest("GET", "http://admin"+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, b
}

// StatusBlock reads status and returns its run-validity block, each row raw.
func StatusBlock(t testing.TB, n Admin) map[string]json.RawMessage {
	t.Helper()
	code, b := AdminGet(t, n, "/admin/v1/status", AdminSecret)
	var got struct {
		Block map[string]json.RawMessage `json:"runValidity"`
	}
	if err := json.Unmarshal(b, &got); code != 200 || err != nil || got.Block == nil {
		t.Fatalf("status = %d %q (%v), want 200 and a body holding a runValidity block", code, b, err)
	}
	return got.Block
}

// AdminRead is the body the operator listener answers a GET of path with, which must be 200, as the admin token reads it.
func AdminRead(t testing.TB, n Admin, path string) string {
	t.Helper()
	code, b := AdminGet(t, n, path, AdminSecret)
	if code != 200 {
		t.Fatalf("GET %s = %d, want 200", path, code)
	}
	return string(b)
}

// FromWire is hs as the answerer's headers.
func FromWire(hs []wire.Header) []answerer.Header {
	out := make([]answerer.Header, len(hs))
	for i, h := range hs {
		out[i] = answerer.Header{Name: h.Name, Value: h.Value}
	}
	return out
}

// RedfishDo sends method on path, with body and the headers h given as name and value pairs, to the node's Redfish
// listener, and returns the answer whole; it follows no redirect.
func RedfishDo(t *testing.T, n Served, method, path, body string, h ...string) Reply {
	t.Helper()
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	req, err := http.NewRequest(method, "https://"+n.RedfishAddr().String()+path, strings.NewReader(body))
	testkit.Must(t, err)
	for i := 0; i+1 < len(h); i += 2 {
		req.Header.Add(h[i], h[i+1])
	}
	resp, err := client.Do(req)
	testkit.Must(t, err)
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	testkit.Must(t, err)
	return Reply{resp.StatusCode, resp.Header, string(b)}
}

// BasicOf is the Authorization value of Basic credentials for a.
func BasicOf(a controller.Account) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(a.UserName+":"+a.Password))
}

// Login creates a session on n and returns its token and Location, failing the test unless it was created.
func Login(t *testing.T, n Served) (token, location string) {
	t.Helper()
	r := RedfishDo(t, n, "POST", SessionsAt, LoginJSON(NodeAdmin), "Content-Type", "application/json")
	token, location = r.Header.Get("X-Auth-Token"), r.Header.Get("Location")
	if r.Status != 201 || token == "" || location == "" {
		t.Fatalf("session create = %d %v %q, want 201 with a token and a Location", r.Status, r.Header, r.Body)
	}
	return token, location
}

// AdminWant sends body to the operator listener with the admin token and stops the test unless it answers want, and as
// because where a refusal's word is given; it returns the answer's body.
func AdminWant(t *testing.T, n Served, want int, method, path, body string, because ...string) string {
	t.Helper()
	code, got := AdminSend(t, n, method, path, body)
	if code != want || len(because) > 0 && got != Refused(because[0]) {
		t.Fatalf("%s %s %s = %d %q, want %d %v", method, path, body, code, got, want, because)
	}
	return got
}

// Refused is the body of the operator API's refusal that gives word, or of an answer with none where word is empty.
func Refused(word string) string {
	if word == "" {
		return ""
	}
	return `{"reason":"` + word + "\"}\n"
}

// AdminSend sends body to the operator listener with the admin token. A request that cannot be sent or read is
// reported with t.Error and answers status 0, so that a goroutine a test starts may call it: t.Fatal must not be
// called from one.
func AdminSend(t testing.TB, n Served, method, path, body string) (int, string) {
	t.Helper()
	return adminSend(t, n, method, path, body, Failsafe)
}

// adminSend is AdminSend waiting for bound; it logs every goroutine's stack where the bound runs out.
func adminSend(t testing.TB, n Served, method, path, body string, bound time.Duration) (int, string) {
	t.Helper()
	code, got, err := adminSent(n, method, path, body, bound)
	if err != nil {
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			logStacks(t)
		}
		t.Errorf("%s %s: %v", method, path, err)
	}
	return code, got
}

// AdminSent is AdminSend reporting to no test, for a goroutine that may outlive the test that started it: a test that
// fails while its act is under way ends before the act does.
func AdminSent(n Served, method, path, body string) (int, string, error) {
	return adminSent(n, method, path, body, Failsafe)
}

func adminSent(n Served, method, path, body string, bound time.Duration) (int, string, error) {
	// The failsafe bounds the whole exchange, connect included, so that a node that never answers fails the test.
	client := &http.Client{Timeout: bound, Transport: &http.Transport{DialContext: (&net.Dialer{}).DialContext}}
	defer client.CloseIdleConnections()
	req, err := http.NewRequest(method, "http://"+n.AdminAddr().String()+path, strings.NewReader(body))
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Authorization", "Bearer "+AdminSecret)
	resp, err := client.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, "", err
	}
	return resp.StatusCode, string(b), nil
}

// AnswerOrClose reads one response head, or reports that the connection closed with nothing written.
func AnswerOrClose(t *testing.T, c net.Conn, br *bufio.Reader) (status int, closed bool) {
	t.Helper()
	testkit.Must(t, c.SetReadDeadline(time.Now().Add(Failsafe)))
	line, err := br.ReadString('\n')
	if err != nil {
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			t.Fatal("the listener neither answered nor closed the connection")
		}
		return 0, line == ""
	}
	_, code, _ := strings.Cut(line, " ")
	status, _ = strconv.Atoi(strings.TrimSpace(code[:min(3, len(code))]))
	return status, false
}

// RequestsAt is the node's request log, as the operator serves it.
func RequestsAt(t *testing.T, n Served) []RequestRow {
	t.Helper()
	code, b := AdminGet(t, n, "/admin/v1/requests", AdminSecret)
	if code != 200 {
		t.Fatalf("GET requests = %d", code)
	}
	return RequestsOf(t, b)
}

// LastRead is the newest log entry for a GET of path.
func LastRead(t *testing.T, rows []RequestRow, path string) RequestRow {
	t.Helper()
	for i := len(rows) - 1; i >= 0; i-- {
		if rows[i].Method == "GET" && rows[i].Path == path {
			return rows[i]
		}
	}
	t.Fatalf("the log holds no GET of %s", path)
	return RequestRow{}
}

// PinAt posts body to the node's pin operation op and returns the status.
func PinAt(t *testing.T, n Served, op, body string) int {
	t.Helper()
	code, _ := AdminSend(t, n, "POST", "/admin/v1/pins/"+op, body)
	return code
}

// PinJSON is an operator pin body: pointer, or a MetricProperty and MetricId, and the value, raw.
func PinJSON(controller, path, pointer, property, id, value string) string {
	m := map[string]any{"controller": controller, "path": path}
	for k, v := range map[string]string{"pointer": pointer, "metricProperty": property, "metricId": id} {
		if v != "" {
			m[k] = v
		}
	}
	if value != "" {
		m["value"] = json.RawMessage(value)
	}
	b, _ := json.Marshal(m)
	return string(b)
}

// Reply is an answer read whole: its status, header and body.
type Reply struct {
	Status int
	Header http.Header
	Body   string
}

func headPairs(hs []wire.Header) [][]string {
	var out [][]string
	for _, h := range hs {
		out = append(out, []string{h.Name, h.Value})
	}
	return out
}

// RequestRow is one request log entry as the operator serves it.
type RequestRow struct {
	Method, Path, Query, Auth string
	Status                    int
	Pinned                    bool
}

// RequestsOf is the request log in body, which the operator served.
func RequestsOf(t *testing.T, body []byte) []RequestRow {
	t.Helper()
	var rows []RequestRow
	if err := json.Unmarshal(body, &rows); err != nil {
		t.Fatalf("the request log %q: %v", body, err)
	}
	return rows
}

// Admin is a node as the operator helpers see it: where its operator listener is.
type Admin interface {
	AdminAddr() net.Addr
}

// Served is a node as the wire helpers see it: where each of its listeners is.
type Served interface {
	Admin
	RedfishAddr() net.Addr
}

// TCPAdmin is the operator listener at a TCP address, for a test that holds only the address a command printed.
type TCPAdmin string

// AdminAddr is the address a TCPAdmin names.
func (a TCPAdmin) AdminAddr() net.Addr {
	addr, err := net.ResolveTCPAddr("tcp", string(a))
	if err != nil {
		panic("nodetest: " + string(a) + " is no TCP address")
	}
	return addr
}

// FaultsAt is the path of the operator's fault list.
const FaultsAt = "/admin/v1/protocol/faults"

// AddAt is the path that adds a fault.
const AddAt = FaultsAt + "/add"

// Armed adds the fault body describes to n through the operator API, and returns it as listed.
func Armed(t *testing.T, n Served, body string) operator.Fault {
	t.Helper()
	code, out := AdminSend(t, n, "POST", AddAt, body)
	var f operator.Fault
	if code != 200 || json.Unmarshal([]byte(out), &f) != nil || f.ID == 0 {
		t.Fatalf("adding %s = %d %q, want 200 with the fault listed", body, code, out)
	}
	return f
}

// OnWire is one keep-alive connection to the Redfish listener, as a running client holds one.
type OnWire struct {
	C  *tls.Conn
	Br *bufio.Reader
}

// Get sends a GET of p with h on the connection and returns the answer's status, or 0 when the connection ended.
func (w OnWire) Get(t *testing.T, p string, h ...string) int {
	t.Helper()
	req := "GET " + p + " HTTP/1.1\r\nHost: x\r\n"
	for i := 0; i+1 < len(h); i += 2 {
		req += h[i] + ": " + h[i+1] + "\r\n"
	}
	if _, err := io.WriteString(w.C, req+"\r\n"); err != nil {
		return 0
	}
	status, closed := AnswerOrClose(t, w.C, w.Br)
	if closed {
		return 0
	}
	length := 0
	for {
		line, err := w.Br.ReadString('\n')
		if err != nil {
			t.Fatalf("reading the head: %v", err)
		}
		if line = strings.TrimSpace(line); line == "" {
			break
		}
		if name, v, ok := strings.Cut(line, ":"); ok && strings.EqualFold(name, "Content-Length") {
			length, _ = strconv.Atoi(strings.TrimSpace(v))
		}
	}
	if _, err := io.CopyN(io.Discard, w.Br, int64(length)); err != nil {
		t.Fatalf("reading the body: %v", err)
	}
	return status
}

// Raw opens a TLS connection to the Redfish listener for hand-made requests.
func Raw(t *testing.T, n Served) (*tls.Conn, *bufio.Reader) {
	t.Helper()
	c, err := tls.Dial("tcp", n.RedfishAddr().String(), &tls.Config{InsecureSkipVerify: true})
	testkit.Must(t, err)
	t.Cleanup(func() { c.Close() })
	return c, bufio.NewReader(c)
}
