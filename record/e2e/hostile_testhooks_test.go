// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"bufio"
	"bytes"
	"io"
	"net"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/testing/hooks"
)

func TestDepartureLines(t *testing.T) {
	t.Run("a request that came whole before its client left is recorded, every time", func(t *testing.T) {
		lines := onFlush(t)
		r := newRig(t, script(), nil)
		const rounds = 50
		for range rounds {
			c := r.sent(get("/redfish/v1/", r.run.Addr()))
			c.Close()
		}
		for range rounds {
			lines.next(t)
		}
		tr, _ := r.stop()
		if len(tr.Lines) != rounds {
			t.Fatalf("%d lines for %d requests", len(tr.Lines), rounds)
		}
		for _, l := range tr.Lines {
			if l.Status != (trace.Status{Code: 200}) && l.Status != (trace.Status{Failure: trace.Timeout}) {
				t.Errorf("recorded with status %+v, want its answer or timeout", l.Status)
			}
		}
	})
}

func TestEarlyAnswer(t *testing.T) {
	t.Run("an answer begun before the body was whole ends the connection, and what the client sends once its head "+
		"is about to reach it is never read: the body recorded cut, the rest never sent", func(t *testing.T) {
		const sent, size = 40000, 100000
		rest := make(chan []byte, 1)
		h := newHostile(t, selfSigned(t), func(c net.Conn, br *bufio.Reader, _ int) {
			if _, err := io.CopyN(io.Discard, br, sent); err != nil {
				return
			}
			_, _ = io.WriteString(c, "HTTP/1.1 401 Unauthorized\r\nContent-Length: 4\r\n\r\nnope")
			b, _ := io.ReadAll(br)
			rest <- b
		})
		// As the answer's head is about to reach the client, the client sends the rest of the body and the next
		// request, and the answer goes on once that is written.
		heading, release := make(chan struct{}, 1), make(chan struct{})
		hooks.OnRecordStamp(func(_ int, stamp string) {
			if stamp == "answer" {
				heading <- struct{}{}
				<-release
			}
		})
		t.Cleanup(func() { hooks.OnRecordStamp(nil) })
		r := hostileRig(t, h)
		c := r.dial()
		head := "POST /up HTTP/1.1\r\nHost: " + r.run.Addr() + "\r\nContent-Length: 100000\r\n\r\n"
		send(t, c, head+strings.Repeat("a", sent))
		await(t, heading, "the answer's head")
		send(t, c, strings.Repeat("a", size-sent)+keptGet("/second", r.run.Addr()))
		close(release)
		if got := frameOne(t, bufio.NewReader(c), "POST"); !strings.HasPrefix(string(got), "HTTP/1.1 401") {
			t.Fatalf("the early answer %q", got)
		}
		closedOn(t, c, "the early answer")
		if b := await(t, rest, "the upstream connection to close"); len(b) != 0 {
			t.Errorf("%d bytes reached the upstream after its answer began, the next request among them %v", len(b),
				bytes.Contains(b, []byte("/second")))
		}
		tr := r.finish()
		if b := lineFor(t, tr, "POST", "/up").ReqBody; b == nil || b.Len != size || b.Stored != sent || !b.Truncated {
			t.Errorf("the upload's body %+v, want %d bytes stored of %d, cut", b, sent, size)
		}
	})
}
