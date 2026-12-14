// SPDX-License-Identifier: BSD-3-Clause

package clients_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sineferro/tyto/scenario"
	"github.com/sineferro/tyto/testing/clients"
	"github.com/sineferro/tyto/testing/testkit"
)

// seen is one request as the stub took it.
type seen struct {
	method, path, token, ifMatch, ifNoneMatch, body string
}

// stub is a Redfish service reduced to what the replayer needs: a session per login, an ETag on each read, and an
// answer per path.
type stub struct {
	mu   sync.Mutex
	got  []seen
	logs int
}

func (s *stub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	s.got = append(s.got, seen{r.Method, r.URL.Path, r.Header.Get("X-Auth-Token"), r.Header.Get("If-Match"),
		r.Header.Get("If-None-Match"), string(body)})
	s.logs++
	n := s.logs
	s.mu.Unlock()
	switch {
	case r.Method == "POST" && r.URL.Path == "/redfish/v1/SessionService/Sessions":
		if strings.Contains(string(body), "wrong") {
			w.WriteHeader(401)
			return
		}
		w.Header().Set("X-Auth-Token", "tok-"+string(rune('a'+n%26)))
		w.Header().Set("Location", "/redfish/v1/SessionService/Sessions/s1")
		w.WriteHeader(201)
	case r.URL.Path == "/redfish/v1/short":
		w.Header().Set("Content-Length", "64")
		_, _ = w.Write([]byte(`{}`))
	case r.URL.Path == "/redfish/v1/big":
		_, _ = w.Write(bytes.Repeat([]byte("x"), 2<<20))
	case r.URL.Path == "/redfish/v1/gone":
		w.WriteHeader(404)
	case r.Method == "GET":
		w.Header().Set("ETag", `"etag-`+r.URL.Path+`"`)
		_, _ = w.Write([]byte(`{}`))
	case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/Accounts"):
		w.Header().Set("Location", "/redfish/v1/AccountService/Accounts/9")
		w.WriteHeader(201)
	case strings.Contains(string(body), "fail"):
		w.WriteHeader(500)
	case strings.Contains(string(body), "refuse"):
		w.WriteHeader(400)
	default:
		w.WriteHeader(204)
	}
}

func (s *stub) requests() []seen {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.got)
}

// against replays cmds on a stub of their own, returning the stub and what the replay gave.
func against(t *testing.T, cmds []clients.Command) (*stub, []clients.Result, error) {
	t.Helper()
	s := &stub{}
	srv := testkit.Unstarted(t, s)
	srv.StartTLS()
	t.Cleanup(srv.Close)
	res, err := clients.Replay(context.Background(), srv.Client(), srv.URL, cmds)
	return s, res, err
}

