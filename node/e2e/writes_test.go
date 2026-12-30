// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/testing/fixtures"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine/null"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/view/https"
)

// relayRefused says whether the error is the refusal the family gives the relayed controller's own answer to a write.
func relayRefused(t *testing.T, code, path string, m *machines.M) bool {
	t.Helper()
	refusal := relayErrors(t, m).NotAllowed.V
	return path == m.Relayed(0) && refusal != "" && strings.HasSuffix(code, refusal)
}

func TestWrites(t *testing.T) {
	t.Parallel()
	t.Run("T-REPLAY-200", func(t *testing.T) {
		machines.Each(t, nil, func(t *testing.T, m *machines.M) {
			r := replayMachine(t, m, fixtures.CrawlDir)
			writes := []struct{ method, path, body string }{
				{"PATCH", m.System(), `{"Name":"x"}`},
				{"PUT", m.System(), `{}`},
				{"POST", m.System() + "/Actions/ComputerSystem.Reset", `{"ResetType":"ForceRestart"}`},
				{"DELETE", m.System(), ""},
			}
			if m.Relayed(0) != "" {
				writes = append(writes, struct{ method, path, body string }{"PATCH", m.Relayed(0), `{"Name":"x"}`})
			}
			for _, w := range writes {
				owner := strings.TrimSuffix(w.path, "/Actions/ComputerSystem.Reset")
				want, _ := r.store.Resource(owner)
				got := r.Fetch(t, w.method, w.path, w.body)
				suffix := "GeneralError"
				if w.method == "DELETE" {
					suffix = "ResourceCannotBeDeleted"
				}
				code, id := errorObject(t, got.Body)
				errs := family(t, m).Errors
				if w.path == m.Relayed(0) {
					errs = relayErrors(t, m)
				}
				if !strings.HasPrefix(code, errs.Code.V) || !strings.HasPrefix(id, errs.MessageID.V) {
					t.Errorf("%s %s = code %q id %q, want the answering controller's error form %q, %q", w.method, w.path, code,
						id, errs.Code.V, errs.MessageID.V)
				}
				allow, _ := value(got.Headers, "Allow")
				capturedAllow := ""
				if owner == w.path {
					for _, h := range want.Headers {
						if strings.EqualFold(h.Name, "Allow") {
							capturedAllow = h.Value
						}
					}
				}
				if got.Status != 405 || !strings.HasPrefix(code, "Base.") ||
					!strings.HasSuffix(code, suffix) && !strings.HasSuffix(code, "GeneralError") &&
						!relayRefused(t, code, w.path, m) ||
					!strings.HasPrefix(id, "Base.") || !strings.HasSuffix(id, suffix) && !relayRefused(t, id, w.path, m) ||
					allow != capturedAllow {
					t.Errorf("%s %s = %d code %q id %q Allow %q; want 405, a Base %s, and Allow %q", w.method, w.path, got.Status,
						code, id, allow, suffix, capturedAllow)
				}
				if owner == w.path && !strings.Contains(allow, m.Resource(t, owner).Allow) {
					t.Errorf("%s Allow %q lacks the machine's %q", w.path, allow, m.Resource(t, owner).Allow)
				}
				asCaptured(t, "GET "+owner+" after "+w.method, r.Fetch(t, "GET", owner), want)
			}
			sessionsWork(t, r)
		})
		c := newCraftedForms(t)
		refusal := failureAt(t, c.r.store, c.failed)
		for _, method := range []string{"PATCH", "POST", "DELETE"} {
			asCaptured(t, method+" "+c.failed, c.r.Fetch(t, method, c.failed, "{}"), refusal)
			asCaptured(t, "GET "+c.failed+" after "+method, c.r.Fetch(t, "GET", c.failed), refusal)
		}
	})
}

// wireTree is a capture holding one resource of controller state and an update service with a push target.
type wireTree map[string]controller.Resource

func (w wireTree) Captured(p string) (controller.Resource, bool) { r, ok := w[p]; return r, ok }

