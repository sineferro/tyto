// SPDX-License-Identifier: BSD-3-Clause

package board

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/tyto/controller"
	surf "github.com/sineferro/tyto/view/life"
)

const (
	askBound   = 30 * time.Second // one request relayed to an emulated controller, on the base clock
	askMaxBody = 8 << 20          // and the most its answer's body holds
	askConns   = 4                // and the most connections to its service at once
)

// errDown is a request of a firmware that has not answered yet, or answers no more.
var errDown = errors.New("board: the controller's firmware does not answer")

// hopByHop are the headers that are one hop's own, as every Proxy- one is.
var hopByHop = []string{"Connection", "Keep-Alive", "TE", "Trailer", "Upgrade"}

// notPassed are the lines of a request that are the client's login, which the BMC replaces with its own, or its framing,
// which is made anew.
var notPassed = []string{"Authorization", "X-Auth-Token", "Cookie", "Transfer-Encoding", "Content-Length", "Expect"}

// endToEnd is h without the headers of its hop, those its Connection lines name, and those of drop.
func endToEnd(h []wire.Header, drop ...string) []wire.Header {
	drop = slices.Concat(hopByHop, drop)
	for _, line := range h {
		if strings.EqualFold(line.Name, "Connection") {
			for name := range strings.SplitSeq(line.Value, ",") {
				drop = append(drop, strings.TrimSpace(name))
			}
		}
	}
	return slices.DeleteFunc(slices.Clone(h), func(line wire.Header) bool {
		const proxy = "Proxy-"
		if len(line.Name) >= len(proxy) && strings.EqualFold(line.Name[:len(proxy)], proxy) {
			return true
		}
		return slices.ContainsFunc(drop, func(name string) bool { return strings.EqualFold(line.Name, name) })
	})
}

// Relay sends req to the firmware's service in the BMC's name and gives its answer, over a connection kept from an earlier one
// where one is idle. It fails where the firmware does not answer, or gives no whole answer. Trailers are not passed on.
func (e *Controller) Relay(ctx context.Context, req *controller.Request) (controller.Answer, error) {
	if e.sf.Status().State != surf.Up {
		return controller.Answer{}, errDown
	}
	out := &wire.Request{Method: req.Method, Target: req.Path}
	if req.RawQuery != "" {
		out.Target += "?" + req.RawQuery
	}
	out.Headers = endToEnd(req.Header, notPassed...)
	if e.user != "" {
		login := base64.StdEncoding.EncodeToString([]byte(e.user + ":" + e.password))
		out.Headers = append(out.Headers, wire.Header{Name: "Authorization", Value: "Basic " + login})
	}
	ctx, client, err := e.asks.take(ctx, e.client)
	if err != nil {
		return controller.Answer{}, err
	}
	defer e.asks.give(client)
	if out.Body, err = bodyOf(ctx, req); err != nil {
		return controller.Answer{}, err
	}
	if len(out.Body) > 0 {
		out.Headers = append(out.Headers, wire.Header{Name: "Content-Length", Value: strconv.Itoa(len(out.Body))})
	}
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		_ = client.Close() // on a new connection a write is never sent twice, nor lost to one the firmware has dropped
	}
	var body bytes.Buffer
	resp, _, err := client.Do(ctx, out, func(_ *wire.Response, r io.Reader) error {
		_, err := io.Copy(&body, r)
		return err
	})
	if err != nil {
		return controller.Answer{}, err
	}
	return controller.Answer{Status: resp.Status, Header: endToEnd(resp.Headers), Body: body.Bytes()}, nil
}

// bodyOf is the body of req, a streamed one read whole. The end of ctx ends the read.
func bodyOf(ctx context.Context, req *controller.Request) ([]byte, error) {
	if req.Stream == nil {
		return req.Body, nil
	}
	if req.Abort != nil {
		defer context.AfterFunc(ctx, req.Abort)()
	}
	b, err := io.ReadAll(io.LimitReader(req.Stream, req.Length))
	if err == nil && int64(len(b)) < req.Length {
		err = io.ErrUnexpectedEOF
	}
	return b, err
}

// client is a new client of the firmware's service.
func (e *Controller) client() *wire.Client {
	dial := func(ctx context.Context, _, _ string) (net.Conn, error) { return e.c.Dial(ctx, 443) }
	return &wire.Client{Addr: e.c.Addr().String(), Dial: dial, Clock: e.clk, Timeout: askBound, MaxBody: askMaxBody,
		// The firmware's own certificate is what answers.
		TLS: &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}} //nolint:gosec // see above
}

// asker holds the clients of a firmware's service: at most askConns at once, the idle ones keeping their connections.
type asker struct {
	slots  chan struct{}
	mu     sync.Mutex
	idle   []*wire.Client
	taken  map[*wire.Client]context.CancelFunc // ends the request that each taken one carries
	held   bool                                // none is taken until the hold ends
	closed bool
}

func newAsker() asker {
	return asker{slots: make(chan struct{}, askConns), taken: map[*wire.Client]context.CancelFunc{}}
}

// errAskHeld is a request that came while the firmware's power was being taken.
var errAskHeld = errors.New("board: the controller's power is being taken")

// take is the client idle last, or a new one made by fresh, once fewer than askConns are taken, and the context of the
// request it is taken for, which ends with ctx and with the firmware it goes to.
func (a *asker) take(ctx context.Context, fresh func() *wire.Client) (context.Context, *wire.Client, error) {
	select {
	case a.slots <- struct{}{}:
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.held || a.closed {
		<-a.slots
		return nil, nil, errAskHeld
	}
	var c *wire.Client
	if k := len(a.idle); k > 0 {
		c, a.idle = a.idle[k-1], a.idle[:k-1]
	} else {
		c = fresh()
	}
	ctx, a.taken[c] = context.WithCancel(ctx)
	return ctx, c, nil
}

func (a *asker) give(c *wire.Client) {
	a.mu.Lock()
	a.taken[c]()
	delete(a.taken, c)
	if a.closed {
		_ = c.Close()
	} else {
		a.idle = append(a.idle, c)
	}
	a.mu.Unlock()
	<-a.slots
}

// drop ends the requests under way and closes the idle connections: they went to a firmware that has ended.
func (a *asker) drop() {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, end := range a.taken {
		end()
	}
	for _, c := range a.idle {
		_ = c.Close()
	}
	a.idle = nil
}

// hold drops what there is and takes no request until the returned func is called.
func (a *asker) hold() func() {
	set := func(held bool) {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.held = held
	}
	set(true)
	a.drop()
	return func() { set(false) }
}

// close drops what there is, and takes no request more.
func (a *asker) close() {
	a.mu.Lock()
	a.closed = true
	a.mu.Unlock()
	a.drop()
}