func TestReplay(t *testing.T) {
	admin := scenario.Login{User: "u", Password: "p"}
	t.Run("each command in its own session, with the consumers' conditional headers", func(t *testing.T) {
		cmds := []clients.Command{{Name: "one", Login: admin, Rows: []clients.Row{
			{Name: "read", Method: "GET", Path: "/redfish/v1/Systems/1"},
			{Name: "write", Method: "PATCH", Path: "/redfish/v1/Systems/1", Body: `{"A":1}`, Match: true, Want: scenario.OK},
			{Name: "action", Method: "POST", Path: "/redfish/v1/Systems/1/Actions/X", Body: `{}`, Match: true,
				MatchOf: "/redfish/v1/Systems/1", Want: scenario.OK},
			{Name: "helper", Method: "PATCH", Path: "/redfish/v1/Other", Body: `{"refuse":1}`, Want: scenario.Refused},
			{Name: "create", Method: "POST", Path: "/redfish/v1/AccountService/Accounts", Body: `{}`, Want: scenario.OK},
			{Name: "gone", Method: "GET", Path: "/redfish/v1/gone", Want: scenario.NotFound},
		}}, {Name: "two", Login: admin, Rows: []clients.Row{{Name: "read", Method: "GET", Path: "/redfish/v1"}}}}
		s, res, err := against(t, cmds)
		if err != nil {
			t.Fatal(err)
		}
		if len(res) != 7 {
			t.Fatalf("%d results, want one per row: %+v", len(res), res)
		}
		for _, r := range res {
			if !r.OK {
				t.Errorf("%s/%s = %d, not of its outcome", r.Command, r.Row, r.Status)
			}
		}
		if res[4].Location != "/redfish/v1/AccountService/Accounts/9" {
			t.Errorf("the create's Location is %q", res[4].Location)
		}
		got := s.requests()
		var shape []string
		for _, g := range got {
			shape = append(shape, g.method+" "+g.path)
		}
		want := []string{"GET /redfish/v1/", "POST /redfish/v1/SessionService/Sessions", "GET /redfish/v1/Systems/1",
			"PATCH /redfish/v1/Systems/1", "POST /redfish/v1/Systems/1/Actions/X", "PATCH /redfish/v1/Other",
			"POST /redfish/v1/AccountService/Accounts", "GET /redfish/v1/gone",
			"DELETE /redfish/v1/SessionService/Sessions/s1",
			"GET /redfish/v1/", "POST /redfish/v1/SessionService/Sessions", "GET /redfish/v1",
			"DELETE /redfish/v1/SessionService/Sessions/s1"}
		if !slices.Equal(shape, want) {
			t.Fatalf("sent %q, want %q", shape, want)
		}
		if got[0].token != "" || got[2].token == "" || got[2].token != got[8].token || got[11].token == "" ||
			got[11].token == got[2].token {
			t.Errorf("tokens %q %q %q %q: want none before login, one per command", got[0].token, got[2].token,
				got[8].token, got[11].token)
		}
		for i, w := range map[int][2]string{2: {"", "1"}, 3: {`"etag-/redfish/v1/Systems/1"`, ""},
			4: {`"etag-/redfish/v1/Systems/1"`, ""}, 5: {"", "1"}, 6: {"", "1"}} {
			if got[i].ifMatch != w[0] || got[i].ifNoneMatch != w[1] {
				t.Errorf("%s %s: If-Match %q, If-None-Match %q; want %q, %q", got[i].method, got[i].path, got[i].ifMatch,
					got[i].ifNoneMatch, w[0], w[1])
			}
		}
		if got[3].body != `{"A":1}` {
			t.Errorf("the PATCH carried %q", got[3].body)
		}
	})
	t.Run("a DELETE carries the session's token and no conditional header", func(t *testing.T) {
		s, res, err := against(t, []clients.Command{{Name: "one",
			Login: admin, Rows: []clients.Row{{Name: "delete", Method: "DELETE", Path: "/redfish/v1/X", Want: scenario.OK}}}})
		if err != nil || len(res) != 1 || !res[0].OK {
			t.Fatalf("results %+v, %v", res, err)
		}
		if d := s.requests()[2]; d.method != "DELETE" || d.token == "" || d.ifMatch != "" || d.ifNoneMatch != "" {
			t.Errorf("the DELETE went as %+v", d)
		}
	})
	t.Run("an outcome the answer does not meet is marked", func(t *testing.T) {
		_, res, err := against(t, []clients.Command{{Name: "one",
			Login: admin, Rows: []clients.Row{
				{Name: "refused but done", Method: "PATCH", Path: "/redfish/v1/X", Body: `{}`, Want: scenario.Refused},
				{Name: "done but refused", Method: "PATCH", Path: "/redfish/v1/X", Body: `{"refuse":1}`, Want: scenario.OK},
				{Name: "found but gone", Method: "GET", Path: "/redfish/v1/gone"},
				{Name: "gone but refused", Method: "PATCH", Path: "/redfish/v1/X", Body: `{"refuse":1}`, Want: scenario.NotFound},
				{Name: "refused but failed", Method: "PATCH", Path: "/redfish/v1/X", Body: `{"fail":1}`, Want: scenario.Refused},
			}}})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range res {
			if r.OK {
				t.Errorf("%s = %d marked as its outcome", r.Row, r.Status)
			}
		}
	})
	t.Run("a refused login sends none of the command's rows", func(t *testing.T) {
		s, res, err := against(t, []clients.Command{{Name: "locked",
			Login: scenario.Login{User: "u", Password: "wrong"}, Rows: []clients.Row{{Name: "read", Method: "GET",
				Path: "/redfish/v1/Systems/1"}}}})
		if err != nil {
			t.Fatal(err)
		}
		if len(res) != 1 || res[0].Row != "login" || res[0].Status != 401 || res[0].OK {
			t.Errorf("results %+v, want only the refused login", res)
		}
		if got := s.requests(); len(got) != 2 {
			t.Errorf("sent %+v, want the root and the login only", got)
		}
	})
	t.Run("an If-Match with no read before it, or an answer over the cap or cut short, ends the replay", func(t *testing.T) {
		s := &stub{}
		srv := testkit.Unstarted(t, s)
		srv.StartTLS()
		defer srv.Close()
		const notRedfish = "clients: the node did not answer as a Redfish service"
		for name, c := range map[string]struct {
			row  clients.Row
			want string
		}{
			"no read": {clients.Row{Name: "w", Method: "PATCH", Path: "/redfish/v1/Never", Body: `{}`, Match: true},
				"clients: a row carries If-Match with no read of its resource before it"},
			"over cap": {clients.Row{Name: "big", Method: "GET", Path: "/redfish/v1/big"}, notRedfish},
			"unread":   {clients.Row{Name: "short", Method: "GET", Path: "/redfish/v1/short"}, notRedfish},
		} {
			before := len(s.requests())
			if _, err := clients.Replay(context.Background(), srv.Client(), srv.URL, []clients.Command{{Name: name,
				Login: admin, Rows: []clients.Row{c.row}}}); err == nil || err.Error() != c.want {
				t.Errorf("%s: error %v, want %q", name, err, c.want)
			}
			if got := s.requests(); got[len(got)-1].method != "DELETE" || len(got) == before {
				t.Errorf("%s: the session was not logged out: %+v", name, got[before:])
			}
		}
	})
}
