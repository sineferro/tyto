// SPDX-License-Identifier: BSD-3-Clause

package httpstream

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sineferro/roost/testing/testkit"
)

// A service of the user's own gets the guest's request as it was sent, by either kind of address, and the guest its answer.
func TestForward(t *testing.T) {
	for _, network := range []string{"unix", "tcp"} {
		addr := "127.0.0.1:0"
		if network == "unix" {
			addr = filepath.Join(testkit.SocketDir(t), "s")
		}
		l, err := net.Listen(network, addr)
		testkit.Must(t, err)
		srv := &httptest.Server{Listener: l, Config: &http.Server{Handler: http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				if r.URL.Path == "/cut" {
					_, _ = io.WriteString(w, "half")
					w.(http.Flusher).Flush()
					panic(http.ErrAbortHandler)
				}
				w.Header().Set("X-Token", r.Header.Get("X-Ask"))
				w.WriteHeader(http.StatusAccepted)
				_, _ = fmt.Fprint(w, r.Method, " ", r.Host, " ", r.URL, " ", string(b), " ", r.Header["X-Forwarded-For"])
				w.(http.Flusher).Flush() // which leaves the answer with no length
			})}}
		srv.Config.ErrorLog = nil
		srv.Start()
		t.Cleanup(srv.Close)

		g := dial(t, Forward(network, l.Addr().String()))
		for range 2 {
			g.send("PUT /latest/api/token?a=b HTTP/1.1\r\nHost: 169.254.169.254\r\nX-Ask: 21600\r\nContent-Length: 2\r\n\r\nhi")
			r, body := g.hear("PUT")
			if want := "PUT 169.254.169.254 /latest/api/token?a=b hi []"; r.StatusCode != 202 || body != want ||
				r.Header.Get("X-Token") != "21600" {
				t.Errorf("%s: %d %q %v, want %q", network, r.StatusCode, body, r.Header, want)
			}
		}
		g.send("GET /cut HTTP/1.1\r\nHost: x\r\n\r\n")
		if b, _ := io.ReadAll(g.rd); len(b) != 0 {
			t.Errorf("%s: an answer that was cut came as %q", network, b)
		}
		<-g.ended
	}
}

func TestForwardToNobody(t *testing.T) {
	g := dial(t, Forward("unix", filepath.Join(t.TempDir(), "absent")))
	g.send(wantsUser)
	if r, body := g.hear("GET"); r.StatusCode != 502 || strings.Contains(body, os.TempDir()) {
		t.Errorf("%d %q", r.StatusCode, body)
	}
	g.Close()
	<-g.ended
}
