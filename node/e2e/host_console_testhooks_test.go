// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks && linux

package e2e_test

import (
	"context"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/libhootl/net/rmcp"
	"github.com/sineferro/libhootl/net/rmcp/rmcptest"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/machine"
)

const (
	cpuInit = "PrimaryProcessorInitializationStarted"
	memInit = "MemoryInitializationStarted"
)

// sentAtOnce has serial over LAN of the counted machine send each character as it comes, and not wait on the node's clock.
func sentAtOnce() machines.Change {
	return machines.Replace("platforms/counted/controllers/bmc/L1.yaml", "sendThreshold: 96", "sendThreshold: 1")
}

// serial is a console over LAN, and the text it has shown.
type serial struct {
	t     *testing.T
	ctx   context.Context
	p     *rmcptest.SOL
	shown string
}

// openSerial logs in over IPMI and activates serial over LAN, which then stays open.
func (h *hosted) openSerial() *serial {
	h.t.Helper()
	at := h.n.IPMIAddr()
	conn, err := net.Dial(at.Network(), at.String())
	testkit.Must(h.t, err)
	c := rmcptest.New(conn, clock.NewDriven(time.Unix(0, 0)), []byte("console"))
	h.t.Cleanup(func() { c.Close() })
	ctx, cancel := context.WithTimeout(h.t.Context(), 4*failsafe)
	h.t.Cleanup(cancel)
	suite, _ := rmcp.LookupSuite(17)
	s, err := c.Login(ctx, rmcptest.Login{Suite: suite, Role: 0x15, User: h.account.UserName, Password: h.account.Password})
	testkit.Must(h.t, err)
	_, err = s.SetPrivilege(ctx, ipmi.PrivilegeOperator)
	testkit.Must(h.t, err)
	p, err := s.Activate(ctx)
	testkit.Must(h.t, err)
	return &serial{t: h.t, ctx: ctx, p: p}
}

// until reads the console until what it has shown holds text.
func (s *serial) until(text string) {
	s.t.Helper()
	for !strings.Contains(s.shown, text) {
		more, err := s.p.Read(s.ctx)
		if err != nil {
			s.t.Fatalf("the console showed %d characters and not %q: %v", len(s.shown), text, err)
		}
		s.shown += more
	}
}

// type types text at the console, and fails unless the host takes it.
func (s *serial) type_(text string) {
	s.t.Helper()
	if m, err := s.p.Type(s.ctx, text); err != nil || int(m.Accepted) != len(text) {
		s.t.Fatalf("typing %q: %d taken, %v", text, m.Accepted, err)
	}
}

// walked is the boot progress states the machine has shown, one after another.
func (h *hosted) walked() []string {
	var states []string
	batches, _, _ := h.n.Machine().Events(0)
	for _, b := range batches {
		for _, e := range b.Events {
			if e.Key == statekey.Region(hostComputer, statekey.BootProgress) &&
				(len(states) == 0 || states[len(states)-1] != e.Value.Text) {
				states = append(states, e.Value.Text)
			}
		}
	}
	return states
}

// issued waits until the VM has given the monitor n commands named name.
func (h *hosted) issued(name string, n int) {
	h.t.Helper()
	timeout := time.After(failsafe)
	for {
		got, more := h.head.sentCount(name)
		if got >= n {
			return
		}
		select {
		case <-more:
		case <-timeout:
			h.t.Fatalf("the VM gave the monitor %d of %d %s commands", got, n, name)
		}
	}
}

// A POST that hangs holds the guest stopped, before its firmware has handed over, until the hang is cleared; then the guest
// goes on and the boot completes. The boot progress walks the states. The host is booting, with the hang armed.
func (h *hosted) hangingBoot(t *testing.T, term *serial) {
	h.use(t)
	progress := func(state string) func(machine.Instant) bool { return reads(statekey.BootProgress, state) }
	was := h.console.firmware()
	h.settles("on")
	h.issued("stop", 1)
	h.pid()
	h.await("the POST at the state it hangs at", progress(memInit))
	if got := h.console.firmware(); got != was {
		t.Errorf("the firmware started %q while the POST hangs", got)
	}
	h.act("host-clear", `{"computer":"host","fault":"post-hang"}`)
	h.issued("cont", 2)
	term.until("@@guest ready")
	h.await("the boot complete at the handover", progress(complete))
	if got := h.walked(); !slices.Equal(got, []string{cpuInit, memInit, complete}) {
		t.Errorf("the boot progress walked %v", got)
	}
}

// The console over LAN, open across the power-on, shows the firmware's text and then the guest's, in order, and the guest
// answers what is typed at it.
func (h *hosted) consoleOverLAN(t *testing.T, term *serial) {
	h.use(t)
	term.until("BdsDxe: starting")
	term.until("@@guest ready")
	h.console.wait("ready")
	term.type_("nmi\n")
	term.until("@@guest nmi 0")
	h.console.wait("nmi") // the recording has the answer before whatever is typed next
	if at, ready, nmi := strings.Index(term.shown, "BdsDxe: starting"), strings.Index(term.shown, "@@guest ready"),
		strings.Index(term.shown, "@@guest nmi 0"); at < 0 || at > ready || ready > nmi {
		t.Errorf("the console showed the firmware at %d, the guest ready at %d and its answer at %d", at, ready, nmi)
	}
}
