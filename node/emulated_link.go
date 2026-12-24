// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"context"
	"errors"
	"net"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/emulated/forward"
	"github.com/sineferro/tyto/view/https"
	surf "github.com/sineferro/tyto/view/life"
)

// linkStall is how long a linked controller may take nothing of what the firmware sends it.
const linkStall = 10 * time.Second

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
		https.ServeStream(ctx, clk, c, linkPeer{n, id}.Do, linkStall)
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
	l := n.lifeNow()
	defer caught(func() { n.crash(l, "redfish"); a = controller.Answer{Unanswered: true} })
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
