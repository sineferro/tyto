// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"cmp"
	"context"
	"errors"
	"net"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/start/admission"
	"github.com/sineferro/roost/start/importer"
	"github.com/sineferro/tyto/ingest/recorded"
	"github.com/sineferro/tyto/ingest/replica"
	"github.com/sineferro/tyto/node/blueprint"
)

// Replicas are the nodes Bind binds of one configuration: how many, and the deployment their identities are drawn
// for.
type Replicas struct {
	Count      int
	First      int // the number of the first in the deployment, from 1; 0 is 1
	Deployment string
	Deployed   bool // the deployment was named, if only as empty
	// Stated are the numbers that the nodes start with, by the node's number, the part and the number's name, which is that of
	// the machine's key after the part's, as serial or mac.P1; or in place of the part the path of a resource, and the
	// number's name among blueprint.NumberNames. It needs a modelled node.
	Stated map[int]map[string]map[string]string
}

var (
	// ErrPort is a node whose port would pass the last.
	ErrPort = errors.New("node: no port for a node past the last")
	// ErrIdentities is a capture whose identities cannot be drawn apart for so many nodes.
	ErrIdentities = errors.New("node: the capture's identities cannot be drawn apart for so many nodes")
)

// Bind binds reps.Count nodes of the start r and cfg, the i-th on the addresses nth gives, each serving its own identity when
// there are several, a deployment was named or numbers are stated. A node that cannot be bound closes them all.
func Bind(r *admission.Resolved, cfg Config, reps Replicas, clk clock.Clock) ([]*Node, error) {
	if !made(r) {
		return nil, ErrConfig
	}
	first := max(reps.First, 1)
	var captured *recorded.Tree // which the nodes serve under their own identities; nil for one that serves it as it is
	var views []replica.View
	var bp *blueprint.Blueprint // of nodes that a number is stated of, or that have an identity of their own
	if drawn := reps.Count > 1 || reps.Deployed; drawn || len(reps.Stated) > 0 {
		captured = recorded.New(r.Store())
		cfg.blueprint = sync.OnceValues(func() (*blueprint.Blueprint, error) {
			return blueprint.Of(r, captured, writeClasses())
		})
		of := replica.Nodes{Deployment: reps.Deployment, Drawn: drawn, First: first, Count: reps.Count}
		var err error
		if r.Platform() != nil {
			if bp, err = cfg.blueprint(); err != nil {
				return nil, err
			}
			of.Parts = bp.Parts()
		}
		if of.Stated, err = statedNumbers(of, reps.Stated, bp, captured); err != nil {
			return nil, err
		}
		if views, err = replica.Draw(r.Store(), of); err != nil {
			return nil, ErrIdentities
		}
	}
	// Every replica's addresses are settled before any is bound, so a range past the last port fails the same way
	// whatever holds the first.
	cfgs := make([]Config, reps.Count)
	for i := range cfgs {
		c := cfg
		c.Index = first + i
		addrs := []struct {
			of string
			at *string
		}{{RedfishListener, &c.RedfishAddr}, {AdminListener, &c.Admin.Address}, {IPMIListener, &c.IPMIAddr}}
		if !wantsIPMI(r, cfg) {
			addrs = addrs[:2]
		}
		for _, a := range addrs {
			var err error
			if *a.at, err = nth(*a.at, i+1); errors.Is(err, ErrListen) {
				return nil, &ListenError{Listener: a.of}
			} else if err != nil {
				return nil, err
			}
		}
		if captured != nil {
			c.view, c.numbers = captured.Under(views[i].Store), views[i].Numbers
			if c.resources = resourcesOf(reps.Stated[c.Index]); len(c.resources) > 0 {
				c.view = bp.With(c.view, c.numbers)
			}
		}
		cfgs[i] = c
	}
	nodes, err := built(r, cfgs, clk)
	for _, n := range nodes {
		if err == nil {
			if n != nodes[0] {
				n.first = nodes[0]
			}
			err = ofStated(n.index, n.open(clk))
		}
	}
	if err != nil {
		for _, n := range nodes {
			n.Close()
		}
		return nil, err
	}
	return nodes, nil
}

// built are the nodes of cfgs that could be built, side by side as each is work for a processor alone, and the error of the
// first that could not.
func built(r *admission.Resolved, cfgs []Config, clk clock.Clock) ([]*Node, error) {
	nodes, errs := make([]*Node, len(cfgs)), make([]error, len(cfgs))
	slots := make(chan struct{}, runtime.GOMAXPROCS(0))
	var wg sync.WaitGroup
	for i, c := range cfgs {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			nodes[i], errs[i] = unopened(r, c, clk)
		})
	}
	wg.Wait()
	nodes = slices.DeleteFunc(nodes, func(n *Node) bool { return n == nil })
	return nodes, cmp.Or(errs...)
}

// nth is the address of the i-th node, given the first's: the port i-1 past it, any free one for port 0, or for a unix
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
