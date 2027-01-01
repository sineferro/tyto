// SPDX-License-Identifier: BSD-3-Clause

package operator_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/belief"
	"github.com/sineferro/tyto/controller/pins"
	"github.com/sineferro/tyto/controller/update"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/nodeapi"
	"github.com/sineferro/tyto/nodeapi/bodies"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/view/fault"
	"github.com/sineferro/tyto/view/https"
)

const secret = "s3cret-admin-token"

// bearing gives token at each request as the admin's, as a node whose token never changes does.
func bearing(token string) func() operator.Tokens {
	return func() operator.Tokens { return operator.Tokens{Admin: token} }
}

func ask(h http.Handler, method, path, auth string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, nil)
	if auth != "" {
		r.Header.Set("Authorization", auth)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func backed(v operator.Validity) operator.Backend {
	return operator.Backend{Validity: func() operator.Validity { return v }}
}

func TestStatus(t *testing.T) {
	t.Parallel()
	block := operator.Validity{
		Mode:        operator.Mode{Run: "R-replay"},
		Unvalidated: []operator.Unvalidated{{Controller: "bmc", Key: "f i c l", Why: "no profile"}},
		Source: []operator.Sourced{{Controller: "bmc", Name: "session idle timeout", Value: "30m",
			From: "emulated"}},
		Warnings: []string{"a warning"},
		Unknown:  3,
		Exposure: true,
	}
	t.Run("status carries the runValidity block, whatever the case of the Bearer scheme", func(t *testing.T) {
		for _, scheme := range []string{"bearer ", "BEARER "} {
			w := ask(handler(secret, backed(block)), "GET", "/admin/v1/status",
				scheme+secret)
			if w.Code != 200 {
				t.Errorf("scheme %q: status = %d, want 200", scheme, w.Code)
			}
		}
		w := ask(handler(secret, backed(block)), "GET", "/admin/v1/status",
			"Bearer "+secret)
		if w.Code != 200 || w.Header().Get("Content-Type") != "application/json" {
			t.Fatalf("status = %d %q, want 200 application/json", w.Code, w.Header().Get("Content-Type"))
		}
		const want = `{"runValidity":{"mode":{"run":"R-replay"},` +
			`"unvalidated":[{"controller":"bmc","key":"f i c l","why":"no profile"}],"pins":[],` +
			`"source":[{"controller":"bmc","name":"session idle timeout","value":"30m","from":"emulated"}],` +
			`"warnings":["a warning"],` +
			`"unknown":3,"exposure":true}}`
		if got := strings.TrimSpace(w.Body.String()); got != want {
			t.Errorf("status body %s, want %s", got, want)
		}
	})
	t.Run("status reports the node's seed", func(t *testing.T) {
		b := backed(block)
		b.Seed = "0a1b"
		w := ask(handler(secret, b), "GET", "/admin/v1/status", "Bearer "+secret)
		var got struct {
			Seed *string `json:"seed"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.Seed == nil || *got.Seed != "0a1b" {
			t.Errorf("status body %s (%v), want the seed", w.Body, err)
		}
	})
	t.Run("empty source and unvalidated rows are empty lists, and each request reads the block afresh", func(t *testing.T) {
		calls := 0
		h := handler(secret, operator.Backend{Validity: func() operator.Validity {
			calls++
			return operator.Validity{Mode: operator.Mode{Run: "R-replay"}, Exposure: calls == 1}
		}})
		for i, want := range []string{"true", "false"} {
			w := ask(h, "GET", "/admin/v1/status", "Bearer "+secret)
			var got struct {
				Block map[string]json.RawMessage `json:"runValidity"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if string(got.Block["source"]) != "[]" || string(got.Block["unvalidated"]) != "[]" ||
				string(got.Block["pins"]) != "[]" || string(got.Block["warnings"]) != "[]" ||
				string(got.Block["exposure"]) != want {
				t.Errorf("request %d: source %s, unvalidated %s, exposure %s; want [], [] and %s", i+1, got.Block["source"],
					got.Block["unvalidated"], got.Block["exposure"], want)
			}
		}
	})
	t.Run("a request without the token is refused and told nothing", func(t *testing.T) {
		h := handler(secret, backed(block))
		for _, auth := range []string{"", "Bearer", "Bearer ", "Bearer wrong", "Bearer " + secret + "x", "Bearer" + secret,
			"Basic " + secret, secret, "Bearer  " + secret} {
			for _, path := range []string{"/admin/v1/status", "/admin/v1/nothing"} {
				w := ask(h, "GET", path, auth)
				body := w.Body.String()
				if w.Code != 401 || w.Header().Get("WWW-Authenticate") != "Bearer" || strings.Contains(body, "R-replay") ||
					strings.Contains(body, secret) {
					t.Errorf("GET %s with %q = %d %q, want 401 and no block", path, auth, w.Code, w.Body.String())
				}
			}
		}
	})
	t.Run("an empty token admits nobody", func(t *testing.T) {
		h := handler("", backed(block))
		for _, auth := range []string{"", "Bearer", "Bearer "} {
			if w := ask(h, "GET", "/admin/v1/status", auth); w.Code != 401 {
				t.Errorf("with no token set, %q = %d, want 401", auth, w.Code)
			}
		}
	})
	t.Run("only GET of status is served", func(t *testing.T) {
		h := handler(secret, backed(block))
		for _, c := range []struct {
			method, path string
			want         int
		}{
			{"POST", "/admin/v1/status", 405}, {"DELETE", "/admin/v1/status", 405},
			{"GET", "/admin/v1/status/", 404}, {"GET", "/admin/v2/status", 404}, {"GET", "/redfish/v1", 404},
		} {
			w := ask(h, c.method, c.path, "Bearer "+secret)
			if w.Code != c.want || strings.Contains(w.Body.String(), "R-replay") {
				t.Errorf("%s %s = %d %q, want %d and no block", c.method, c.path, w.Code, w.Body.String(), c.want)
			}
		}
	})
}

func TestExposed(t *testing.T) {
	t.Parallel()
	tcp := func(ip string) net.Addr { return &net.TCPAddr{IP: net.ParseIP(ip), Port: 9443} }
	for _, c := range []struct {
		addr net.Addr
		want bool
	}{
		{tcp("127.0.0.1"), false}, {tcp("127.8.9.10"), false}, {tcp("::1"), false}, {tcp("::ffff:127.0.0.1"), false},
		{&net.UnixAddr{Name: "/run/tyto/admin.sock", Net: "unix"}, false},
		{tcp("0.0.0.0"), true}, {tcp("::"), true}, {tcp("192.0.2.7"), true}, {tcp("2001:db8::7"), true},
		{tcp("::ffff:192.0.2.7"), true}, {&net.TCPAddr{Port: 9443}, true},
	} {
		if got := operator.Exposed(c.addr); got != c.want {
			t.Errorf("Exposed(%v) = %v, want %v", c.addr, got, c.want)
		}
	}
}

var noon = time.Date(2026, 3, 4, 12, 0, 0, 0, time.UTC)

// steered is a node clock that records what the operator asked of it.
type steered struct {
	now      time.Time
	scale    float64
	advanced []time.Duration
	scaled   []float64
	refuse   bool
}

var errRefused = errors.New("refused")

func (s *steered) Now() time.Time { return s.now }
func (s *steered) Scale() float64 { return s.scale }
func (s *steered) Advance(d time.Duration) error {
	if s.refuse {
		return errRefused
	}
	s.advanced = append(s.advanced, d)
	s.now = s.now.Add(d)
	return nil
}

func (s *steered) SetScale(f float64) error {
	if s.refuse {
		return errRefused
	}
	s.scaled = append(s.scaled, f)
	s.scale = f
	return nil
}

func send(h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	return sendFrom(h, method, path, strings.NewReader(body))
}

// sendFrom sends body, with the token, as it reads.
func sendFrom(h http.Handler, method, path string, body io.Reader) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, body)
	r.Header.Set("Authorization", "Bearer "+secret)
	return serve(h, r)
}

