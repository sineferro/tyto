// SPDX-License-Identifier: BSD-3-Clause

package node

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

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/belief"
	"github.com/sineferro/tyto/emulated/forward"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/platform/answerer"
	"github.com/sineferro/tyto/view/https"
	surf "github.com/sineferro/tyto/view/life"
)

// hmcID is the id of the controller behind the BMC that a node can emulate.
const hmcID answerer.ID = "hmc"

const (
	linkStall  = 10 * time.Second // how long a linked controller may take nothing of what the firmware sends it
	askBound   = 30 * time.Second // one request relayed to an emulated controller, on the base clock
	askMaxBody = 8 << 20          // and the most its answer's body holds
	askConns   = 4                // and the most connections to its service at once
)

// ErrNoController is a node told to emulate a controller that its platform's topology does not list.
var ErrNoController = errors.New("node: the platform's topology lists no such controller")

// EmulationError is a controller that cannot be emulated, by its id, and why.
type EmulationError struct {
	Controller string
	Err        error
}

func (e *EmulationError) Error() string { return e.Err.Error() + ": " + e.Controller }

// Unwrap is why.
func (e *EmulationError) Unwrap() error { return e.Err }

// around carries out act with each emulated controller of the node, and the BMC, down across it where its power goes.
func (n *Node) around(cuts, cycles bool, act func() machine.Result) machine.Result {
	if n.behind == nil {
		return n.bmc.around(cuts, cycles, act)
	}
	return n.behind.around(cuts, cycles, func() machine.Result { return n.bmc.around(cuts, cycles, act) })
}

func (n *Node) closeHMC() {
	if n.behind != nil {
		n.behind.close()
	}
}

// emulatedOf is the emulated controller of id, nil for one that is simulated.
func (n *Node) emulatedOf(id answerer.ID) *emulatedBMC {
	if n.behind != nil && id == n.behind.id {
		return n.behind
	}
	if e, ok := n.bmc.(*emulatedBMC); ok && id == e.id {
		return e
	}
	return nil
}

// errPeerDown is a link's peer whose firmware does not answer, so that what its forward reaches is no service of the firmware's.
var errPeerDown = errors.New("node: the link's peer does not answer")

// linkPeers serve the links of the recipe r, each by the controller it goes to, on the linking controller's clock clk.
func (n *Node) linkPeers(r *platform.Recipe, clk clock.Clock) []func(context.Context, net.Conn) {
	var out []func(context.Context, net.Conn)
	for _, l := range r.Links {
		id, port := answerer.ID(l.To), l.Port
		out = append(out, func(ctx context.Context, c net.Conn) { n.serveLink(ctx, clk, id, port, c) })
	}
	return out
}

// serveLink takes a stream of a link to the controller id at port: untouched to where an emulated one forwards that port
// from while its firmware answers, else answered as the simulated one's own tree.
func (n *Node) serveLink(ctx context.Context, clk clock.Clock, id answerer.ID, port int, c net.Conn) {
	e := n.emulatedOf(id)
	if e == nil {
		https.ServeStream(ctx, clk, c, linkPeer{n, id}, linkStall)
		return
	}
	forward.Pipe(ctx, clk, c, func(ctx context.Context) (net.Conn, error) {
		if e.sf.Status().State != surf.Up {
			return nil, errPeerDown
		}
		far, err := e.c.Dial(ctx, port)
		if err == nil {
			linkSpliced(port)
		}
		return far, err
	}, linkStall)
}

// linkPeer is a simulated controller as the firmware at the other end of a link meets it, in the life the node is in.
type linkPeer struct {
	n  *Node
	id answerer.ID
}

// Do answers r through the life's door, as the BMC's own requests pass it. A controller that is down or not yet open, or
// that the node's life does not have, answers nothing. A panic in it is the life's crash, as one in the node's own Redfish
// service is.
func (p linkPeer) Do(ctx context.Context, r *controller.Request) (a controller.Answer) {
	n := p.n
	n.mu.Lock()
	l := n.life
	n.mu.Unlock()
	defer func() {
		if recover() != nil {
			n.crash(l, "redfish")
			a = controller.Answer{Unanswered: true}
		}
	}()
	if p.id == answerer.BMC {
		return hooked{l.ctl, n.index, l.door, n.current, l.surface, l.loads, n.clk}.Do(ctx, r)
	}
	rl, ok := l.relays[p.id]
	mo := n.modelNow()
	if !ok || mo == nil {
		return controller.Answer{Unanswered: true}
	}
	leave, in := l.door.enter(nil)
	if !in {
		return controller.Answer{Unanswered: true}
	}
	return hooked{index: n.index}.through(leave, func() controller.Answer {
		snap := mo.m.View()
		if !rl.Open(snap) {
			return controller.Answer{Unanswered: true}
		}
		linkAsked(r.Path)
		return rl.Relay(ctx, r, snap)
	})
}

// emulatedRelay is the BMC's way to a relayed controller that runs its own firmware: what the controller's simulated
// form would answer is asked of the firmware, and the rest of the relay, when it is open and what it says while it is
// not, is the simulated one's.
type emulatedRelay struct {
	*relay
	e *emulatedBMC
}

// Open is the simulated one's but for its being down: the firmware's own state stands for that.
func (r emulatedRelay) Open(snap machine.Instant) bool {
	return r.host == "" || machine.BootComplete(belief.Truth(snap), r.host, r.ready)
}

// Relay asks the firmware. The BMC's not-ready answer stands for a firmware that has not answered yet, is lost, or
// gives no whole answer.
func (r emulatedRelay) Relay(ctx context.Context, req *controller.Request, snap machine.Instant) controller.Answer {
	if r.e.sf.Status().State != surf.Up {
		return r.bmc.Shut(req.Path, snap)
	}
	a, err := r.e.askService(ctx, req)
	if err != nil {
		return r.bmc.Shut(req.Path, snap)
	}
	return a
}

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

// askService sends req to the firmware's service and gives its answer, over a connection kept from an earlier one where one
// is idle.
func (e *emulatedBMC) askService(ctx context.Context, req *controller.Request) (controller.Answer, error) {
	idem := req.Method == http.MethodGet || req.Method == http.MethodHead
	out := &wire.Request{Method: req.Method, Target: req.Path, Proto: "HTTP/1.1", Once: !idem}
	if req.RawQuery != "" {
		out.Target += "?" + req.RawQuery
	}
	out.Headers = endToEnd(req.Header, notPassed...)
	if e.user != "" {
		login := base64.StdEncoding.EncodeToString([]byte(e.user + ":" + e.password))
		out.Headers = append(out.Headers, wire.Header{Name: "Authorization", Value: "Basic " + login})
	}
	out.Body, out.Length = bytes.NewReader(req.Body), int64(len(req.Body))
	if req.Stream != nil {
		out.Body, out.Length = req.Stream, req.Length
	}
	if out.Length > 0 {
		out.Headers = append(out.Headers, wire.Header{Name: "Content-Length", Value: strconv.FormatInt(out.Length, 10)})
	}
	ctx, client, err := e.asks.take(ctx, e.client)
	if err != nil {
		return controller.Answer{}, err
	}
	defer e.asks.give(client)
	if out.Once {
		_ = client.Close() // a write is never sent twice, so it never meets a kept connection the firmware may have dropped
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

// client is a new client of the firmware's service.
func (e *emulatedBMC) client() *wire.Client {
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
var errAskHeld = errors.New("node: the controller's power is being taken")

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
