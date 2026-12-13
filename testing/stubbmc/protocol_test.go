// SPDX-License-Identifier: BSD-3-Clause

package stubbmc_test

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/testing/stubbmc"
)

func TestProtocolResponses(t *testing.T) {
	t.Parallel()
	t.Run("T-STUB-208", func(t *testing.T) {
		s, d := start(t, protocolScript())
		for path, want := range map[string]string{
			"/redfish/v1/Busy": "HTTP/1.1 503 Service Unavailable\r\nRetry-After: 120\r\nContent-Length: 0\r\n\r\n",
			"/redfish/v1/BusyUntil": "HTTP/1.1 503 Service Unavailable\r\nRetry-After: Wed, 21 Oct 2026 07:28:00 GMT\r\n" +
				"Content-Length: 0\r\n\r\n",
			"/redfish/v1/Throttled": "HTTP/1.1 429 Too Many Requests\r\nRetry-After: 5\r\nContent-Length: 0\r\n\r\n",
			"/redfish/v1/Html": "HTTP/1.1 500 Internal Server Error\r\nContent-Type: text/html\r\n" +
				"Content-Length: 16\r\n\r\n<html>err</html>",
			"/redfish/v1/Plain": "HTTP/1.1 400 Bad Request\r\nContent-Type: text/plain\r\nContent-Length: 3\r\n\r\nbad",
			"/redfish/v1/Empty": "HTTP/1.1 500 Internal Server Error\r\nContent-Length: 0\r\n\r\n",
			"/redfish/v1/Old": "HTTP/1.1 301 Moved Permanently\r\nLocation: /redfish/v1/Systems\r\n" +
				"Content-Length: 0\r\n\r\n",
		} {
			if got := rawExchange(t, s.Addr(), get(path)); string(got) != want {
				t.Errorf("GET %s = %q, want %q", path, got, want)
			}
		}

		const notModified = "HTTP/1.1 304 Not Modified\r\nETag: \"1\"\r\n\r\n"
		systems := mockupFile(t, "/redfish/v1/Systems")
		for _, c := range []struct {
			name    string
			headers []string
			matched bool
		}{
			{"both headers", []string{`If-None-Match: "1"`, "X-Probe: a"}, true},
			{"names in another case", []string{`if-none-match: "1"`, "x-probe: a"}, true},
			{"the match among duplicates", []string{`If-None-Match: "x"`, `If-None-Match: "1"`, "X-Probe: a"}, true},
			{"one header only", []string{`If-None-Match: "1"`}, false},
			{"a weak tag", []string{`If-None-Match: W/"1"`, "X-Probe: a"}, false},
			{"a value in another case", []string{`If-None-Match: "1"`, "X-Probe: A"}, false},
			{"a value that contains it", []string{`If-None-Match: "1"`, "X-Probe: ab"}, false},
		} {
			req := "GET /redfish/v1/Systems HTTP/1.1\r\nHost: stub\r\n" + strings.Join(c.headers, "\r\n") +
				"\r\nConnection: close\r\n\r\n"
			got := rawExchange(t, s.Addr(), req)
			if c.matched && string(got) != notModified {
				t.Errorf("%s: %q, want the 304", c.name, got)
			}
			if !c.matched && !bytes.HasSuffix(got, systems) {
				t.Errorf("%s: %q, want the tree's resource", c.name, got)
			}
		}

		probe := func(header string) string {
			_, body := exchange(t, s.Addr(),
				"GET /redfish/v1/Probe HTTP/1.1\r\nHost: stub\r\n"+header+"Connection: close\r\n\r\n")
			return string(body)
		}
		// Requests without the header do not count toward the header-matched ordinal.
		for i, c := range []struct{ header, want string }{
			{"", "probe"}, {"X-Probe: a\r\n", "probe"}, {"", "probe"}, {"X-Probe: a\r\n", "second"},
		} {
			if got := probe(c.header); got != c.want {
				t.Errorf("probe %d = %q, want %q", i+1, got, c.want)
			}
		}

		for i, want := range []int{202, 202, 200} {
			if code, _ := exchange(t, s.Addr(), get("/redfish/v1/TaskService/Tasks/1/Monitor")); code != want {
				t.Errorf("monitor poll %d = %d, want %d", i+1, code, want)
			}
		}

		c := dial(t, s.Addr())
		send(t, c, get("/redfish/v1/EventService/SSE"))
		want := "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\n\r\ndata: x\n\n"
		if got := readN(t, c, len(want)); got != want {
			t.Fatalf("stream head and first event = %q, want %q", got, want)
		}
		for range 3 {
			edge(t, d, c, time.Second, "data: x\n\n")
			quiet(t, c, "after one event") // one event per interval, not more
		}
	})
}