func TestRequestsAPI(t *testing.T) {
	t.Parallel()
	rows := []controller.LogEntry{
		{Method: "POST", Path: "/redfish/v1/SessionService/Sessions", Auth: "none", Status: 201, At: noon, Done: noon},
		{Method: "GET", Path: "/redfish/v1/Systems", RawQuery: "$top=1", Auth: "token", Status: 501, At: noon.Add(time.Second),
			Done: noon.Add(2 * time.Second)},
	}
	t.Run("the request log is served in order, each entry with its fields", func(t *testing.T) {
		h := handler(secret, operator.Backend{Requests: func() ([]controller.LogEntry, error) { return rows, nil }})
		w := send(h, "GET", "/admin/v1/requests", "")
		const want = `[{"method":"POST","path":"/redfish/v1/SessionService/Sessions","query":"","auth":"none",` +
			`"status":201,"at":"2026-03-04T12:00:00Z","done":"2026-03-04T12:00:00Z"},` +
			`{"method":"GET","path":"/redfish/v1/Systems","query":"$top=1","auth":"token","status":501,` +
			`"at":"2026-03-04T12:00:01Z","done":"2026-03-04T12:00:02Z"}]`
		if w.Code != 200 || w.Header().Get("Content-Type") != "application/json" || strings.TrimSpace(w.Body.String()) != want {
			t.Errorf("GET requests = %d %q %s, want 200 application/json %s", w.Code, w.Header().Get("Content-Type"),
				w.Body.String(), want)
		}
	})
	t.Run("each surface's log is served at a path of its own, and a request over IPMI beside the others", func(t *testing.T) {
		q := controller.IPMIRequest{Channel: 1, Session: 9, Privilege: 4, NetFn: 6, Command: 0x3d, Code: new(uint8(0xc1)),
			Length: 2}
		h := handler(secret, operator.Backend{
			Requests: func() ([]controller.LogEntry, error) {
				return []controller.LogEntry{{At: noon, Done: noon, IPMI: &q}}, nil
			},
			RedfishLog: func() ([]controller.LogEntry, error) { return rows[:1], nil },
			IPMILog: func() ([]controller.IPMILogEntry, error) {
				return []controller.IPMILogEntry{{At: noon, Done: noon.Add(time.Second), IPMIRequest: q}}, nil
			}})
		const of = `"channel":1,"session":9,"privilege":4,"netFn":6,"command":61,"code":193,"length":2}`
		for path, want := range map[string]string{
			"requests": `[{"method":"","path":"","query":"","auth":"","status":0,"at":"2026-03-04T12:00:00Z",` +
				`"done":"2026-03-04T12:00:00Z","ipmi":{` + of + `}]`,
			"redfish-requests": `[{"method":"POST","path":"/redfish/v1/SessionService/Sessions","query":"","auth":"none",` +
				`"status":201,"at":"2026-03-04T12:00:00Z","done":"2026-03-04T12:00:00Z"}]`,
			"ipmi-requests": `[{"at":"2026-03-04T12:00:00Z","done":"2026-03-04T12:00:01Z",` + of + `]`,
		} {
			if w := send(h, "GET", "/admin/v1/"+path, ""); w.Code != 200 || strings.TrimSpace(w.Body.String()) != want {
				t.Errorf("GET %s = %d %s, want %s", path, w.Code, w.Body.String(), want)
			}
		}
	})
	t.Run("an empty log is an empty list, refused to another method, and one the node has not is not found", func(t *testing.T) {
		none, h := handler(secret, operator.Backend{}), handler(secret, operator.Backend{
			Requests:   func() ([]controller.LogEntry, error) { return nil, nil },
			RedfishLog: func() ([]controller.LogEntry, error) { return nil, nil },
			IPMILog:    func() ([]controller.IPMILogEntry, error) { return nil, nil }})
		for _, path := range []string{"/admin/v1/requests", "/admin/v1/redfish-requests", "/admin/v1/ipmi-requests"} {
			if w := send(h, "GET", path, ""); w.Code != 200 || strings.TrimSpace(w.Body.String()) != "[]" {
				t.Errorf("an empty log at %s = %d %q, want 200 []", path, w.Code, w.Body.String())
			}
			if w := send(h, "DELETE", path, ""); w.Code != 405 {
				t.Errorf("DELETE %s = %d, want 405", path, w.Code)
			}
			if w := send(none, "GET", path, ""); w.Code != 404 {
				t.Errorf("GET %s of a node without it = %d, want 404", path, w.Code)
			}
		}
	})
}

