// SPDX-License-Identifier: BSD-3-Clause

package nodetest

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/platform/answerer"
	"github.com/sineferro/tyto/testing/fixtures"
	"github.com/sineferro/tyto/testing/testkit"
)

// Crawled is when the synthetic captures were taken: long before the node clock's Epoch, so a captured Date is
// never the one the node writes.
var Crawled = time.Date(2025, 12, 1, 8, 0, 0, 0, time.UTC)

// ReplayAccount is the account the replay tests read as.
var ReplayAccount = controller.Account{UserName: "replay-reader", Password: "replay-pw-0123", RoleID: "Administrator"}

// Dumped writes recs as the capture directory of a crawl that fetched them, and returns its path.
func Dumped(t *testing.T, recs []answerer.Record) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "capture")
	testkit.Must(t, fixtures.Crawl(out, recs, Crawled, "", ""))
	return out
}

// Serving serves n until the stop it returns is called or the test ends, and fails the test unless Serve then returns nil.
func Serving(t *testing.T, n interface{ Serve(context.Context) error }) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- n.Serve(ctx) }()
	stopped := false
	stop = func() {
		t.Helper()
		if stopped {
			return
		}
		stopped = true
		cancel()
		if err := Within(t, done); err != nil {
			t.Errorf("Serve = %v after its context ended, want nil", err)
		}
	}
	t.Cleanup(stop)
	return stop
}

// Sent opens a TLS connection to addr and sends a GET of path on it, with token when there is one.
func Sent(t *testing.T, addr, path, token string) (*tls.Conn, *bufio.Reader) {
	t.Helper()
	c, err := tls.Dial("tcp", addr, &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	req := "GET " + path + " HTTP/1.1\r\nHost: bmc\r\n"
	if token != "" {
		req += "X-Auth-Token: " + token + "\r\n"
	}
	if _, err := io.WriteString(c, req+"\r\n"); err != nil {
		t.Fatal(err)
	}
	return c, bufio.NewReader(c)
}

// ReadWhole reads the whole answer to what Sent sent, failing the test if the connection closed instead.
func ReadWhole(t *testing.T, c net.Conn, br *bufio.Reader) (int, string) {
	t.Helper()
	if err := c.SetReadDeadline(time.Now().Add(Failsafe)); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatalf("no answer: %v", err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("the answer was cut short: %v", err)
	}
	return resp.StatusCode, string(b)
}

// GetWith is the status and body of a GET of path at addr with token.
func GetWith(t *testing.T, addr, path, token string) (int, string) {
	t.Helper()
	c, br := Sent(t, addr, path, token)
	return ReadWhole(t, c, br)
}

// LoginAt creates a session at addr as a and returns its token.
func LoginAt(t *testing.T, addr string, a controller.Account) string {
	t.Helper()
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	defer client.CloseIdleConnections()
	resp, err := client.Post("https://"+addr+SessionsAt, "application/json", strings.NewReader(LoginJSON(a)))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	token := resp.Header.Get("X-Auth-Token")
	if resp.StatusCode != 201 || token == "" {
		t.Fatalf("login at %s = %d with token %q, want 201 and a token", addr, resp.StatusCode, token)
	}
	return token
}

// Leaves are the string values of a JSON body, by JSON pointer.
func Leaves(t *testing.T, body []byte) map[string]string {
	t.Helper()
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		return nil
	}
	out := map[string]string{}
	var walk func(p string, v any)
	walk = func(p string, v any) {
		switch v := v.(type) {
		case map[string]any:
			for k, e := range v {
				walk(p+"/"+k, e)
			}
		case []any:
			for i, e := range v {
				walk(p+"/"+strconv.Itoa(i), e)
			}
		case string:
			out[p] = v
		}
	}
	walk("", v)
	return out
}

// AdminSecret is the token the test nodes' operator listeners take.
const AdminSecret = "admin-test-token"

// Epoch is the instant a driven node clock starts at.
var Epoch = time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)

// RootBody is the one resource RootDump holds: the service root, with a float the bytes must keep.
const RootBody = "{\"@odata.id\":\"/redfish/v1\",\n \"Id\":\"RootService\",\"N\":1.0}"

// RootDump writes a capture directory holding the service root alone, and returns its path.
func RootDump(t *testing.T) string {
	t.Helper()
	return Dumped(t, []answerer.Record{{Path: "/redfish/v1", Status: 200, Headers: []answerer.Header{
		{Name: "OData-Version", Value: "4.0"}, {Name: "content-type", Value: "application/json"},
		{Name: "Content-Length", Value: strconv.Itoa(len(RootBody))}}, Body: []byte(RootBody)}})
}