func TestUploads(t *testing.T) {
	t.Run("T-STUB-216", func(t *testing.T) {
		s, d := start(t, mockupScript())
		c := dial(t, s.Addr())
		send(t, c, "POST /redfish/v1/Systems HTTP/1.1\r\nHost: stub\r\n"+auth+
			"\r\nContent-Length: 8\r\nConnection: close\r\n\r\n")
		waitLog(t, s, 1)
		d.Advance(5 * time.Second)
		send(t, c, "abcd")
		halfway := func(l []stubbmc.Entry) bool { return l[0].BodyLen == 4 }
		if err := s.WaitLog(halfway, failsafe); err != nil {
			t.Fatalf("the first half was not logged while the client held the rest: %v", err)
		}
		if e := s.Log()[0]; !e.FirstByte.Equal(epoch.Add(5*time.Second)) || e.BodySHA256 != "" {
			t.Fatalf("mid-upload: FirstByte %v, BodySHA256 %q; want +5s and no hash yet", e.FirstByte, e.BodySHA256)
		}
		d.Advance(2 * time.Second)
		send(t, c, "efgh")
		sum := sha256.Sum256([]byte("abcdefgh"))
		done := func(l []stubbmc.Entry) bool { return l[0].BodySHA256 == hex.EncodeToString(sum[:]) }
		if err := s.WaitLog(done, failsafe); err != nil {
			t.Fatalf("the whole body was not logged with its hash: %v", err)
		}
		if e := s.Log()[0]; e.BodyLen != 8 || !e.FirstByte.Equal(epoch.Add(5*time.Second)) || !e.Arrived.Equal(epoch) {
			t.Fatalf("finished upload: BodyLen %d, FirstByte %v, Arrived %v; want 8, +5s and the epoch", e.BodyLen, e.FirstByte,
				e.Arrived)
		}
	})
}

func TestRequestBodies(t *testing.T) {
	s, _ := start(t, mockupScript())
	t.Run("Expect: 100-continue gets 100 Continue before the body", func(t *testing.T) {
		c := dial(t, s.Addr())
		send(t, c, "POST /redfish/v1/Systems HTTP/1.1\r\nHost: stub\r\n"+auth+
			"\r\nExpect: 100-continue\r\nContent-Length: 2\r\nConnection: close\r\n\r\n")
		br := bufio.NewReader(c)
		if got := readN(t, br, len("HTTP/1.1 100 Continue\r\n\r\n")); got != "HTTP/1.1 100 Continue\r\n\r\n" {
			t.Fatalf("before the body: %q", got)
		}
		send(t, c, "{}")
		if resp, err := http.ReadResponse(br, nil); err != nil || resp.StatusCode != 405 {
			t.Fatalf("after the body: %v, %v", resp, err)
		}
	})
	t.Run("a body cut short is answered with nothing", func(t *testing.T) {
		c := dial(t, s.Addr())
		send(t, c, "POST /redfish/v1/Systems HTTP/1.1\r\nHost: stub\r\n"+auth+"\r\nContent-Length: 8\r\n\r\nabcd")
		if err := c.CloseWrite(); err != nil {
			t.Fatal(err)
		}
		if b, err := io.ReadAll(c); err != nil || len(b) != 0 {
			t.Fatalf("after the client stopped sending: %q, %v; want the connection closed unanswered", b, err)
		}
	})
}

func TestWaitLog(t *testing.T) {
	s, _ := start(t, mockupScript())
	exchange(t, s.Addr(), get("/redfish/v1"))
	if err := s.WaitLog(func(l []stubbmc.Entry) bool { return len(l) == 2 }, 100*time.Millisecond); err == nil {
		t.Fatal("WaitLog on a condition that never holds returned nil, want a timeout")
	}
}
