// SPDX-License-Identifier: BSD-3-Clause

package clients_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/scenario"
	"github.com/sineferro/tyto/testing/clients"
)

// asked is what a fake service was asked, in order, as "METHOD path".
type asked struct {
	mu    sync.Mutex
	lines []string
	auth  map[string]string // the Authorization and X-Auth-Token headers of each "METHOD path"
	body  map[string]string
	sent  int // what an endless body got out before its reader stopped
}

func (s *asked) has(line string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, l := range s.lines {
		if l == line {
			return true
		}
	}
	return false
}

func (s *asked) any() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.lines) > 0
}

// slot is the fake service's media slot, and read a read of its system as it is logged.
const (
	slot = "/redfish/v1/Managers/1/VirtualMedia/Slot1"
	read = "GET /redfish/v1/Systems/1"
)

// secret is what the fake service puts in its refusals, which no output of a client may quote.
const secret = "BMC-SAYS-SECRET-BYTES"

// service is a Redfish service reduced to a root, sessions, a system and a media slot. It takes the login user:pass, and
// answers every other path with 404 and its secret.
func fakeService(t *testing.T) (*httptest.Server, *asked) {
	t.Helper()
	s := &asked{auth: map[string]string{}, body: map[string]string{}}
	srv := testkit.Unstarted(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		line := r.Method + " " + strings.TrimSuffix(r.URL.Path, "/")
		b, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.lines = append(s.lines, line)
		s.auth[line] = r.Header.Get("Authorization") + "|" + r.Header.Get("X-Auth-Token")
		s.body[line] = string(b)
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		user, pass, basic := r.BasicAuth()
		ok := basic && user == "u" && pass == "p" || r.Header.Get("X-Auth-Token") == "tok"
		switch {
		case line == "GET /redfish/v1":
			_, _ = w.Write([]byte(`{"@odata.id":"/redfish/v1","Id":"RootService","RedfishVersion":"1.9.0",` +
				`"Links":{"Sessions":{"@odata.id":"/redfish/v1/SessionService/Sessions"}}}`))
		case line == "POST /redfish/v1/SessionService/Sessions":
			var in struct{ UserName, Password string }
			_ = json.Unmarshal(b, &in)
			if in.UserName != "u" || in.Password != "p" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"code":"x","message":"` + secret + `"}}`))
				return
			}
			w.Header().Set("X-Auth-Token", "tok")
			w.Header().Set("Location", "/redfish/v1/SessionService/Sessions/7")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"@odata.id":"/redfish/v1/SessionService/Sessions/7","Id":"7"}`))
		case line == "DELETE /redfish/v1/SessionService/Sessions/7":
			w.WriteHeader(http.StatusNoContent)
		case !ok:
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"code":"x","message":"` + secret + `"}}`))
		case line == "GET /redfish/v1/Systems/1":
			_, _ = w.Write([]byte(`{"@odata.id":"/redfish/v1/Systems/1","Id":"1","PowerState":"On","Actions":{` +
				`"#ComputerSystem.Reset":{"target":"/redfish/v1/Systems/1/Actions/ComputerSystem.Reset",` +
				`"ResetType@Redfish.AllowableValues":["On","ForceOff"]}}}`))
		case line == "POST /redfish/v1/Systems/1/Actions/ComputerSystem.Reset":
			w.WriteHeader(http.StatusNoContent)
		case line == "PATCH /redfish/v1/Systems/1":
			w.WriteHeader(http.StatusNoContent)
		case line == "GET "+slot:
			_, _ = w.Write([]byte(`{"@odata.id":"/redfish/v1/Managers/1/VirtualMedia/Slot1","Id":"Slot1","Actions":{` +
				`"#VirtualMedia.InsertMedia":{"target":"` + slot + `/Actions/VirtualMedia.InsertMedia"},` +
				`"#VirtualMedia.EjectMedia":{"target":"` + slot + `/Actions/VirtualMedia.EjectMedia"}}}`))
		case strings.HasPrefix(line, "POST "+slot+"/Actions/"):
			w.WriteHeader(http.StatusNoContent)
		case line == "GET /redfish/v1/big":
			_, _ = w.Write([]byte(strings.Repeat("x", 5<<20)))
		case line == "GET /redfish/v1/endless":
			chunk := []byte(strings.Repeat("x", 64<<10))
			for sent := 0; sent < 512<<20; sent += len(chunk) {
				if _, err := w.Write(chunk); err != nil {
					return
				}
				s.mu.Lock()
				s.sent = sent + len(chunk)
				s.mu.Unlock()
			}
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"x","message":"` + secret + `"}}`))
		}
	}))
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv, s
}

// callAs is a call to srv with the service's login, by auth.
func callAs(srv *httptest.Server, auth string) scenario.Call {
	return scenario.Call{Addr: hostOf(srv), Login: gofishLogin, Auth: auth}
}