func TestClockAPI(t *testing.T) {
	t.Parallel()
	t.Run("the clock reads its time and scale, advances and scales", func(t *testing.T) {
		clk := &steered{now: noon, scale: 1}
		h := handler(secret, operator.Backend{Clock: clk})
		if w := send(h, "GET", "/admin/v1/clock", ""); w.Code != 200 ||
			strings.TrimSpace(w.Body.String()) != `{"now":"2026-03-04T12:00:00Z","scale":1}` {
			t.Errorf("GET clock = %d %s", w.Code, w.Body.String())
		}
		w := send(h, "POST", "/admin/v1/clock/advance", `{"by":"1m30s"}`)
		if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"now":"2026-03-04T12:01:30Z","scale":1}` ||
			!reflect.DeepEqual(clk.advanced, []time.Duration{90 * time.Second}) {
			t.Errorf("advance 1m30s = %d %s, advanced %v; want 200 and one 90 s step", w.Code, w.Body.String(), clk.advanced)
		}
		w = send(h, "POST", "/admin/v1/clock/scale", `{"scale":2.5}`)
		if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"now":"2026-03-04T12:01:30Z","scale":2.5}` ||
			!reflect.DeepEqual(clk.scaled, []float64{2.5}) {
			t.Errorf("scale 2.5 = %d %s, scaled %v; want 200 and one change to 2.5", w.Code, w.Body.String(), clk.scaled)
		}
	})
	// What each body must be is the parsers' table; here a refused body, or a clock that refuses, changes nothing.
	t.Run("a malformed or refused clock request changes nothing", func(t *testing.T) {
		clk := &steered{now: noon, scale: 1}
		h := handler(secret, operator.Backend{Clock: clk})
		for _, c := range []struct{ path, body string }{
			{"/admin/v1/clock/advance", `{"by":"-5s"}`}, {"/admin/v1/clock/scale", `{"scale":-1}`},
		} {
			if w := send(h, "POST", c.path, c.body); w.Code != 400 {
				t.Errorf("POST %s %.40q = %d, want 400", c.path, c.body, w.Code)
			}
		}
		if len(clk.advanced) != 0 || len(clk.scaled) != 0 {
			t.Errorf("refused requests reached the clock: advanced %v, scaled %v", clk.advanced, clk.scaled)
		}
		clk.refuse = true
		for path, body := range map[string]string{"/admin/v1/clock/advance": `{"by":"1s"}`,
			"/admin/v1/clock/scale": `{"scale":3}`} {
			if w := send(h, "POST", path, body); w.Code != 400 {
				t.Errorf("POST %s that the clock refuses = %d, want 400", path, w.Code)
			}
		}
		if w := send(h, "GET", "/admin/v1/clock/advance", ""); w.Code != 405 {
			t.Errorf("GET of advance = %d, want 405", w.Code)
		}
	})
}

func TestClockUnwritable(t *testing.T) {
	t.Parallel()
	clk := &steered{now: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC), scale: 1}
	h := handler(secret, operator.Backend{Clock: clk})
	if w := send(h, "GET", "/admin/v1/clock", ""); w.Code != 500 || w.Body.Len() != 0 {
		t.Errorf("GET of a clock past year 9999 = %d %q, want 500 and no body", w.Code, w.Body.String())
	}
	clk.now = time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)
	if w := send(h, "GET", "/admin/v1/clock", ""); w.Code != 200 ||
		strings.TrimSpace(w.Body.String()) != `{"now":"9999-12-31T23:59:59Z","scale":1}` {
		t.Errorf("GET of a clock in 9999 = %d %q, want 200 and its time", w.Code, w.Body.String())
	}
}

