// SPDX-License-Identifier: BSD-3-Clause

package roostrun

import (
	"context"
	"errors"
	"net"
	"slices"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/internal/rmcp"
	"github.com/sineferro/tyto/scenario"
	"github.com/sineferro/tyto/testing/ipmiclient"
)

// console is the remote console of a run's node at an address, which connects when it is first used. A run's consoles
// share a seed, as its nodes do, so that a run repeated sends the same bytes.
type console struct {
	at  net.Addr
	clk clock.Clock // which bounds the wait for a node that answers nothing at all
	// fenced tells silence by a ping's pong, which only a node that answers in the order of arrival allows: tyto's own node
	// does, an emulated BMC's firmware need not, and may answer the ping ahead of a slower command.
	fenced bool
	c      *ipmiclient.Client
}

var _ scenario.Console = (*console)(nil)

// lan is a session of a console.
type lan struct{ *ipmiclient.Session }

// byName asks in RAKP Message 1 for a user by the name alone, whatever the level.
const byName = 0x10

func (o *console) Open(ctx context.Context, l scenario.IPMILogin) (scenario.IPMISession, error) {
	if o.c == nil {
		conn, err := (&net.Dialer{}).DialContext(ctx, o.at.Network(), o.at.String())
		if err != nil {
			return nil, err
		}
		o.c = ipmiclient.New(conn, o.clk, []byte("roostrun-console"))
		// A reset takes the node down with the pong unsent.
		o.c.Fence, o.c.Prompt = o.fenced, o.fenced
	}
	s, err := o.c.Login(ctx, ipmiclient.Login{Suite: l.Suite, Role: rmcp.Role(byName | l.Level), User: l.User,
		Password: l.Password})
	if err != nil {
		return nil, judged(err)
	}
	if l.Level > ipmi.PrivilegeUser { // which a session starts at
		if _, err := s.SetPrivilege(ctx, l.Level); err != nil {
			scenario.HangUp(ctx, lan{s})
			return nil, judged(err)
		}
	}
	return lan{s}, nil
}

// What says that a login is refused: in its setup, a level, a user, a password or a suite that is not taken; and to Set
// Session Privilege Level, a level that the user or the channel does not have. The rest tell of the node, as a session table
// that is full does, or of a setup gone wrong.
var (
	refusals = []rmcp.Status{rmcp.StatusInvalidRole, rmcp.StatusUnauthorizedRole, rmcp.StatusInvalidNameLength,
		rmcp.StatusUnauthorizedName, rmcp.StatusInvalidCheckValue, rmcp.StatusInvalidAuthentication, rmcp.StatusInvalidIntegrity,
		rmcp.StatusInvalidConfidentiality, rmcp.StatusNoMatchingAuthentication, rmcp.StatusNoMatchingIntegrity,
		rmcp.StatusNoSuiteMatch}
	levelRefusals = []ipmiclient.CompletionError{0x80, 0x81}
)

// judged is the error of a login that failed as the scenario tells it.
func judged(err error) error {
	var status ipmiclient.StatusError
	var code ipmiclient.CompletionError
	switch {
	case errors.Is(err, rmcp.ErrIntegrity), // the node does not hold the password
		errors.As(err, &status) && slices.Contains(refusals, status.Status),
		errors.As(err, &code) && slices.Contains(levelRefusals, code):
		return scenario.ErrRefused
	case status.Status != rmcp.StatusOK, code != 0:
		return scenario.ErrUnopened
	}
	return err
}

func (s lan) Command(ctx context.Context, netFn, command uint8, data []byte) (uint8, []byte, error) {
	m, err := s.Session.Command(ctx, netFn, command, data...)
	if code := ipmiclient.CompletionError(m.Completion); code != 0 && errors.Is(err, code) {
		err = nil // the code is the answer
	}
	return m.Completion, m.Data, err
}

func (o *console) close() {
	if o.c != nil {
		_ = o.c.Close()
	}
}