func (wireTree) Query(string, string) (controller.Resource, bool) {
	return controller.Resource{}, false
}

func (wireTree) Example(profile.Form) (controller.Resource, bool) {
	return controller.Resource{}, false
}

// undelayed is a controller served without a node, which relays to none that is slow.
type undelayed struct{ *controller.Sim }

func (undelayed) Delay(*controller.Request) (time.Duration, clock.Clock) { return 0, nil }

func (wireTree) Head() []wire.Header { return nil }

const wireSyslog = "/redfish/v1/Managers/1/Oem/Vendor/Syslog"

const wirePush = "/redfish/v1/UpdateService/upload"

// TestWritesOverTheWire serves a real modelled controller through the Redfish view, so a write's body is parsed
// by the view's own rule and judged by the controller's.
func TestWritesOverTheWire(t *testing.T) {
	t.Parallel()
	allow := []wire.Header{{Name: "Allow", Value: "GET, PATCH"}}
	src := wireTree{
		wireSyslog: {Status: 200, Header: allow, Body: []byte(`{"EnableSyslog":false,"SyslogServer":""}`)},
		"/redfish/v1/UpdateService": {Status: 200, Header: []wire.Header{{Name: "Allow", Value: "GET"}},
			Body: []byte(`{"HttpPushUri":"` + wirePush + `"}`)},
	}
	form := func(status int, f profile.Form, msg string) profile.Value[profile.Refusal] {
		return profile.Value[profile.Refusal]{V: profile.Refusal{Status: status, Form: f, Message: msg}}
	}
	forms := profile.Writes{Done: form(204, profile.Empty, ""), Malformed: form(400, profile.Redfish, "MalformedJSON"),
		Unsupported: form(501, profile.Redfish, "ActionNotSupported"), NotWritable: form(403, profile.Redfish,
			"PropertyNotWritable"), NotReady: form(503, profile.Redfish, "ServiceTemporarilyUnavailable"),
		Lockdown: form(403, profile.Redfish, "OperationNotAllowed"), NotInList: form(400, profile.Redfish,
			"PropertyValueNotInList"), TypeError: form(400, profile.Redfish, "PropertyValueTypeError"),
		Format: form(400, profile.Redfish, "PropertyValueFormatError"), Machine: form(500, profile.Redfish, "GeneralError"),
		Exists: form(400, profile.Redfish, "ResourceAlreadyExists"), Missing: form(400, profile.Redfish, "PropertyMissing"),
		Limit: form(400, profile.Redfish, "CreateLimitReachedForResource")}
	clk := clock.NewDriven(time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC))
	errs := profile.Errors{NotFound: profile.Value[profile.Form]{V: profile.Redfish},
		Envelope: profile.Value[profile.Envelope]{V: profile.Direct}, Code: profile.Value[string]{V: "Base.1.6.2."},
		MessageID: profile.Value[string]{V: "Base.1.6.2."}, NotAllowed: profile.Value[string]{V: "ResourceInUse"}}
	answer := func(status int) profile.Value[profile.Answer] {
		return profile.Value[profile.Answer]{V: profile.Answer{Status: status}, From: profile.Manual}
	}
	rules := profile.Sessions{Cap: profile.Value[int]{V: 4}, Timeout: profile.Value[time.Duration]{V: time.Hour},
		Unauthorized: answer(401), LoginRefused: answer(401), Full: answer(503), NotFound: answer(404),
		Malformed: answer(400), Forbidden: answer(403), Logout: answer(204),
		Session:    profile.Value[profile.Named]{V: profile.Named{Type: "#Session", Name: "S"}},
		Token:      profile.Value[profile.Token]{V: profile.Token{Alphabet: "0123456789abcdef", Length: 32}},
		Collection: profile.Value[string]{V: `{}`}}
	sim, err := controller.New(src, errs, null.New(clk), clk,
		controller.WithSessions(controller.Sessions{Seed: []byte("wire"), Profile: rules,
			Accounts: []controller.Account{{UserName: "u", Password: "p", RoleID: "Administrator"}}}),
		controller.WithWrites(controller.Writes{Forms: forms,
			Properties: map[controller.Place]controller.WriteRule{
				{Path: wireSyslog, Pointer: "/SyslogServer"}: {Class: controller.WriteStored},
				{Path: wireSyslog, Pointer: "/EnableSyslog"}: {Class: controller.WriteStored},
			}}), controller.WithBootTime("bmc", 0))
	testkit.Must(t, err)
	ln, err := net.Listen("tcp", testkit.Loopback())
	testkit.Must(t, err)
	cert, err := https.Certificate(clk.Now())
	testkit.Must(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- https.Serve(ctx, ln, cert, undelayed{sim}, nil, nil, https.Limits{}, func() { t.Error("a write panicked") })
	}()
	t.Cleanup(func() {
		cancel()
		nodetest.Within(t, done)
	})
	auth := "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("u:p")) + "\r\n"
	send := func(method, path, head, body string, length int) (status int, answer string, br *bufio.Reader) {
		t.Helper()
		c, err := tls.Dial("tcp", ln.Addr().String(), &tls.Config{InsecureSkipVerify: true})
		testkit.Must(t, err)
		t.Cleanup(func() { c.Close() })
		if _, err := io.WriteString(c, method+" "+path+" HTTP/1.1\r\nHost: x\r\n"+head+"Content-Length: "+
			strconv.Itoa(length)+"\r\n\r\n"+body); err != nil {
			t.Fatal(err)
		}
		br = bufio.NewReader(c)
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		status, _ = strconv.Atoi(strings.Fields(line)[1])
		n := 0
		for {
			h, err := br.ReadString('\n')
			if err != nil || h == "\r\n" {
				break
			}
			if k, v, found := strings.Cut(h, ":"); found && strings.EqualFold(k, "Content-Length") {
				n, _ = strconv.Atoi(strings.TrimSpace(v))
			}
		}
		b := make([]byte, n)
		_, _ = io.ReadFull(br, b)
		return status, string(b), br
	}
	patch := `{"SyslogServer":"192.0.2.7","EnableSyslog":true}`
	if got, _, _ := send("PATCH", wireSyslog, "", patch, len(patch)); got != 401 {
		t.Errorf("a PATCH without credentials = %d, want 401", got)
	}
	if got, _, _ := send("PATCH", wireSyslog, auth, patch, len(patch)); got != 204 {
		t.Errorf("a PATCH of controller state = %d, want 204", got)
	}
	_, body, _ := send("GET", wireSyslog, auth, "", 0)
	var read struct {
		SyslogServer string
		EnableSyslog bool
	}
	if err := json.Unmarshal([]byte(body), &read); err != nil || read.SyslogServer != "192.0.2.7" || !read.EnableSyslog {
		t.Errorf("the resource reads %q after the PATCH, want the written values", body)
	}
	dup := `{"SyslogServer":"a","SyslogServer":"b"}`
	if got, _, _ := send("PATCH", wireSyslog, auth, dup, len(dup)); got != 400 {
		t.Errorf("a PATCH naming a key twice = %d, want the malformed 400", got)
	}
	got, _, br := send("POST", wirePush, auth, "GET /redfish/v1 HTTP/1.1\r\nHost: x\r\n\r\n", 2<<20)
	if got != 501 {
		t.Errorf("a push over the view's cap = %d, want the unsupported 501", got)
	}
	if rest, err := io.ReadAll(br); len(rest) != 0 || err != nil && !strings.Contains(err.Error(), "reset") {
		t.Errorf("after the over-cap answer the connection gave %q, %v; want it closed", rest, err)
	}
	if u := sim.Unmodelled(); len(u) != 1 || u[0] != (controller.UnmodelledWrite{Method: "POST", Path: wirePush, Count: 1}) {
		t.Errorf("unmodelled writes %+v, want the push once", u)
	}
}