func TestSessionTimeoutAPI(t *testing.T) {
	t.Parallel()
	var set []time.Duration
	h := handler(secret, operator.Backend{SessionTimeout: func(d time.Duration) error {
		set = append(set, d)
		return nil
	}})
	t.Run("an override sets the unit's session timeout", func(t *testing.T) {
		set = nil
		if w := send(h, "PUT", "/admin/v1/controller/session-timeout", `{"seconds":45}`); w.Code != 204 ||
			!reflect.DeepEqual(set, []time.Duration{45 * time.Second}) {
			t.Errorf("PUT 45 s = %d, set %v; want 204 and one 45 s override", w.Code, set)
		}
	})
	t.Run("an override the parser refuses is refused, and reaches nothing", func(t *testing.T) {
		set = nil
		if w := send(h, "PUT", "/admin/v1/controller/session-timeout", `{"seconds":1.5}`); w.Code != 400 {
			t.Errorf("PUT of 1.5 s = %d, want 400", w.Code)
		}
		if w := send(h, "POST", "/admin/v1/controller/session-timeout", `{"seconds":45}`); w.Code != 405 {
			t.Errorf("POST of the override = %d, want 405", w.Code)
		}
		if len(set) != 0 {
			t.Errorf("refused overrides reached the controller: %v", set)
		}
	})
}

