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
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/characterize/admission"
	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/node"
	"github.com/sineferro/tyto/testing/local"
)

func TestSlashedRoot(t *testing.T) {
	t.Parallel()
	// A capture that holds the service root only in its slash form answers both forms with it.
	const body = `{"@odata.id":"/redfish/v1/","Id":"RootService"}`
	table := local.TestRoost(t)
	s := importedAs(t, dumped(t, []answerer.Record{{Path: "/redfish/v1/", Status: 200, Body: []byte(body),
		Headers: []answerer.Header{{Name: "Content-Type", Value: "application/json; charset=UTF-8"},
			{Name: "Content-Length", Value: strconv.Itoa(len(body))}}}}), "plain", table)
	if res := s.Resources(); len(res) != 1 || res[0].Path != "/redfish/v1/" {
		t.Fatalf("the store keeps %d resources, want the slashed root alone", len(res))
	}
	r := replaying(t, s, table)
	for _, p := range []string{"/redfish/v1/", "/redfish/v1"} {
		if got := r.Fetch(t, "GET", p); got.Status != 200 || string(got.Body) != body {
			t.Errorf("GET %s = %d %q, want the captured root", p, got.Status, got.Body)
		}
	}
	if got := r.Fetch(t, "GET", "/redfish/v1/Absent"); got.Status != 404 {
		t.Errorf("GET under the root = %d, want 404", got.Status)
	}
}

func TestMalformedInput(t *testing.T) {
	t.Parallel()
	t.Run("T-REPLAY-212", func(t *testing.T) {
		n := replayNode(t, sessionCapture(300), clock.NewDriven(epoch), nil)
		for name, body := range map[string]string{
			"bad JSON":           `{"UserName":`,
			"a truncated object": loginJSON(nodeAdmin)[:20],
			"an oversized login": `{"UserName":"` + nodeAdmin.UserName + `","Password":"` + strings.Repeat("p", 512<<10) + `"}`,
		} {
			r := redfishDo(t, n, "POST", sessionsAt, body)
			if r.Status != nodeRules.Malformed.Status || r.Body != string(nodeRules.Malformed.Body) {
				t.Errorf("%s: session create = %d %q, want the malformed form", name, r.Status, r.Body)
			}
		}
		for name, req := range map[string]string{
			"a body over the cap": "POST " + sessionsAt + " HTTP/1.1\r\nContent-Length: 2000000\r\n\r\n",
			"invalid UTF-8 in the path": "GET /redfish/v1/\xff\xfe HTTP/1.1\r\nAuthorization: " + basicOf(nodeAdmin) +
				"\r\n\r\n",
			"a non-numeric length":       "POST " + sessionsAt + " HTTP/1.1\r\nContent-Length: abc\r\n\r\n",
			"a negative length":          "POST " + sessionsAt + " HTTP/1.1\r\nContent-Length: -1\r\n\r\n",
			"two lengths that disagree":  "POST " + sessionsAt + " HTTP/1.1\r\nContent-Length: 2\r\nContent-Length: 3\r\n\r\nab",
			"a list of lengths":          "POST " + sessionsAt + " HTTP/1.1\r\nContent-Length: 2, 3\r\n\r\nab",
			"a header line over 64 KiB":  "GET /redfish/v1 HTTP/1.1\r\nX-Big: " + strings.Repeat("b", 65<<10) + "\r\n\r\n",
			"more than 256 headers":      "GET /redfish/v1 HTTP/1.1\r\n" + strings.Repeat("X-A: 1\r\n", 300) + "\r\n",
			"a head that never finishes": "GET /redfish/v1 HTTP/1.1\r\nHost: x\r\n",
		} {
			c, br := raw(t, n)
			// The listener may close before it has read everything; that is one of the outcomes wanted.
			_, _ = io.WriteString(c, req)
			_ = c.CloseWrite()
			if status, closed := answerOrClose(t, c, br); !closed && (status < 400 || status >= 500) {
				t.Errorf("%s: answered %d, want a client error form or a closed connection", name, status)
			}
		}
		c, br := raw(t, n)
		truncated := "POST " + sessionsAt + " HTTP/1.1\r\nContent-Length: 100\r\n\r\n" + loginJSON(nodeAdmin)[:10]
		if _, err := io.WriteString(c, truncated); err != nil {
			t.Fatal(err)
		}
		testkit.Must(t, c.CloseWrite())
		if status, closed := answerOrClose(t, c, br); !closed && status != nodeRules.Malformed.Status {
			t.Errorf("a truncated body: answered %d, want the malformed form or a closed connection", status)
		}
		plain, err := net.Dial("tcp", n.RedfishAddr().String())
		testkit.Must(t, err)
		defer plain.Close()
		if _, err := plain.Write([]byte("\x16\x03\x01\x00\x05hello, not a handshake")); err != nil {
			t.Fatal(err)
		}
		if status, _ := answerOrClose(t, plain, bufio.NewReader(plain)); status != 0 {
			t.Errorf("a broken handshake was answered %d, want the connection closed", status)
		}
		token, _ := login(t, n)
		readsWith(t, n, "after the malformed input", token)
		if f, ok := statusBlock(t, n)["failures"]; ok && string(f) != "[]" {
			t.Errorf("run-validity failures %s, want none", f)
		}
	})
	t.Run("oversized Basic credentials get the unauthorised form, and the listener keeps serving", func(t *testing.T) {
		n := replayNode(t, sessionCapture(300), clock.NewDriven(epoch), nil)
		huge := "Basic " + base64.StdEncoding.EncodeToString([]byte(nodeAdmin.UserName+":"+strings.Repeat("p", 45<<10)))
		if r := redfishDo(t, n, "GET", systemsAt, "", "Authorization", huge); !isUnauthorized(r) {
			t.Errorf("a 60 KiB Basic value = %d %q, want the unauthorised form", r.Status, r.Body)
		}
		if r := redfishDo(t, n, "GET", systemsAt, "", "Authorization", basicOf(nodeAdmin)); r.Status != 200 {
			t.Errorf("then good Basic credentials = %d, want 200", r.Status)
		}
	})
}