// The resources of the artificial unit LevelsDump writes, which the test roost's levels family keys.
const (
	LevelsSystem  = "/redfish/v1/Systems/Self"
	LevelsChassis = "/redfish/v1/Chassis/Self"
	LevelsImage   = "/redfish/v1/UpdateService/FirmwareInventory/Active"
)

// LevelsDump writes a capture directory of the artificial unit whose active image is named image, and returns its path. The
// test roost's levels family reads its key from it and tells its answers by the marks they carry.
func LevelsDump(t *testing.T, image string) string {
	t.Helper()
	body := func(path, text string) answerer.Record {
		return answerer.Record{Path: path, Status: 200, Body: []byte(text), Headers: []answerer.Header{
			{Name: "ETag", Value: `"0123456789abcdef"`}, {Name: "Content-Type", Value: "application/json; charset=UTF-8"},
			{Name: "Content-Length", Value: strconv.Itoa(len(text))}}}
	}
	return Dumped(t, []answerer.Record{
		body("/redfish/v1", `{"@odata.id":"/redfish/v1"}`),
		body(LevelsSystem, `{"@odata.id":"`+LevelsSystem+`","Model":"SYN-MODEL"}`),
		body("/redfish/v1/Chassis", `{"@odata.id":"/redfish/v1/Chassis","@odata.type":"#ChassisCollection.ChassisCollection",`+
			`"Members":[{"@odata.id":"`+LevelsChassis+`"}]}`),
		body(LevelsChassis, `{"@odata.id":"`+LevelsChassis+`","Model":"SYN-BOARD"}`),
		body("/redfish/v1/Managers", `{"@odata.id":"/redfish/v1/Managers","@odata.type":"#ManagerCollection.ManagerCollection",`+
			`"Members":[{"@odata.id":"/redfish/v1/Managers/Self"}]}`),
		body(LevelsImage, `{"@odata.id":"`+LevelsImage+`","Version":"`+image+`"}`)})
}

// SessionsAt is the path of the session collection.
const SessionsAt = "/redfish/v1/SessionService/Sessions"

// Failsafe is how long a test waits on something that must happen, before it fails rather than hangs.
const Failsafe = 10 * time.Second

// StaleDate is the Date a captured answer carries, long before Epoch, so that a node's own Date differs from it.
const StaleDate = "Mon, 02 Jan 2006 15:04:05 GMT"

// Answers are a capture's answers by path.
type Answers map[string]controller.Resource

// Captured200 is a captured 200 answer with body, OData-Version, the stale Date and the headers extra.
func Captured200(body string, extra ...wire.Header) controller.Resource {
	return controller.Resource{Status: 200, Body: []byte(body),
		Header: append([]wire.Header{{Name: "OData-Version", Value: "4.0"}, {Name: "Date", Value: StaleDate}}, extra...)}
}

// DumpedAnswers writes a as a capture directory, each answer framed by its own length, and returns its path.
func DumpedAnswers(t *testing.T, a Answers) string {
	t.Helper()
	var recs []answerer.Record
	for _, p := range slices.Sorted(maps.Keys(a)) {
		r := answerer.Record{Path: p, Status: a[p].Status, Body: a[p].Body}
		for _, h := range a[p].Header {
			r.Headers = append(r.Headers, answerer.Header{Name: h.Name, Value: h.Value})
		}
		r.Headers = append(r.Headers, answerer.Header{Name: "Content-Length", Value: strconv.Itoa(len(r.Body))})
		recs = append(recs, r)
	}
	return Dumped(t, recs)
}

// LoginJSON is the body of a session create for a.
func LoginJSON(a controller.Account) string {
	b, _ := json.Marshal(map[string]string{"UserName": a.UserName, "Password": a.Password})
	return string(b)
}

// GuardedBuffer is a buffer that several goroutines may write and read.
type GuardedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

// WriteAt writes body to rel under dir, making its directories.
func WriteAt(t *testing.T, dir, rel, body string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	testkit.Must(t, os.MkdirAll(filepath.Dir(p), 0o700))
	testkit.Must(t, os.WriteFile(p, []byte(body), 0o600))
}

// Write appends p to the buffer.
func (g *GuardedBuffer) Write(p []byte) (int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.b.Write(p)
}

// String is what the buffer holds.
func (g *GuardedBuffer) String() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.b.String()
}
