// SPDX-License-Identifier: BSD-3-Clause

package stubbmc_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/testing/stubbmc"
)

// startSessions serves the sessions script with its session settings changed by edit.
func startSessions(t *testing.T, edit func(*stubbmc.Sessions)) (*stubbmc.Server, *clock.Driven) {
	t.Helper()
	sc := sessionsScript()
	edit(sc.Sessions)
	d := clock.NewDriven(epoch)
	return startScript(t, sc, d), d
}

func withToken(method, target, token string, extra ...string) string {
	h := "X-Auth-Token: " + token
	for _, e := range extra {
		h += "\r\n" + e
	}
	return request(method, target, h)
}

func members(t *testing.T, addr string) []string {
	t.Helper()
	code, body := exchange(t, addr, get(sessionColl))
	var coll struct {
		Members []struct {
			ID string `json:"@odata.id"`
		}
	}
	if code != 200 || json.Unmarshal(body, &coll) != nil {
		t.Fatalf("GET %s = %d %q", sessionColl, code, body)
	}
	var out []string
	for _, m := range coll.Members {
		out = append(out, m.ID)
	}
	return out
}

func status(t *testing.T, addr, req string) int {
	t.Helper()
	code, _ := exchange(t, addr, req)
	return code
}

func TestSessions(t *testing.T) {
	t.Parallel()
	t.Run("T-STUB-005", func(t *testing.T) {
		s, d := start(t, sessionsScript())
		token, location := login(t, s.Addr())
		for i := range 2 { // the second use is valid only if the first restarted the idle time
			d.Advance(30*time.Minute - time.Second)
			if code := status(t, s.Addr(), withToken("GET", "/redfish/v1/Systems", token)); code != 200 {
				t.Fatalf("use %d, just inside the idle timeout = %d, want 200", i+1, code)
			}
		}
		if n := d.Waiters(); n != 0 {
			t.Fatalf("%d timers pending; session expiry must arm none", n)
		}
		d.Advance(30 * time.Minute)
		if code := status(t, s.Addr(), withToken("GET", "/redfish/v1/Systems", token)); code != 401 {
			t.Fatalf("token idle for the whole timeout = %d, want 401", code)
		}
		if m := members(t, s.Addr()); len(m) != 0 {
			t.Fatalf("collection still lists %v; the expired %s should be gone", m, location)
		}
		if code := status(t, s.Addr(), request("DELETE", location, auth)); code != 404 {
			t.Fatalf("DELETE of the expired session = %d, want 404", code)
		}
	})

	t.Run("T-STUB-209", func(t *testing.T) {
		t.Run("credentials, cap, tokens, reads, delete ok", func(t *testing.T) {
			s, _ := start(t, sessionsScript())
			const refused = "HTTP/1.1 401 Unauthorized\r\nWWW-Authenticate: Basic realm=\"stubbmc\"\r\nContent-Length: 0\r\n\r\n"
			for name, req := range map[string]string{
				"wrong password":         create("admin", "wrong"),
				"wrong user":             create("root", "fake-pass"),
				"keys in another case":   createBody(`{"username":"admin","password":"fake-pass"}`),
				"a password left out":    createBody(`{"UserName":"admin"}`),
				"a body that isn't JSON": createBody(`UserName=admin`),
			} {
				if got := rawExchange(t, s.Addr(), req); string(got) != refused {
					t.Fatalf("create with a %s = %q, want %q", name, got, refused)
				}
			}
			if code, body := exchange(t, s.Addr(), create("admin", "fake-pass", "X-Script: refuse")); code != 401 ||
				string(body) != "scripted" {
				t.Fatalf("a create a rule matches = %d %q, want the rule's answer, not the service's", code, body)
			}

			doc := `{"@odata.id":"` + sessionColl + `/1","Id":"1","UserName":"admin"}`
			if got, want := rawExchange(t, s.Addr(), create("admin", "fake-pass")),
				"HTTP/1.1 201 Created\r\nX-Auth-Token: stub-session-token-1\r\nLocation: "+sessionColl+
					"/1\r\nContent-Type: application/json\r\nContent-Length: "+strconv.Itoa(len(doc))+"\r\n\r\n"+
					doc; string(got) != want {
				t.Fatalf("create = %q, want %q", got, want)
			}
			token, location := "stub-session-token-1", sessionColl+"/1"
			for name, c := range map[string]struct {
				req  string
				want int
			}{
				"a token in place of Basic": {withToken("GET", "/redfish/v1/Systems", token), 200},
				"a token beside bad Basic": {withToken("GET", "/redfish/v1/Systems", token, "Authorization: "+
					basic("admin", "wrong")), 200},
				"bad token beside good Basic": {withToken("GET", "/redfish/v1/Systems", "stub-session-token-99", auth), 200},
				"a token never issued":        {withToken("GET", "/redfish/v1/Systems", "stub-session-token-99"), 401},
				"a token of another form":     {withToken("GET", "/redfish/v1/Systems", "Bearer xyz"), 401},
				"the collection without auth": {request("GET", sessionColl, ""), 401},
				"a read of the session":       {withToken("GET", location, token), 200},
				"a read of an unknown one":    {request("GET", sessionColl+"/99", auth), 404},
				"a delete of an unknown one":  {request("DELETE", sessionColl+"/99", auth), 404},
			} {
				if code := status(t, s.Addr(), c.req); code != c.want {
					t.Errorf("%s = %d, want %d", name, code, c.want)
				}
			}
			for target, allow := range map[string]string{sessionColl: "GET, HEAD, POST", location: "GET, HEAD, DELETE"} {
				if got, want := rawExchange(t, s.Addr(), request("PATCH", target, auth)),
					"HTTP/1.1 405 Method Not Allowed\r\nAllow: "+allow+"\r\nContent-Length: 0\r\n\r\n"; string(got) != want {
					t.Errorf("PATCH of %s = %q, want %q", target, got, want)
				}
			}
			for _, target := range []string{sessionColl, location} {
				full := rawExchange(t, s.Addr(), get(target))
				head, _, _ := strings.Cut(string(full), "\r\n\r\n")
				if got := rawExchange(t, s.Addr(), request("HEAD", target, auth)); string(got) != head+"\r\n\r\n" {
					t.Errorf("HEAD %s = %q, want the GET head %q alone", target, got, head)
				}
			}
			if a, b := rawExchange(t, s.Addr(), get(sessionColl+"/")),
				rawExchange(t, s.Addr(), get(sessionColl)); !bytes.Equal(a, b) {
				t.Errorf("the collection with a trailing slash = %q, want the same as without %q", a, b)
			}
			_, body := exchange(t, s.Addr(), get(sessionColl))
			var keys map[string]json.RawMessage
			if json.Unmarshal(body, &keys) != nil || len(keys) != 2 || keys["@odata.id"] == nil || keys["Members"] == nil {
				t.Errorf("collection = %s, want exactly @odata.id and Members", body)
			}

			login(t, s.Addr())
			if got, want := rawExchange(t, s.Addr(), create("admin", "fake-pass")),
				"HTTP/1.1 503 Service Unavailable\r\nContent-Length: 4\r\n\r\nfull"; string(got) != want {
				t.Fatalf("create past the cap = %q, want the scripted refusal %q", got, want)
			}
			if code := status(t, s.Addr(), withToken("DELETE", location, token)); code != 204 {
				t.Fatalf("delete = %d, want 204", code)
			}
			if m := members(t, s.Addr()); len(m) != 1 || m[0] != sessionColl+"/2" {
				t.Fatalf("after deleting session 1, the collection lists %v", m)
			}
			if code := status(t, s.Addr(), withToken("GET", "/redfish/v1/Systems", token)); code != 401 {
				t.Fatalf("the deleted session's token = %d, want 401", code)
			}
			if token, _ := login(t, s.Addr()); token != "stub-session-token-3" {
				t.Fatalf("a create after the delete gave %q; the cap counts live sessions", token)
			}
		})
		t.Run("idle time", func(t *testing.T) {
			s, d := start(t, sessionsScript())
			token, _ := login(t, s.Addr())
			d.Advance(30*time.Minute - time.Second)
			beside := withToken("GET", "/redfish/v1/Systems", token, auth)
			if code := status(t, s.Addr(), beside); code != 200 {
				t.Fatalf("token beside Basic = %d", code)
			}
			d.Advance(30*time.Minute - time.Second)
			if code := status(t, s.Addr(), withToken("GET", "/redfish/v1/Systems", token)); code != 200 {
				t.Fatalf("token alone after a use beside Basic = %d, want 200: that use restarts the idle time", code)
			}

			// The create starts the idle time when its head arrives, not when its body does.
			c := dial(t, s.Addr())
			req := create("admin", "fake-pass")
			head, body, _ := strings.Cut(req, "\r\n\r\n")
			send(t, c, head+"\r\n\r\n")
			waitLog(t, s, 4)
			d.Advance(10 * time.Minute)
			send(t, c, body)
			resp, err := http.ReadResponse(bufio.NewReader(c), nil)
			if err != nil || resp.StatusCode != 201 {
				t.Fatalf("slow create: %v", err)
			}
			late := resp.Header.Get("X-Auth-Token")
			d.Advance(20 * time.Minute)
			if code := status(t, s.Addr(), withToken("GET", "/redfish/v1/Systems", late)); code != 401 {
				t.Fatalf("token idle for 30 minutes since its create arrived = %d, want 401", code)
			}
		})
		t.Run("no idle time, no expiry", func(t *testing.T) {
			s, d := startSessions(t, func(ss *stubbmc.Sessions) { ss.Idle = 0 })
			token, _ := login(t, s.Addr())
			d.Advance(1000 * time.Hour)
			if code := status(t, s.Addr(), withToken("GET", "/redfish/v1/Systems", token)); code != 200 {
				t.Fatalf("token with no idle time set, a driven 1000 hours later = %d, want 200", code)
			}
		})
		t.Run("absolute Location, delete fails", func(t *testing.T) {
			s, _ := startSessions(t, func(ss *stubbmc.Sessions) {
				ss.Location, ss.Delete = stubbmc.LocationAbsolute, stubbmc.DeleteFail
			})
			token, location := login(t, s.Addr())
			if want := "https://" + s.Addr() + sessionColl + "/1"; location != want {
				t.Fatalf("Location %q, want %q", location, want)
			}
			if code := status(t, s.Addr(), withToken("DELETE", sessionColl+"/1", token)); code != 500 {
				t.Fatalf("failing delete = %d, want 500", code)
			}
			if m := members(t, s.Addr()); len(m) != 1 {
				t.Fatalf("after a failed delete the collection lists %v, want the session kept", m)
			}
		})
		t.Run("delete hangs", func(t *testing.T) {
			s, _ := startSessions(t, func(ss *stubbmc.Sessions) { ss.Delete = stubbmc.DeleteHang })
			token, location := login(t, s.Addr())
			c := dial(t, s.Addr())
			send(t, c, withToken("DELETE", location, token))
			quiet(t, c, "a hanging delete")
		})
	})
}
