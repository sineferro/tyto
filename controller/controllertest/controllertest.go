// SPDX-License-Identifier: BSD-3-Clause

package controllertest

import (
	"context"
	"slices"
	"sync"

	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/tyto/controller"
)

// Seen is one request as the controller received it, body read whole.
type Seen struct {
	Method, Path, RawQuery string
	Header                 []wire.Header
	Body                   []byte
}

// Controller is a scripted controller: it records every request and answers each by its script. Safe for
// concurrent use.
type Controller struct {
	Idle
	script func(context.Context, Seen) controller.Answer
	mu     sync.Mutex
	seen   []Seen
}

// New returns a controller answering by script, which must not be nil.
func New(script func(context.Context, Seen) controller.Answer) *Controller {
	return &Controller{script: script}
}

// Do records r and answers it by the script.
func (c *Controller) Do(ctx context.Context, r *controller.Request) controller.Answer {
	s := Seen{Method: r.Method, Path: r.Path, RawQuery: r.RawQuery, Header: slices.Clone(r.Header), Body: slices.Clone(r.Body)}
	c.mu.Lock()
	c.seen = append(c.seen, s)
	c.mu.Unlock()
	return c.script(ctx, s)
}

// Seen lists every request Do received, in order.
func (c *Controller) Seen() []Seen {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := slices.Clone(c.seen)
	for i := range out {
		out[i].Header, out[i].Body = slices.Clone(out[i].Header), slices.Clone(out[i].Body)
	}
	return out
}
