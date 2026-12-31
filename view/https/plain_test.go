// SPDX-License-Identifier: BSD-3-Clause

package https

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/libhootl/testing/await"
	"github.com/sineferro/tyto/controller"
)

const stall = 10 * time.Second

func saying(_ context.Context, r *controller.Request) controller.Answer {
	if r.Path == "/gone" {
		return controller.Answer{Unanswered: true}
	}
	said := r.Method + " " + r.Path + " " + r.RawQuery + " " + string(r.Body)
	if r.Stream != nil {
		streamed, _ := io.ReadAll(r.Stream)
		said += fmt.Sprintf(" streamed %d %q", r.Length, streamed)
	}
	return controller.Answer{Status: http.StatusOK, Header: []wire.Header{{Name: "X-CaSe", Value: "kept"}}, Body: []byte(said)}
}

func TestServeStream(t *testing.T) {
	t.Run("requests in turn on one stream", func(t *testing.T) {
		serve := func(t *testing.T, sent string) string {
			t.Helper()
			near, far := net.Pipe()
			go func() {
				ServeStream(context.Background(), clock.NewDriven(time.Unix(0, 0)), far, saying, stall)
				far.Close()
			}()
			defer near.Close()
			if err := near.SetDeadline(time.Now().Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
			go func() { _, _ = io.WriteString(near, sent) }()
			got, err := io.ReadAll(near)
			if err != nil {
				t.Fatal(err)
			}
			return string(got)
		}
		got := serve(t, "GET /a?q=1 HTTP/1.1\r\nHost: h\r\n\r\nPOST /b HTTP/1.1\r\nContent-Length: 2\r\n\r\nhi"+
			"GET /c HTTP/1.1\r\nConnection: close\r\n\r\nGET /d HTTP/1.1\r\n\r\n")
		for _, want := range []string{"X-CaSe: kept", "GET /a q=1 ", `POST /b  hi streamed 2 "hi"`, "GET /c  "} {
			if !strings.Contains(got, want) {
				t.Errorf("the stream answered without %q: %q", want, got)
			}
		}
		if strings.Contains(got, "/d") {
			t.Errorf("a request after Connection: close was answered: %q", got)
		}
		got = serve(t, "POST /b HTTP/1.1\r\nExpect: 100-continue\r\nConnection: close\r\n"+
			"Content-Length: 2\r\n\r\nhi")
		if !strings.HasPrefix(got, "HTTP/1.1 100 Continue\r\n\r\nHTTP/1.1 200 ") {
			t.Errorf("a client that waits to send its body is answered %q, want 100 Continue and then the answer", got)
		}
		got = serve(t, "PATCH /b HTTP/1.1\r\nTransfer-Encoding: chunked\r\n\r\n0\r\n\r\nGET /a HTTP/1.1\r\n\r\n")
		if !strings.HasPrefix(got, "HTTP/1.1 411 Length Required\r\n") || strings.Count(got, "HTTP/1.1") != 1 {
			t.Errorf("a chunked write is answered %q, want 411 and the end of the stream", got)
		}
		for name, sent := range map[string]string{
			"bytes that are no request": "\x16\x03garbage\r\n\r\n",
			"no answer":                 "GET /gone HTTP/1.1\r\n\r\n",
			"a body over the cap":       "POST /b HTTP/1.1\r\nContent-Length: 999999999\r\n\r\n",
		} {
			if got := serve(t, sent); got != "" {
				t.Errorf("%s: answered %q, want the stream closed", name, got)
			}
		}
		t.Run("a peer that takes nothing of an answer for the stall bound has the stream closed", func(t *testing.T) {
			near, far := net.Pipe()
			defer near.Close()
			clk := clock.NewDriven(time.Unix(0, 0))
			done := make(chan struct{})
			go func() {
				defer close(done)
				ServeStream(context.Background(), clk, far, saying, stall)
			}()
			if _, err := io.WriteString(near, "GET /a HTTP/1.1\r\n\r\n"); err != nil {
				t.Fatal(err)
			}
			if err := clk.BlockUntil(1, time.Minute); err != nil {
				t.Fatal("no write was bounded:", err)
			}
			clk.Advance(stall)
			await.Within(t, done, "the end of the stream at its stalled write")
			if _, err := near.Write([]byte("x")); err == nil {
				t.Error("the stream is still open")
			}
		})
	})
}

// As TestNoBodyPastTheHead, over a stream.
func TestStreamNoBodyPastTheHead(t *testing.T) {
	var got strings.Builder
	streamAnswer(&got, http.MethodGet, controller.Answer{Status: http.StatusNotModified, Body: []byte(`{"error":1}`)})
	if want := "HTTP/1.1 304 Not Modified\r\n\r\n"; got.String() != want {
		t.Errorf("the stream holds %q, want %q", got.String(), want)
	}
}