// routes is every operator route and method that does something, in an order in which each succeeds on one node.
var routes = []struct{ method, path, body string }{
	{"GET", "/admin/v1/status", ""},
	{"GET", "/admin/v1/requests", ""},
	{"GET", "/admin/v1/redfish-requests", ""},
	{"GET", "/admin/v1/ipmi-requests", ""},
	{"GET", "/admin/v1/clock", ""},
	{"GET", "/admin/v1/machine/power", ""},
	{"GET", "/admin/v1/machine", ""},
	{"GET", "/admin/v1/machine/changes", ""},
	{"GET", "/admin/v1/machine/structure", ""},
	{"GET", "/admin/v1/machine/presentation", ""},
	{"POST", graphqlAt, `{"query":"{machine {structureDigest}}"}`},
	{"GET", "/admin/v1/controller/clocks", ""},
	{"POST", "/admin/v1/clock/advance", `{"by":"1s"}`},
	{"POST", "/admin/v1/clock/scale", `{"scale":2}`},
	{"PUT", "/admin/v1/controller/session-timeout", `{"seconds":45}`},
	{"GET", "/admin/v1/protocol/faults", ""},
	{"POST", "/admin/v1/protocol/faults/add", `{"kind":"reset"}`},
	{"POST", "/admin/v1/protocol/faults/clear", `{"id":1}`},
	{"POST", "/admin/v1/pins/set", `{"controller":"bmc","path":"/r","pointer":"/A","value":1}`},
	{"POST", "/admin/v1/pins/clear", `{"controller":"bmc","path":"/r","pointer":"/A"}`},
	{"POST", "/admin/v1/machine/button", `{"computer":"host"}`},
	{"POST", "/admin/v1/machine/button-hold", `{"computer":"host"}`},
	{"POST", "/admin/v1/machine/reset-button", `{"computer":"host"}`},
	{"POST", "/admin/v1/machine/nmi-button", `{"computer":"host"}`},
	{"POST", "/admin/v1/machine/ac-loss", `{"feed":"feed-a"}`},
	{"POST", "/admin/v1/machine/ac-restore", `{"feed":"feed-a"}`},
	{"POST", "/admin/v1/machine/ac-cycle", `{"computer":"host"}`},
	{"POST", "/admin/v1/machine/reseat", `{"component":"gpu1"}`},
	{"POST", "/admin/v1/machine/replace", `{"component":"gpu1","serial":"S"}`},
	{"POST", "/admin/v1/machine/baseline", `{"again":true}`},
	{"GET", "/admin/v1/machine/identity", ""},
	{"PATCH", "/admin/v1/machine/identity", `{"parts":{"gpu1":{"serial":"S"}}}`},
	{"POST", "/admin/v1/machine/firmware", `{"component":"gpu1","firmware":"fw","slot":"pending","version":"2"}`},
	{"POST", "/admin/v1/machine/choose", `{"component":"card1","choice":"mode","slot":"pending","value":"Plain"}`},
	{"POST", "/admin/v1/machine/install",
		`{"computer":"host","images":[{"component":"disk","firmware":"os","version":"2"}]}`},
	{"POST", "/admin/v1/machine/hold", `{"signal":"gpu1.temp0","value":"1"}`},
	{"POST", "/admin/v1/machine/input", `{"signal":"psu1.load0","value":"1"}`},
	{"POST", "/admin/v1/machine/inputs", `{"inputs":[{"signal":"psu1.load0","value":"1"}]}`},
	{"POST", "/admin/v1/machine/release", `{"signal":"gpu1.temp0"}`},
	{"POST", "/admin/v1/machine/freeze", `{"signal":"gpu1.temp0"}`},
	{"POST", "/admin/v1/machine/offset", `{"signal":"gpu1.temp0","by":"1"}`},
	{"POST", "/admin/v1/machine/remove", `{"component":"gpu1"}`},
	{"POST", "/admin/v1/machine/misseat", `{"component":"gpu1"}`},
	{"POST", "/admin/v1/machine/link", `{"component":"gpu1","width":1}`},
	{"POST", "/admin/v1/machine/links", `{"links":[{"component":"gpu1","width":1}]}`},
	{"POST", "/admin/v1/machine/cable", `{"computer":"host","port":"eth0","out":true}`},
	{"POST", "/admin/v1/machine/condition", `{"component":"gpu1","health":"ok"}`},
	{"GET", "/admin/v1/alarms", ""},
	{"GET", "/admin/v1/alarms/hot", ""},
	{"POST", "/admin/v1/alarms/set", `{"name":"hot","when":{"key":"f:gpu1.absent"},"health":{"of":"gpu1","is":"critical"}}`},
	{"POST", "/admin/v1/alarms/clear", `{"name":"hot"}`},
	{"POST", "/admin/v1/alarms/enable", `{"name":"hot","enabled":true}`},
	{"POST", "/admin/v1/limits/set", `{"signal":"gpu1.temp0","limit":"upper-critical","number":"85"}`},
	{"POST", "/admin/v1/limits/clear", `{"signal":"gpu1.temp0"}`},
	{"POST", "/admin/v1/machine/host-fault", `{"computer":"host","fault":"settings-unconsumed"}`},
	{"POST", "/admin/v1/machine/host-clear", `{"computer":"host","fault":"settings-unconsumed"}`},
	{"POST", "/admin/v1/machine/os", `{"computer":"host","response":"honours"}`},
	{"POST", "/admin/v1/machine/console-write", `{"computer":"host","text":"x"}`},
	{"POST", "/admin/v1/machine/console", `{"computer":"host"}`},
	{"POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`},
	{"POST", "/admin/v1/controller/factory-default", `{"controller":"bmc"}`},
	{"POST", "/admin/v1/controller/lockdown", `{"controller":"bmc"}`},
	{"POST", "/admin/v1/controller/unlock", `{"controller":"bmc"}`},
	{"POST", "/admin/v1/controller/reports", `{"controller":"satellite","refresh":"stopped"}`},
	{"POST", "/admin/v1/controller/log", `{"controller":"bmc","log":"sel","entry":"note"}`},
	{"POST", "/admin/v1/controller/apply-fails", `{"controller":"bmc","message":"A.1.Failed"}`},
	{"POST", "/admin/v1/desync/arm", `{"controller":"bmc","effect":"boot-order"}`},
	{"POST", "/admin/v1/desync/clear", `{"id":1}`},
	{"POST", "/admin/v1/update/expect", `{"sha256":"` + strings.Repeat("ab", 32) + `","refuse":"x"}`},
	{"POST", "/admin/v1/update/expect/clear", `{"id":1}`},
	{"POST", "/admin/v1/update/refuse", `{"form":"bad-image"}`},
	{"POST", "/admin/v1/update/refuse/clear", `{"id":1}`},
	{"POST", "/admin/v1/update/stall", `{"phase":"verify"}`},
	{"POST", "/admin/v1/update/stall/clear", `{"id":1}`},
	{"GET", "/admin/v1/updates", ""},
	{"POST", "/admin/v1/attestation/arm", `{"part":"gpu1","symptom":"mismatch"}`},
	{"POST", "/admin/v1/attestation/clear", `{"part":"gpu1","symptom":"mismatch"}`},
	{"GET", "/admin/v1/attestation/root", ""},
	{"POST", "/admin/v1/surface/set", `{"controller":"bmc","surface":"redfish","state":"stuck","for":"1m"}`},
	{"POST", "/admin/v1/level", `{"bundle":"b2"}`},
	{"GET", "/admin/v1/schedule", ""},
	{"POST", "/admin/v1/schedule/add", `{"after":"1m","act":"clock-scale","body":{"scale":2}}`},
	{"POST", "/admin/v1/schedule/clear", `{"id":1}`},
	{"GET", "/admin/v1/snapshot", ""},
	{"POST", "/admin/v1/snapshot/take", `{"name":"a"}`},
	{"GET", "/admin/v1/snapshot/taken?name=a", ""},
	{"POST", "/admin/v1/restore", `{"format":1}`},
	{"POST", "/admin/v1/restore/check", `{"format":1}`},
}

// watched is a Backend that notes any call into it.
func watched(called *int) operator.Backend {
	return operator.Backend{
		Validity:       func() operator.Validity { *called++; return operator.Validity{} },
		Requests:       func() ([]controller.LogEntry, error) { *called++; return nil, nil },
		RedfishLog:     func() ([]controller.LogEntry, error) { *called++; return nil, nil },
		IPMILog:        func() ([]controller.IPMILogEntry, error) { *called++; return nil, nil },
		Clock:          &counted{steered: steered{now: noon, scale: 1}, called: called},
		SessionTimeout: func(time.Duration) error { *called++; return nil },
		Faults:         &noted{called: called},
		Pin:            func(pins.Pin) error { *called++; return nil },
		Unpin:          func(pins.Target) error { *called++; return nil },
		Act:            func(machine.Act) machine.Result { *called++; return machine.Result{Outcome: machine.Applied} },
		Alarms:         func(string) []bodies.Alarm { *called++; return []bodies.Alarm{{Name: "hot"}} },
		AlarmAct:       func(machine.Act) error { *called++; return nil },
		Replace:        func(machine.Replace, map[string]map[string]string) error { *called++; return nil },
		Console:        func(string) ([]byte, error) { *called++; return nil, nil },
		Controller:     func(string, operator.Call) error { *called++; return nil },
		Log:            func(string, string, string) error { *called++; return nil },
		ApplyFails:     func(string, string) error { *called++; return nil },
		Desync:         &tallied{called: called},
		Updates:        countingUpdates(called),
		Surfaces:       &surfacing{n: called},
		Snapshot:       func() ([]byte, error) { *called++; return []byte(`{}`), nil },
		Restore:        func([]byte) error { *called++; return nil },
		RestoreCheck:   func([]byte) error { *called++; return nil },
		Level:          func(string) error { *called++; return nil },
		Schedule:       &planned{called: called},
		Attestation:    &attested{called: called},
		Power:          func() []operator.ComputerPower { *called++; return nil },
		Machine:        func() bodies.MachineState { *called++; return bodies.MachineState{} },
		Changes:        func(uint64) bodies.MachineChanges { *called++; return bodies.MachineChanges{} },
		Ask: func(context.Context, string, string, map[string]any) (json.RawMessage, operator.Moment, error) {
			*called++
			return json.RawMessage(`{}`), operator.Moment{}, nil
		},
		Numbers:      func() nodeapi.Numbers { *called++; return nodeapi.Numbers{} },
		Renumber:     func(nodeapi.Numbers) (nodeapi.Numbers, error) { *called++; return nodeapi.Numbers{}, nil },
		Structure:    func() operator.MachineStructure { *called++; return operator.MachineStructure{} },
		Presentation: func() operator.MachinePresentation { *called++; return operator.MachinePresentation{} },
		Clocks:       func() []nodeapi.ControllerClock { *called++; return nil },
	}
}

// noted is a fault table that counts each call into it and holds nothing.
type noted struct{ called *int }

func (n *noted) Add(f fault.Fault) (fault.Listed, error) {
	*n.called++
	return fault.Listed{ID: 1, Fault: f}, nil
}
func (n *noted) List() []fault.Listed { *n.called++; return nil }
func (n *noted) Clear(int) error      { *n.called++; return nil }
func (n *noted) ClearAll()            { *n.called++ }

// tallied is a node's desync that counts each call into it and holds nothing.
type tallied struct{ called *int }

func (n *tallied) Arm(string, belief.Arm) (int, error) { *n.called++; return 1, nil }
func (n *tallied) Clear(int) error                     { *n.called++; return nil }
func (n *tallied) ClearAll()                           { *n.called++ }
func (n *tallied) Report() []belief.Report             { *n.called++; return nil }

// counting is a table of a node's updates that counts each call into it and holds nothing.
type counting[A any] struct{ called *int }

func (n counting[A]) Arm(A) (int, error) { *n.called++; return 1, nil }
func (n counting[A]) Clear(int) error    { *n.called++; return nil }
func (n counting[A]) ClearAll() error    { *n.called++; return nil }

// countingUpdates is a node's updates that count each call into them and hold nothing.
func countingUpdates(called *int) *operator.Updates {
	return &operator.Updates{Expected: counting[update.Expectation]{called},
		Refusals: counting[update.Arming]{called}, Stalls: counting[update.Stalling]{called},
		Report: func() update.Report { *called++; return update.Report{} },
		Counts: func() update.Counts { *called++; return update.Counts{} }}
}

// attested is a node's attestation that counts each arm and clear and gives a root it was built with.
type attested struct{ called *int }

func (n *attested) Arm(string, string) error   { *n.called++; return nil }
func (n *attested) Clear(string, string) error { *n.called++; return nil }
func (n *attested) Root() []byte               { return []byte("root") }

type counted struct {
	steered
	called *int
}

func (c *counted) Now() time.Time                { *c.called++; return c.steered.Now() }
func (c *counted) Scale() float64                { *c.called++; return c.steered.Scale() }
func (c *counted) Advance(d time.Duration) error { *c.called++; return c.steered.Advance(d) }
func (c *counted) SetScale(f float64) error      { *c.called++; return c.steered.SetScale(f) }

func TestOperatorAuth(t *testing.T) {
	t.Parallel()
	t.Run("every route answers with the token, and refuses without it before touching the node", func(t *testing.T) {
		var called int
		h := handler(secret, watched(&called))
		for _, r := range routes {
			if w := send(h, r.method, r.path, r.body); w.Code >= 300 {
				t.Errorf("%s %s with the token = %d, want success", r.method, r.path, w.Code)
			}
			for _, auth := range []string{"", "Bearer wrong", "Basic " + secret} {
				called = 0
				w := ask(h, r.method, r.path, auth)
				if w.Code != 401 || w.Header().Get("WWW-Authenticate") != "Bearer" || called != 0 {
					t.Errorf("%s %s with %q = %d, WWW-Authenticate %q, %d backend calls; want 401 Bearer and none",
						r.method, r.path, auth, w.Code, w.Header().Get("WWW-Authenticate"), called)
				}
			}
			if r.body == "" {
				continue
			}
			called = 0
			req := httptest.NewRequest(r.method, r.path, strings.NewReader(r.body))
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != 401 || called != 0 {
				t.Errorf("%s %s with a valid body and no token = %d, %d backend calls; want 401 and none", r.method, r.path,
					w.Code, called)
			}
		}
	})
}

// endless is a body that never ends, noting how much was read.
type endless struct{ n int }

func (e *endless) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = ' '
	}
	e.n += len(p)
	return len(p), nil
}