func TestStalledCreates(t *testing.T) {
	t.Parallel()
	t.Run("creates stalled inside their bodies, as many as the cap, do not keep a real login out", func(t *testing.T) {
		n := replayNode(t, sessionCapture(300), clock.NewDriven(epoch), nil)
		for range nodeRules.Cap {
			c, _ := raw(t, n) // closed when the test ends, on every path
			part := "POST " + sessionsAt + " HTTP/1.1\r\nContent-Length: 100\r\n\r\n" + loginJSON(nodeAdmin)[:10]
			if _, err := io.WriteString(c, part); err != nil {
				t.Fatal(err)
			}
		}
		done := make(chan reply, 1)
		go func() {
			client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
			defer client.CloseIdleConnections()
			resp, err := client.Post("https://"+n.RedfishAddr().String()+sessionsAt, "application/json",
				strings.NewReader(loginJSON(nodeAdmin)))
			if err != nil {
				done <- reply{}
				return
			}
			defer resp.Body.Close()
			b, _ := io.ReadAll(resp.Body)
			done <- reply{Status: resp.StatusCode, Header: resp.Header, Body: string(b)}
		}()
		select {
		case r := <-done:
			if r.Status != 201 {
				t.Fatalf("a real login beside stalled creates = %d %q, want 201", r.Status, r.Body)
			}
		case <-time.After(failsafe):
			t.Fatal("a real login waited on creates stalled inside their bodies")
		}
		code, body := adminSend(t, n, "GET", "/admin/v1/requests", "")
		var rows []logRow
		if err := json.Unmarshal([]byte(body), &rows); code != 200 || err != nil || len(rows) != 1 ||
			rows[0].Method != "POST" || rows[0].Status != 201 {
			t.Errorf("the request log = %d %q, want only the real login: a part body never arrives", code, body)
		}
	})
}

