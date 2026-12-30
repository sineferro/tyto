// SPDX-License-Identifier: BSD-3-Clause

package https

import (
	"bufio"
	"io"
	"slices"
	"testing"

	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/tyto/controller"
)

// Nothing frames a body that goes on, so its head states no length and says that the connection ends with it, as it does.
func TestFeedEndsItsConnection(t *testing.T) {
	feed := make(chan []byte, 1)
	feed <- []byte("event")
	close(feed)
	addr := started(t, &scripted{answer: controller.Answer{Status: 200, Body: []byte("open "), Feed: feed,
		Header: []wire.Header{{Name: "Content-Type", Value: "text/event-stream"}, {Name: "Content-Length", Value: "5"}}}})
	c := tlsDial(t, addr)
	br := bufio.NewReader(c)
	send(t, c, "GET /events HTTP/1.1\r\n\r\n")
	want := []string{"HTTP/1.1 200 OK", "Content-Type: text/event-stream", "Connection: close"}
	if head := headOnly(t, br); !slices.Equal(head, want) {
		t.Errorf("the head of a stream is %q, want %q", head, want)
	}
	if body, err := io.ReadAll(br); err != nil || string(body) != "open event" {
		t.Errorf("the stream is %q, %v, want its body and its event, and then its end", body, err)
	}
	c = tlsDial(t, addr)
	send(t, c, "HEAD /events HTTP/1.1\r\n\r\n")
	br = bufio.NewReader(c)
	if head := headOnly(t, br); !slices.Equal(head, want) {
		t.Errorf("the head of a stream to HEAD is %q, want %q", head, want)
	}
	if body, err := io.ReadAll(br); err != nil || len(body) != 0 {
		t.Errorf("HEAD of a stream sent %q, %v, want nothing after its head, and its end", body, err)
	}
}