func TestOperatorBodies(t *testing.T) {
	t.Parallel()
	t.Run("a streamed body is read no further than its cap", func(t *testing.T) {
		for _, r := range routes {
			// TestBodyCaps has the caps of these.
			if r.body == "" || strings.HasPrefix(r.path, "/admin/v1/restore") || r.method == "PATCH" {
				continue
			}
			var called int
			h := handler(secret, watched(&called))
			body := &endless{}
			if w := sendFrom(h, r.method, r.path, body); w.Code != 413 || body.n > 64<<10 || called != 0 {
				t.Errorf("%s %s with an endless body = %d after reading %d bytes and %d calls, want 413 within 64 KiB",
					r.method, r.path, w.Code, body.n, called)
			}
		}
	})
	t.Run("a restore's body is read no further than its own cap, and one past it is refused whole", func(t *testing.T) {
		var called int
		h := handler(secret, watched(&called))
		body := &endless{}
		w := sendFrom(h, "POST", "/admin/v1/restore", body)
		limit := machine.MaxSnapshot + 16<<20
		if w.Code != 413 || body.n > limit+1<<20 || called != 0 {
			t.Errorf("an endless restore = %d after reading %d bytes and %d calls, want 413 within a MiB of %d", w.Code,
				body.n, called, limit)
		}
		over := `"` + strings.Repeat("x", limit-1) + `"`
		if w := send(h, "POST", "/admin/v1/restore", over); w.Code != 413 || called != 0 {
			t.Errorf("a restore of %d bytes = %d with %d calls, want 413 and none", len(over), w.Code, called)
		}
		at := `"` + strings.Repeat("x", limit-2) + `"`
		if w := send(h, "POST", "/admin/v1/restore", at); w.Code != 204 || called != 1 {
			t.Errorf("a restore of %d bytes = %d with %d calls, want it handed on", len(at), w.Code, called)
		}
	})
	t.Run("a route whose part of the node is missing is not found, and nothing fails", func(t *testing.T) {
		h := handler(secret, operator.Backend{})
		for _, r := range routes {
			if w := send(h, r.method, r.path, r.body); w.Code != 404 {
				t.Errorf("%s %s with no backend part = %d, want 404", r.method, r.path, w.Code)
			}
		}
	})
}