func TestListenerLimits(t *testing.T) {
	t.Parallel()
	// held opens n connections that each complete a request, so they count against the cap.
	held := func(t *testing.T, n *node.Node, count int) {
		t.Helper()
		for range count {
			c, br := raw(t, n)
			if _, err := io.WriteString(c, "GET /redfish/v1 HTTP/1.1\r\n\r\n"); err != nil {
				t.Fatal(err)
			}
			if status, closed := answerOrClose(t, c, br); closed || status != 200 {
				t.Fatalf("a connection under the cap: %d, closed %v; want 200", status, closed)
			}
			for {
				line, err := br.ReadString('\n')
				testkit.Must(t, err)
				if line == "\r\n" {
					break
				}
			}
		}
	}
	refusedNext := func(t *testing.T, n *node.Node, what string) {
		t.Helper()
		over, err := net.Dial("tcp", n.RedfishAddr().String())
		testkit.Must(t, err)
		defer over.Close()
		testkit.Must(t, over.SetDeadline(time.Now().Add(failsafe)))
		if err := tls.Client(over, &tls.Config{InsecureSkipVerify: true}).Handshake(); err == nil {
			t.Errorf("%s: the connection past the cap completed its handshake, want it closed at once", what)
		}
	}
	t.Run("the connection cap comes from the profile", func(t *testing.T) {
		n := replayNode(t, sessionCapture(300), clock.NewDriven(epoch), func(p *profile.Profile) { p.Listener.Conns.V = 2 })
		held(t, n, 2)
		refusedNext(t, n, "a cap of 2")
	})
	t.Run("a profile with no connection cap takes 256", func(t *testing.T) {
		n := replayNode(t, sessionCapture(300), clock.NewDriven(epoch), nil)
		held(t, n, 256)
		refusedNext(t, n, "the default cap")
	})
	t.Run("negative limits are refused", func(t *testing.T) {
		for _, lim := range []profile.Listener{{Conns: profile.Value[int]{V: -1}},
			{Guard: profile.Value[time.Duration]{V: -time.Second}}} {
			cfg := rootCfg(t, testkit.Loopback())
			cfg.Capture = sessionStore(t, sessionCapture(300))
			cfg.Profiles = withRules(t, func(p *profile.Profile) { p.Listener = lim })
			n, err := cfg.New(t, clock.NewDriven(epoch))
			if refusalKind(err) != admission.KindLimits || n != nil {
				t.Errorf("New with limits %+v = %v, %v; want the refusal of a negative limit", lim, n, err)
			}
			if n != nil {
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				_ = n.Serve(ctx) // releases what New bound
			}
		}
	})
}

const levelSystem = "/redfish/v1/Systems/Self"

const levelNoPage = "/redfish/v1/NoSuchThing"

func TestBound(t *testing.T) {
	t.Parallel()
	t.Run("a modelled node gives the pointers its binding writes, with or without a trailing slash", func(t *testing.T) {
		s := servedMachine(t, machines.Named(t, "levels"), bundleStep{Bundle: "b1"}, epoch)
		got := s.r.n.BoundTo(levelSystem)
		if !slices.Contains(got, "/PowerState") || slices.Contains(got, "/Id") {
			t.Errorf("BoundTo(%q) = %v, want /PowerState, which the model writes, and not /Id, which the capture holds",
				levelSystem, got)
		}
		if slashed := s.r.n.BoundTo(levelSystem + "/"); !slices.Equal(slashed, got) {
			t.Errorf("Bound with a trailing slash = %v, without = %v", slashed, got)
		}
	})
	t.Run("a path the binding writes nothing at has none", func(t *testing.T) {
		s := servedMachine(t, machines.Named(t, "levels"), bundleStep{Bundle: "b1"}, epoch)
		if got := s.r.n.BoundTo(levelNoPage); len(got) != 0 {
			t.Errorf("Bound = %v, want none", got)
		}
	})
	t.Run("a node that replays binds nothing", func(t *testing.T) {
		n := replayNode(t, sessionCapture(300), clock.NewDriven(epoch), nil)
		if got := n.BoundTo("/redfish/v1"); got != nil {
			t.Errorf("Bound = %v, want nil", got)
		}
	})
}