func hostOf(srv *httptest.Server) string { return strings.TrimPrefix(srv.URL, "https://") }

var gofishLogin = scenario.Login{User: "u", Password: "p"}

func TestGofishAuthentication(t *testing.T) {
	var g clients.Gofish
	t.Run("basic sends the login on each request and opens no session", func(t *testing.T) {
		srv, s := fakeService(t)
		ran, err := g.Run(t.Context(), callAs(srv, "Basic"), "get", "/redfish/v1/Systems/1")
		if err != nil || ran.Exit != 0 || ran.Status != 0 {
			t.Fatalf("run %+v, %v", ran, err)
		}
		if !strings.HasPrefix(s.auth[read], "Basic ") || s.has("POST /redfish/v1/SessionService/Sessions") {
			t.Errorf("basic made %v with %q", s.lines, s.auth["GET /redfish/v1/Systems/1"])
		}
		if s.has("DELETE /redfish/v1/SessionService/Sessions/7") {
			t.Error("a client that opened no session closed one")
		}
	})
	t.Run("session opens a session, sends its token and closes it", func(t *testing.T) {
		srv, s := fakeService(t)
		ran, err := g.Run(t.Context(), callAs(srv, "Session"), "get", "/redfish/v1/Systems/1")
		if err != nil || ran.Exit != 0 {
			t.Fatalf("run %+v, %v", ran, err)
		}
		if got := s.auth["GET /redfish/v1/Systems/1"]; got != "|tok" {
			t.Errorf("the read carried %q, want the session's token alone", got)
		}
		if !s.has("DELETE /redfish/v1/SessionService/Sessions/7") {
			t.Errorf("the session was left open: %v", s.lines)
		}
	})
	t.Run("a token is sent as it is, opens no session and closes none", func(t *testing.T) {
		srv, s := fakeService(t)
		ran, err := g.Run(t.Context(), scenario.Call{Addr: hostOf(srv), Token: "tok"}, "get", "/redfish/v1/Systems/1")
		if err != nil || ran.Exit != 0 {
			t.Fatalf("run %+v, %v", ran, err)
		}
		if s.auth["GET /redfish/v1/Systems/1"] != "|tok" || s.has("POST /redfish/v1/SessionService/Sessions") ||
			s.has("DELETE /redfish/v1/SessionService/Sessions/7") {
			t.Errorf("a token made %v", s.lines)
		}
	})
	t.Run("a session is closed when the call after it fails", func(t *testing.T) {
		srv, s := fakeService(t)
		ran, err := g.Run(t.Context(), callAs(srv, "Session"), "get", "/redfish/v1/nothing")
		if err != nil || ran.Exit != 1 || ran.Status != http.StatusNotFound {
			t.Fatalf("run %+v, %v", ran, err)
		}
		if !s.has("DELETE /redfish/v1/SessionService/Sessions/7") {
			t.Errorf("the session was left open after a failed call: %v", s.lines)
		}
	})
}

// gofishRuns are calls of the client and how each ends, by exit and status.
var gofishRuns = []struct {
	name   string
	call   scenario.Call
	args   []string
	exit   int
	status int
}{
	{"a wrong login by basic is the service's 401", wrongLogin("Basic"), []string{"get", "/redfish/v1/Systems/1"}, 1, 401},
	{"a wrong login by session is the service's 401", wrongLogin("Session"), []string{"get", "/redfish/v1/Systems/1"}, 1, 401},
	{"a missing resource is its 404", basicLogin, []string{"get", "/redfish/v1/none"}, 1, 404},
	{"a refusal made before sending reports no status", basicLogin,
		[]string{"reset", "/redfish/v1/Systems/1", "FullPowerCycle"}, 1, 0},
	{"a call that works reports none", basicLogin, []string{"reset", "/redfish/v1/Systems/1", "ForceOff"}, 0, 0},
	{"a boot that works reports none", basicLogin, []string{"boot", "/redfish/v1/Systems/1", "Once", "Pxe", "UEFI"}, 0, 0},
	{"an insert that works reports none",
		withData(basicLogin, `{"Image":"http://x.example/a.iso","TransferProtocolType":"HTTP"}`), []string{"insert", slot}, 0, 0},
	{"an eject that works reports none", basicLogin, []string{"eject", slot}, 0, 0},
}

func wrongLogin(auth string) scenario.Call {
	return scenario.Call{Login: scenario.Login{User: "x", Password: "y"}, Auth: auth}
}

var basicLogin = scenario.Call{Login: gofishLogin, Auth: "Basic"}

// withData is c with the step's data.
func withData(c scenario.Call, data string) scenario.Call {
	c.Data = data
	return c
}