// table is a fault table with its own clock, behind the operator API.
func table(t *testing.T) (*fault.Table, *clock.Driven) {
	t.Helper()
	clk := clock.NewDriven(noon)
	fs, err := fault.New(clk, []byte("api"))
	if err != nil {
		t.Fatal(err)
	}
	return fs, clk
}

func TestFaultsAPI(t *testing.T) {
	t.Parallel()
	t.Run("faults are added, listed and cleared through their routes", func(t *testing.T) {
		fs, clk := table(t)
		h := handler(secret, operator.Backend{Faults: fs})
		if w := send(h, "GET", "/admin/v1/protocol/faults", ""); w.Code != 200 || strings.TrimSpace(w.Body.String()) != "[]" {
			t.Errorf("an empty table = %d %q, want 200 []", w.Code, w.Body.String())
		}
		clk.Advance(time.Minute)
		w := send(h, "POST", "/admin/v1/protocol/faults/add", `{"kind":"status","path":"/a","status":503,"count":2}`)
		const added = `{"id":1,"kind":"status","path":"/a","probability":1,"count":2,"status":503,"body":"error",` +
			`"added":"2026-03-04T12:01:00Z","applied":0,"holding":0}`
		if w.Code != 200 || strings.TrimSpace(w.Body.String()) != added {
			t.Errorf("adding = %d %s, want 200 %s", w.Code, w.Body.String(), added)
		}
		send(h, "POST", "/admin/v1/protocol/faults/add", `{"kind":"reset"}`)
		if l := fs.List(); len(l) != 2 || l[0].Fault.(https.Fault).Code != 503 ||
			l[1].Fault.(https.Fault).Kind != https.Reset {
			t.Fatalf("the table holds %+v, want the two faults added in order", l)
		}
		if w := send(h, "POST", "/admin/v1/protocol/faults/clear", `{"id":1}`); w.Code != 204 || len(fs.List()) != 1 {
			t.Errorf("clearing one = %d with %d left, want 204 and one", w.Code, len(fs.List()))
		}
		if w := send(h, "POST", "/admin/v1/protocol/faults/clear", `{"id":1}`); w.Code != 400 {
			t.Errorf("clearing it again = %d, want 400", w.Code)
		}
		if w := send(h, "POST", "/admin/v1/protocol/faults/add", `{"kind":"reset","count":-1}`); w.Code != 400 ||
			len(fs.List()) != 1 {
			t.Errorf("adding a bad fault = %d with %d listed, want 400 and the table unchanged", w.Code, len(fs.List()))
		}
		if w := send(h, "POST", "/admin/v1/protocol/faults/clear", `{"all":true}`); w.Code != 204 || len(fs.List()) != 0 {
			t.Errorf("clearing all = %d with %d left, want 204 and none", w.Code, len(fs.List()))
		}
		if w := send(h, "DELETE", "/admin/v1/protocol/faults", ""); w.Code != 405 {
			t.Errorf("another method = %d, want 405", w.Code)
		}
	})
}

const (
	guard      = time.Minute
	machineMax = machine.MaxSnapshot + 16<<20
)

// handler is operator.Handler over b with the guards a node gives it.
func handler(token string, b operator.Backend) http.Handler {
	b.ReadGuard, b.RestoreBytes = guard, machineMax
	return operator.Handler(bearing(token), b)
}

