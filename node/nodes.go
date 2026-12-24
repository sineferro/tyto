// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"context"
	"errors"
	"net"
	"strconv"
	"strings"

	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/ingest/recorded"
	"github.com/sineferro/tyto/ingest/replica"
)

// Replicas are the nodes Bind binds of one configuration: how many, and the deployment their identities are drawn
// for.
type Replicas struct {
	Count      int
	Deployment string
	Deployed   bool // the deployment was named, if only as empty
}

var (
	// ErrPort is a node whose port would pass the last.
	ErrPort = errors.New("node: no port for a node past the last")
	// ErrIdentities is a capture whose identities cannot be drawn apart for so many nodes.
	ErrIdentities = errors.New("node: the capture's identities cannot be drawn apart for so many nodes")
)

// Bind binds reps.Count nodes of the start r and cfg, node i on the addresses nth gives, each serving its own identity when
// there are several or a deployment was named. A node that cannot be bound closes those before it.
func Bind(r *admission.Resolved, cfg Config, reps Replicas, clk clock.Clock) ([]*Node, error) {
	if !made(r) {
		return nil, ErrConfig
	}
	var views []recorded.Store
	if reps.Count > 1 || reps.Deployed {
		var err error
		if views, err = replica.Draw(r.Store(), reps.Deployment, reps.Count); err != nil {
			return nil, ErrIdentities
		}
	}
	// Every replica's addresses are settled before any is bound, so a range past the last port fails the same way
	// whatever holds the first.
	cfgs := make([]Config, reps.Count)
	for i := range cfgs {
		c := cfg
		c.Index = i + 1
		var err error
		if c.RedfishAddr, err = nth(cfg.RedfishAddr, c.Index); err == nil {
			c.AdminAddr, err = nth(cfg.AdminAddr, c.Index)
		}
		if err == nil && (servesIPMI(r) || cfg.Emulate != nil && cfg.IPMIAddr != "") {
			c.IPMIAddr, err = nth(cfg.IPMIAddr, c.Index)
		}
		if err != nil {
			return nil, err
		}
		if views != nil {
			c.view = views[i]
		}
		cfgs[i] = c
	}
	var nodes []*Node
	for _, c := range cfgs {
		n, err := New(r, c, clk)
		if err != nil {
			for _, n := range nodes {
				n.Close()
			}
			return nil, err
		}
		nodes = append(nodes, n)
	}
	return nodes, nil
}

// nth is the address of node i, given node 1's: the port i-1 past it, any free one for port 0, or for a unix
// socket the path with .i after it.
func nth(addr string, i int) (string, error) {
	if i == 1 {
		return addr, nil
	}
	if path, ok := strings.CutPrefix(addr, "unix:"); ok {
		return "unix:" + path + "." + strconv.Itoa(i), nil
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", ErrListen
	}
	p, err := strconv.Atoi(port)
	if err != nil || p < 0 || p > 65535 {
		return "", ErrListen
	}
	if p == 0 {
		return addr, nil
	}
	if p+i-1 > 65535 {
		return "", ErrPort
	}
	return net.JoinHostPort(host, strconv.Itoa(p+i-1)), nil
}

// ServeAll serves nodes until ctx ends. A node that cannot restart stops alone and the others serve on; any other
// end of a node's ends them all.
func ServeAll(ctx context.Context, nodes []*Node) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	served := make(chan error, len(nodes))
	for _, n := range nodes {
		go func() {
			err := n.Serve(ctx)
			if err != nil && !errors.Is(err, errRestart) {
				cancel()
			}
			served <- err
		}()
	}
	var errs []error
	for range nodes {
		errs = append(errs, <-served)
	}
	return errors.Join(errs...)
}

// Resources are the resources the node serves, under its own identity where it has one.
func (n *Node) Resources() []importer.Resource {
	return n.treeNow().Store().Resources()
}