func TestGofishStatus(t *testing.T) {
	var g clients.Gofish
	srv, _ := fakeService(t)
	for _, c := range gofishRuns {
		t.Run(c.name, func(t *testing.T) {
			c.call.Addr = hostOf(srv)
			ran, err := g.Run(t.Context(), c.call, c.args...)
			if err != nil || ran.Exit != c.exit || ran.Status != c.status {
				t.Errorf("run %+v, %v; want exit %d, status %d", ran, err, c.exit, c.status)
			}
		})
	}
	t.Run("a reset type the system does not allow is never sent, and one it allows is", func(t *testing.T) {
		const reset = "POST /redfish/v1/Systems/1/Actions/ComputerSystem.Reset"
		srv, s := fakeService(t)
		call := callAs(srv, "Basic")
		if _, err := g.Run(t.Context(), call, "reset", "/redfish/v1/Systems/1", "FullPowerCycle"); err != nil || s.has(reset) {
			t.Errorf("a type the system does not allow was sent: %v, %v", s.lines, err)
		}
		_, err := g.Run(t.Context(), call, "reset", "/redfish/v1/Systems/1", "ForceOff")
		if err != nil || s.body[reset] != `{"ResetType":"ForceOff"}` {
			t.Errorf("the reset sent %q, %v", s.body[reset], err)
		}
	})
}

func TestGofishOutput(t *testing.T) {
	var g clients.Gofish
	srv, _ := fakeService(t)
	call := callAs(srv, "Basic")
	t.Run("a read prints the body", func(t *testing.T) {
		ran, err := g.Run(t.Context(), call, "get", "/redfish/v1/Systems/1")
		var body struct{ PowerState string }
		if err != nil || json.Unmarshal(ran.Out, &body) != nil || body.PowerState != "On" {
			t.Errorf("out %q, %v", ran.Out, err)
		}
	})
	t.Run("an act prints whether it was done", func(t *testing.T) {
		ran, err := g.Run(t.Context(), call, "reset", "/redfish/v1/Systems/1", "On")
		var out struct{ Ok *bool }
		if err != nil || json.Unmarshal(ran.Out, &out) != nil || out.Ok == nil || !*out.Ok {
			t.Errorf("out %q, %v", ran.Out, err)
		}
		ran, err = g.Run(t.Context(), call, "reset", "/redfish/v1/Systems/1", "Nonsense")
		out.Ok = nil
		if err != nil || json.Unmarshal(ran.Out, &out) != nil || out.Ok == nil || *out.Ok {
			t.Errorf("a refused act printed %q, %v", ran.Out, err)
		}
	})
	t.Run("a body past the cap is cut, and said to be", func(t *testing.T) {
		ran, err := g.Run(t.Context(), call, "get", "/redfish/v1/big")
		if err != nil || !ran.Cut || len(ran.Out) > 4<<20 || len(ran.Out) == 0 {
			t.Errorf("a 5 MiB body: %d bytes, cut %v, %v", len(ran.Out), ran.Cut, err)
		}
		small, err := g.Run(t.Context(), call, "get", "/redfish/v1/Systems/1")
		if err != nil || small.Cut {
			t.Errorf("a small body was cut: %v", err)
		}
	})
	t.Run("a body without end is not read without end", func(t *testing.T) {
		srv, s := fakeService(t)
		call := callAs(srv, "Basic")
		ran, err := g.Run(t.Context(), call, "get", "/redfish/v1/endless")
		srv.CloseClientConnections()
		s.mu.Lock()
		defer s.mu.Unlock()
		if err != nil || !ran.Cut || s.sent > 64<<20 {
			t.Errorf("cut %v, %d bytes taken from the service, %v", ran.Cut, s.sent, err)
		}
	})
	t.Run("what the service says in a refusal is never quoted", func(t *testing.T) {
		ran, err := g.Run(t.Context(), call, "get", "/redfish/v1/none")
		if err != nil || strings.Contains(string(ran.Out)+string(ran.Err), secret) {
			t.Errorf("a refusal was quoted: %q %q, %v", ran.Out, ran.Err, err)
		}
	})
}