func TestMachineReads(t *testing.T) {
	t.Parallel()
	text := "on"
	var asked []uint64
	b := operator.Backend{
		Seed: "0a1b", ReadGuard: guard,
		Machine: func() bodies.MachineState {
			return bodies.MachineState{Now: noon, Life: 2, Seq: 7, StructureDigest: "ab", PresentationDigest: "cd",
				State: []bodies.MachineValue{
					{Key: "host.power", Value: &text}, {Key: "q:card.temp", Validity: "unpowered"}}}
		},
		Changes: func(after uint64) bodies.MachineChanges {
			asked = append(asked, after)
			return bodies.MachineChanges{Now: noon, Life: 2, Seq: 9, StructureDigest: "ab", PresentationDigest: "cd",
				Whole: true, More: true, Changes: []bodies.MachineChange{
					{Seq: 8, At: noon, MachineValue: bodies.MachineValue{Key: "host.power", Value: &text}},
					{Seq: 9, At: noon, MachineValue: bodies.MachineValue{Key: "f:card.absent"}, Gone: true}}}
		},
		Structure: func() operator.MachineStructure {
			return operator.MachineStructure{MachineState: bodies.MachineState{Now: noon, Life: 2, Seq: 7,
				StructureDigest: "ab", PresentationDigest: "cd"},
				Structure: operator.Structure{Links: []operator.StructureLink{{Component: "card", Width: 4}}}}
		},
		Presentation: func() operator.MachinePresentation {
			return operator.MachinePresentation{Life: 2, StructureDigest: "ab", PresentationDigest: "cd",
				Seq: 7, IPMI: []operator.IPMISensor{{Controller: "bmc", Sensor: 0, Key: "host.power"}},
				Numbers: []operator.MachineNumber{{Name: "serial", Owner: "node", OwnerKind: operator.OwnedByMachine, Value: "2",
					Baseline: new(""), Keys: []string{}, Places: []operator.NumberPlace{{Path: "/a", Pointer: "/b"}}}}}
		},
		Clocks: func() []nodeapi.ControllerClock {
			return []nodeapi.ControllerClock{{Controller: "bmc", Now: noon},
				{Controller: "satellite", Reason: nodeapi.ClockAbsent}}
		},
	}
	at, _ := json.Marshal(noon)
	reads := map[string]string{
		"machine": `{"now":` + string(at) + `,"life":2,"seq":7,` +
			`"structureDigest":"ab","presentationDigest":"cd","state":[{"key":"host.power","value":"on"},` +
			`{"key":"q:card.temp","validity":"unpowered"}]}`,
		"machine/changes?after=7": `{"now":` + string(at) + `,"life":2,"seq":9,` +
			`"structureDigest":"ab","presentationDigest":"cd","whole":true,"more":true,"seed":"0a1b","mark":"",` +
			`"changes":[{"seq":8,"at":` + string(at) + `,"key":"host.power","value":"on"},{"seq":9,"at":` +
			string(at) + `,"key":"f:card.absent","gone":true}],"runValidity":{}}`,
		"machine/structure": `{"now":` + string(at) + `,"life":2,"seq":7,"structureDigest":"ab","presentationDigest":"cd",` +
			`"state":[],"seed":"0a1b","structure":{"computers":[],"controllers":[],"components":[],` +
			`"links":[{"component":"card","width":4}],"power":[],"signals":[]}}`,
		"machine/presentation": `{"life":2,"seq":7,"structureDigest":"ab","presentationDigest":"cd","pci":[],"redfish":[],` +
			`"ipmi":[{"controller":"bmc","sensor":0,"key":"host.power"}],"baseline":{"frozen":false,"replaced":[]},` +
			`"numbers":[{"name":"serial","owner":"node","ownerKind":"machine","value":"2","baseline":"",` +
			`"keys":[],"places":[{"path":"/a","pointer":"/b"}]}]}`,
		"controller/clocks": `[{"controller":"bmc","now":` + string(at) + `},{"controller":"satellite","reason":"absent"}]`,
	}
	h := operator.Handler(bearing(secret), b)
	for path, want := range reads {
		if w := send(h, "GET", "/admin/v1/"+path, ""); w.Code != 200 || w.Body.String() != want+"\n" {
			t.Errorf("%s = %d %s, want 200 %s", path, w.Code, w.Body, want)
		}
	}
	for _, q := range []string{"after=-1", "after=x", "after=18446744073709551616"} {
		refusedAs(t, q, send(handler(secret, b), "GET", "/admin/v1/machine/changes?"+q, ""), 400)
	}
	h = operator.Handler(bearing(secret), operator.Backend{
		Machine: func() bodies.MachineState { return bodies.MachineState{} },
		Changes: func(after uint64) bodies.MachineChanges {
			asked = append(asked, after)
			return bodies.MachineChanges{}
		},
		Clocks: func() []nodeapi.ControllerClock { return nil }})
	for path, want := range map[string]string{"machine": `"state":[]`, "machine/changes": `"changes":[]`,
		"controller/clocks": `[]`} {
		if w := send(h, "GET", "/admin/v1/"+path, ""); !strings.Contains(w.Body.String(), want) {
			t.Errorf("%s of a node with none = %s, want %s", path, w.Body, want)
		}
	}
	if !slices.Equal(asked, []uint64{7, 0}) {
		t.Errorf("the changes were asked for after %v, want 7 and, with none given, 0, and none that was refused", asked)
	}
}

func TestMachinePower(t *testing.T) {
	read := func(t *testing.T, rows []operator.ComputerPower, want string) {
		t.Helper()
		b := operator.Backend{Power: func() []operator.ComputerPower { return rows }}
		w := send(operator.Handler(bearing(secret), b), "GET", "/admin/v1/machine/power", "")
		if w.Code != 200 || w.Body.String() != want {
			t.Errorf("the read = %d %q, want 200 %q", w.Code, w.Body.String(), want)
		}
	}
	t.Run("each computer is listed with its power", func(t *testing.T) {
		read(t, []operator.ComputerPower{{Computer: "a", Power: "powering-on"}, {Computer: "b", Power: "off"}},
			`[{"computer":"a","power":"powering-on"},{"computer":"b","power":"off"}]`+"\n")
	})
	t.Run("a node with no computer lists none", func(t *testing.T) { read(t, nil, "[]\n") })
}
