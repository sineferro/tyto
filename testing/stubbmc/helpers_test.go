// SPDX-License-Identifier: BSD-3-Clause

package stubbmc_test

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/testing/stubbmc"
)

var epoch = time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)

var insecure = &tls.Config{InsecureSkipVerify: true} // the stub's certificate is per-run and self-signed

const (
	failsafe = 5 * time.Second
	// A slow machine can only make these windows prove less, never fail a correct stub.
	quietFor    = 300 * time.Millisecond
	tree        = "../../testing/testdata/dmtf/public-rackmount1"
	auth        = "Authorization: Basic YWRtaW46ZmFrZS1wYXNz" // admin:fake-pass
	emptySHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
)

// start serves sc on a driven clock from epoch.
func start(t *testing.T, sc *stubbmc.Script) (*stubbmc.Server, *clock.Driven) {
	t.Helper()
	d := clock.NewDriven(epoch)
	return startScript(t, sc, d), d
}

func startScript(t *testing.T, sc *stubbmc.Script, clk clock.Clock) *stubbmc.Server {
	t.Helper()
	s := stubbmc.New(sc, clk)
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func basic(user, pass string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
}

func dial(t *testing.T, addr string) *tls.Conn {
	t.Helper()
	c, err := tls.DialWithDialer(&net.Dialer{Timeout: failsafe}, "tcp", addr, insecure)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	if err := c.SetDeadline(time.Now().Add(failsafe)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func dialErr(addr string, timeout time.Duration) error {
	c, err := tls.DialWithDialer(&net.Dialer{Timeout: timeout}, "tcp", addr, insecure)
	if err == nil {
		c.Close()
	}
	return err
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func send(t *testing.T, c net.Conn, s string) {
	t.Helper()
	if _, err := io.WriteString(c, s); err != nil {
		t.Fatalf("write: %v", err)
	}
}

func readN(t *testing.T, r io.Reader, n int) string {
	t.Helper()
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		t.Fatalf("reading %d bytes: got %q, %v", n, b, err)
	}
	return string(b)
}

// quiet fails if any byte arrives on c within quietFor.
func quiet(t *testing.T, c net.Conn, what string) {
	t.Helper()
	c.SetReadDeadline(time.Now().Add(quietFor))
	n, err := c.Read(make([]byte, 1))
	if n != 0 || !isTimeout(err) {
		t.Fatalf("%s: read %d bytes (%v), want nothing", what, n, err)
	}
	c.SetReadDeadline(time.Now().Add(failsafe))
}

// armed waits until the stub has armed its next timer, and checks it armed exactly n in all.
func armed(t *testing.T, d *clock.Driven, n int) {
	t.Helper()
	if err := d.BlockUntil(n, failsafe); err != nil {
		t.Fatalf("the stub armed fewer than %d timers: %v", n, err)
	}
	if got := d.Waiters(); got != n {
		t.Fatalf("%d timers pending, want exactly %d", got, n)
	}
}

// edge checks that nothing arrives a nanosecond before due and want arrives at due.
func edge(t *testing.T, d *clock.Driven, c net.Conn, due time.Duration, want string) {
	t.Helper()
	armed(t, d, 1)
	d.Advance(due - time.Nanosecond)
	quiet(t, c, "a nanosecond early")
	d.Advance(time.Nanosecond)
	if got := readN(t, c, len(want)); got != want {
		t.Fatalf("at the due time: %q, want %q", got, want)
	}
}

// rawExchange reads to EOF, so it relies on the request's "Connection: close".
func rawExchange(t *testing.T, addr, req string) []byte {
	t.Helper()
	c := dial(t, addr)
	if _, err := io.WriteString(c, req); err != nil {
		t.Fatalf("write: %v", err)
	}
	b, err := io.ReadAll(c)
	if err != nil {
		t.Fatalf("read (did the stub close the connection?): %v", err)
	}
	return b
}

func exchange(t *testing.T, addr, req string) (int, []byte) {
	t.Helper()
	raw := rawExchange(t, addr, req)
	resp, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(raw)), nil)
	if err != nil {
		t.Fatalf("parse response %q: %v", raw, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("response body: %v", err)
	}
	return resp.StatusCode, body
}

func request(method, target, authz string) string {
	h := "Host: stub\r\n"
	if authz != "" {
		h += authz + "\r\n"
	}
	return method + " " + target + " HTTP/1.1\r\n" + h + "Connection: close\r\n\r\n"
}

func get(path string) string { return request("GET", path, auth) }

// sameBytes reports where got and want first differ, for failures on large bodies.
func sameBytes(got, want []byte) error {
	if bytes.Equal(got, want) {
		return nil
	}
	i := 0
	for i < len(got) && i < len(want) && got[i] == want[i] {
		i++
	}
	end := func(b []byte) []byte { return b[i:min(len(b), i+40)] }
	return fmt.Errorf("differ at byte %d of %d (want %d): got %q, want %q", i, len(got), len(want), end(got), end(want))
}

func noTree(t *testing.T, what string, body []byte) {
	t.Helper()
	if bytes.Contains(body, []byte(`"@odata.id"`)) {
		t.Fatalf("%s: body carries tree content: %q", what, body)
	}
}

func treeHead(contentType string, body []byte) string {
	return "HTTP/1.1 200 OK\r\nContent-Type: " + contentType + "\r\nContent-Length: " +
		strconv.Itoa(len(body)) + "\r\n\r\n"
}

func mockupFile(t *testing.T, p string) []byte {
	t.Helper()
	rel := strings.Trim(strings.TrimPrefix(p, "/redfish/v1"), "/")
	b, err := os.ReadFile(filepath.Join(tree, filepath.FromSlash(rel), "index.json"))
	if err != nil {
		t.Fatalf("%s: no mockup file: %v", p, err)
	}
	return b
}

func waitLog(t *testing.T, s *stubbmc.Server, n int) {
	t.Helper()
	if err := s.WaitLog(func(l []stubbmc.Entry) bool { return len(l) >= n }, failsafe); err != nil {
		t.Fatalf("waiting for %d logged requests: %v", n, err)
	}
}

func waitEvents(t *testing.T, s *stubbmc.Server, what string, cond func([]stubbmc.ConnEvent) bool) []stubbmc.ConnEvent {
	t.Helper()
	if err := s.WaitEvents(cond, failsafe); err != nil {
		t.Fatalf("waiting for %s: %v", what, err)
	}
	return s.Events()
}

func eventsOf(events []stubbmc.ConnEvent, conn int) []stubbmc.ConnEvent {
	return slices.DeleteFunc(slices.Clone(events), func(e stubbmc.ConnEvent) bool { return e.ConnID != conn })
}

func sawEvent(conn int, kind stubbmc.EventKind) func([]stubbmc.ConnEvent) bool {
	return func(events []stubbmc.ConnEvent) bool {
		return slices.ContainsFunc(events, func(e stubbmc.ConnEvent) bool { return e.ConnID == conn && e.Kind == kind })
	}
}

func closed(t *testing.T, s *stubbmc.Server, conn int) []stubbmc.ConnEvent {
	t.Helper()
	return eventsOf(waitEvents(t, s, "a close", sawEvent(conn, stubbmc.EventClose)), conn)
}

func mustHold(t *testing.T, what string, err error) {
	t.Helper()
	if err != nil {
		t.Errorf("%s: %v, want it to hold", what, err)
	}
}

// mustBreak wants err, naming each of names.
func mustBreak(t *testing.T, what string, err error, names ...string) {
	t.Helper()
	if err == nil {
		t.Errorf("%s held, want it to break", what)
		return
	}
	for _, n := range names {
		if !strings.Contains(err.Error(), n) {
			t.Errorf("%s: error %q does not name %q", what, err, n)
		}
	}
}

const sessionColl = "/redfish/v1/SessionService/Sessions"

func create(user, pass string, extra ...string) string {
	return createBody(`{"UserName":"`+user+`","Password":"`+pass+`"}`, extra...)
}

func createBody(body string, extra ...string) string {
	h := ""
	for _, e := range extra {
		h += e + "\r\n"
	}
	return "POST " + sessionColl + " HTTP/1.1\r\nHost: stub\r\n" + h + "Content-Type: application/json\r\nContent-Length: " +
		strconv.Itoa(len(body)) + "\r\nConnection: close\r\n\r\n" + body
}

type sessionJSON struct {
	ODataID  string `json:"@odata.id"`
	ID       string `json:"Id"`
	UserName string
}

func login(t *testing.T, addr string) (token, location string) {
	t.Helper()
	raw := rawExchange(t, addr, create("admin", "fake-pass"))
	resp, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(raw)), nil)
	if err != nil || resp.StatusCode != 201 {
		t.Fatalf("create = %q, %v; want 201", raw, err)
	}
	var got sessionJSON
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatalf("create body: %v", err)
	}
	token = resp.Header.Get("X-Auth-Token")
	if want := (sessionJSON{sessionColl + "/" + got.ID, got.ID, "admin"}); got != want || "stub-session-token-"+got.ID != token {
		t.Fatalf("create body %+v and token %q, want %+v and stub-session-token-%s", got, token, want, got.ID)
	}
	return token, resp.Header.Get("Location")
}
