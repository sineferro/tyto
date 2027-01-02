// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"context"
	"log/slog"
	"time"

	"github.com/sineferro/libhootl/api/endpoint"
	"github.com/sineferro/tyto/operator"
)

// readGuard is how long a whole request, a restore's body included, may take to arrive: the limit of libhootl's httpserver.
const readGuard = time.Minute

// openAdmin opens the operator listener.
func (n *Node) openAdmin() (*endpoint.Server, error) {
	if n.first != nil {
		return n.first.admin.Beside(n.cfg.Admin.Address)
	}
	c := n.cfg.Admin
	c.PlainText = true
	if n.cfg.Log != nil {
		c.Log = slog.New(slog.NewTextHandler(n.cfg.Log, nil))
	}
	return endpoint.Open(c)
}

// serveAdmin serves the operator API until ctx ends and each of its calls has.
func (n *Node) serveAdmin(ctx context.Context) error { return n.admin.Serve(ctx, n.adminHandler()) }

// tokensNow are those that the operator API takes now.
func (n *Node) tokensNow() operator.Tokens {
	t := n.admin.Tokens()
	now := operator.Tokens{Admin: t.Admin()}
	if t.Readers != nil {
		now.Readers = t.Readers()
	}
	return now
}