func TestGofishActs(t *testing.T) {
	var g clients.Gofish
	srv, s := fakeService(t)
	call := callAs(srv, "Basic")
	t.Run("boot patches the system's boot", func(t *testing.T) {
		ran, err := g.Run(t.Context(), call, "boot", "/redfish/v1/Systems/1", "Once", "Pxe", "UEFI")
		if err != nil || ran.Exit != 0 {
			t.Fatalf("run %+v, %v", ran, err)
		}
		var got struct{ Boot map[string]string }
		_ = json.Unmarshal([]byte(s.body["PATCH /redfish/v1/Systems/1"]), &got)
		if got.Boot["BootSourceOverrideEnabled"] != "Once" || got.Boot["BootSourceOverrideTarget"] != "Pxe" ||
			got.Boot["BootSourceOverrideMode"] != "UEFI" {
			t.Errorf("the patch was %q", s.body["PATCH /redfish/v1/Systems/1"])
		}
	})
	t.Run("insert takes its image and protocol from the data", func(t *testing.T) {
		data := `{"Image":"http://x.example/a.iso","TransferProtocolType":"HTTP"}`
		ran, err := g.Run(t.Context(), withData(call, data), "insert", slot)
		if err != nil || ran.Exit != 0 {
			t.Fatalf("run %+v, %v", ran, err)
		}
		var got map[string]string
		_ = json.Unmarshal([]byte(s.body["POST "+slot+"/Actions/VirtualMedia.InsertMedia"]), &got)
		if got["Image"] != "http://x.example/a.iso" || got["TransferProtocolType"] != "HTTP" {
			t.Errorf("the insert was %q", s.body["POST "+slot+"/Actions/VirtualMedia.InsertMedia"])
		}
	})
	t.Run("eject posts the eject", func(t *testing.T) {
		ran, err := g.Run(t.Context(), call, "eject", slot)
		if err != nil || ran.Exit != 0 || !s.has("POST "+slot+"/Actions/VirtualMedia.EjectMedia") {
			t.Errorf("run %+v, %v: %v", ran, err, s.lines)
		}
	})
}

// unreadWords are data and arguments the client does not read.
var unreadWords = []struct {
	name, data string
	args       []string
}{
	{"no verb", "", nil},
	{"an unknown verb", "", []string{"frobnicate"}},
	{"a verb without its path", "", []string{"get"}},
	{"a verb with more than it takes", "", []string{"get", "/redfish/v1", "/redfish/v1"}},
	{"a reset without its type", "", []string{"reset", "/redfish/v1/Systems/1"}},
	{"data that is no JSON", "{", []string{"insert", slot}},
	{"data the verb does not take", "{}", []string{"get", "/redfish/v1"}},
	{"data that is no object", `"x"`, []string{"insert", slot}},
	{"data with a member of another type", `{"Image":5}`, []string{"insert", slot}},
	{"data with a member it does not read", `{"Imgae":"http://a/b"}`, []string{"insert", slot}},
	{"data followed by more", `{} {}`, []string{"insert", slot}},
	{"an insert without its data", "", []string{"insert", slot}},
	{"data among the arguments is no data", "", []string{"-d", `{"Image":"http://a/b"}`, "insert", slot}},
	{"another option", "", []string{"-x", "get", "/redfish/v1"}},
}

func TestGofishUsage(t *testing.T) {
	var g clients.Gofish
	srv, s := fakeService(t)
	login := callAs(srv, "Basic")
	get := []string{"get", "/redfish/v1"}
	type unrun struct {
		name string
		call scenario.Call
		args []string
	}
	cases := []unrun{
		{"no service", scenario.Call{Login: login.Login, Auth: "Basic"}, []string{"get", "/redfish/v1"}},
		{"neither a login nor a token", scenario.Call{Addr: login.Addr}, []string{"get", "/redfish/v1"}},
		{"an authentication that is none", scenario.Call{Addr: login.Addr, Login: login.Login, Auth: "Digest"}, get},
	}
	for _, w := range unreadWords {
		cases = append(cases, unrun{w.name, withData(login, w.data), w.args})
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if ran, err := g.Run(t.Context(), c.call, c.args...); err == nil {
				t.Errorf("run %+v, want an error", ran)
			}
		})
	}
	if s.any() {
		t.Errorf("a call that could not be run sent %v", s.lines)
	}
}

func TestGofishEnds(t *testing.T) {
	var g clients.Gofish
	srv, _ := fakeService(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if ran, err := g.Run(ctx, callAs(srv, "Basic"), "get", "/redfish/v1/Systems/1"); err == nil {
		t.Errorf("a run after its context ended: %+v", ran)
	}
}

// Whatever the words, they are read or refused, never both, and words that are read name a verb with the operands and data
// it takes.
func FuzzGofishWords(f *testing.F) {
	for _, r := range gofishRuns {
		f.Add(r.call.Data, strings.Join(r.args, "\x00"))
	}
	for _, w := range unreadWords {
		f.Add(w.data, strings.Join(w.args, "\x00"))
	}
	f.Fuzz(func(t *testing.T, raw, joined string) {
		verb, operands, data, err := clients.GofishWords(raw, strings.Split(joined, "\x00"))
		if err != nil {
			if verb != "" || operands != nil || data {
				t.Fatalf("refused words read as %q %q %v", verb, operands, data)
			}
			return
		}
		lo, hi, takes, ok := clients.GofishArity(verb)
		if !ok || len(operands) < lo || len(operands) > hi || data != takes {
			t.Fatalf("%q read as verb %q with %d operands and data %v", joined, verb, len(operands), data)
		}
	})
}
