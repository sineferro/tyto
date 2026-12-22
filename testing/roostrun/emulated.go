// SPDX-License-Identifier: BSD-3-Clause

package roostrun

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"os"
	"time"

	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/node"
	"github.com/sineferro/tyto/roost"
	"github.com/sineferro/tyto/scenario"
)

// Emulated has each node run its BMC from the firmware image Image in the emulator QEMU, as the emulation file of the
// machine's platform says: a machine whose platform has none is not applicable. A node's clock is real. Booting takes
// minutes, so the scenarios of a machine's bundle share one node. Each starts once the firmware answers its service root
// again, with no protocol fault and no scheduled act, and with the computer the BMC powers on or off as it was when the
// node was made, through the machine, and as the firmware's system says: a firmware that does not say so fails the
// scenario. What the machine and the firmware hold otherwise carries from one scenario to the next.
type Emulated struct {
	QEMU, Image string
	// User and Password are the firmware's own account, which a scenario's admin is.
	User, Password string
	// Roles are the firmware's paths, over those of the machine's family, which its capture's requires are judged on.
	Roles     map[string]string
	NoSandbox bool
	Ready     time.Duration // how long a boot may take; defaultReady where zero
	Log       io.Writer     // where a node writes what it logs; nil for nowhere
}

// defaultReady is past what an emulation file's own bound allows on a machine several times slower than a developer's.
const defaultReady = 10 * time.Minute

// readyPoll is how often a booting firmware is asked whether it answers: it tells of nothing that could be waited on.
const readyPoll = time.Second

// agreeWithin is how long the machine may take to come to rest before a scenario, and then the firmware to show the
// power of the machine's computer: it reads the machine's lines on its own schedule.
var agreeWithin = 2 * time.Minute

const (
	whyNoEmulation = "no emulation"
	whySchedules   = "schedule on an emulated node"
	whyNotReady    = whyRun + " (boot: not ready)"
	whyLost        = whyRun + " (boot: lost)"
	whyPowerNot    = whyRun + " (start: power not taken)"
	whyDisagrees   = whyRun + " (start: firmware disagrees)"
	whyHeld        = whyRun + " (start: power line held)"
)

// unofferedEmulated are the acts an emulated node refuses that the runner cannot stand in for.
var unofferedEmulated = []string{"clock-scale"}

// holdsPower is how a node's firmware is seen to hold its power line, which a test stands in for.
var holdsPower = (*node.Node).HoldsPower

// linePoll is how often the power line of a machine at rest is read again while the firmware holds it: the controller tells
// of no release, and the machine does not change at one.
const linePoll = 100 * time.Millisecond

var errNotReady = errors.New("roostrun: the firmware did not answer in time")

// boot is an emulated node that a machine's scenarios of one bundle share, or why there is none.
type boot struct {
	s   *served
	dir string
	why string
	on  bool // the computer the BMC powers was on as the node was made
}

func (b *boot) close() {
	if b.s != nil {
		b.s.close()
	}
	if b.dir != "" {
		_ = os.RemoveAll(b.dir)
	}
}

// closeBoots stops the emulated nodes of the machine, if it has any.
func (m *machine) closeBoots() {
	for _, b := range m.boots {
		b.close()
	}
	m.boots = nil
}

// boot is the node of m on the bundle of l, made and waited for by the first scenario that needs it.
func (w *world) boot(ctx context.Context, e *engine, m *machine, l roost.Launch, rs *admission.Resolved) *boot {
	if b := m.boots[l.Bundle]; b != nil {
		return b
	}
	b := &boot{}
	if m.boots == nil {
		m.boots = map[string]*boot{}
	}
	m.boots[l.Bundle] = b
	var err error
	if b.dir, err = os.MkdirTemp("", "emu-"); err != nil { // short, for it holds the names of sockets
		b.why = unmade("node", err)
		return b
	}
	b.s, err = serveOn(ctx, rs, clock.Real(), w.levelTo(m), func(c *node.Config) {
		c.Emulate = &node.EmulatedBMC{QEMU: w.emu.QEMU, Image: w.emu.Image, Directory: b.dir, NoSandbox: w.emu.NoSandbox}
		c.Log = w.emu.Log
	})
	if err != nil {
		b.why = unmade("node", err)
		return b
	}
	b.on = b.s.n.Powered()
	e.cur = b.s
	if err := e.awaitReady(ctx, clock.Real(), w.readyBound(), e.roles()["system"], answers); err != nil {
		b.fail(whyNotReady)
	}
	e.cur = nil
	return b
}

// fail closes the node of b, for the reason why, which the scenarios of b that follow fail for too.
func (b *boot) fail(why string) {
	b.why = why
	if b.s != nil {
		b.s.close()
		b.s = nil
	}
}

func (w *world) readyBound() time.Duration {
	if w.emu.Ready == 0 {
		return defaultReady
	}
	return w.emu.Ready
}

// answers is any answer of the firmware that is a success.
func answers(*http.Response) bool { return true }

// maxSystemBody is the most bytes of the system's resource read for its power state.
const maxSystemBody = 1 << 20

// powerIs is an answer whose PowerState is want.
func powerIs(want string) func(*http.Response) bool {
	return func(resp *http.Response) bool {
		var body struct{ PowerState string }
		return json.NewDecoder(io.LimitReader(resp.Body, maxSystemBody)).Decode(&body) == nil && body.PowerState == want
	}
}

// awaitReady returns once the firmware answers path with a success that ok takes, or with an error once bound has passed.
func (e *engine) awaitReady(ctx context.Context, clk clock.Clock, bound time.Duration, path string,
	ok func(*http.Response) bool) error {
	within, cancel := context.WithCancel(ctx)
	defer cancel()
	end := clk.AfterFunc(bound, cancel)
	defer end.Stop()
	url := "https://" + e.cur.n.RedfishAddr().String() + path
	for {
		req, err := http.NewRequestWithContext(within, http.MethodGet, url, nil)
		if err != nil {
			return err
		}
		req.SetBasicAuth(e.w.emu.User, e.w.emu.Password)
		if resp, err := e.web.Do(req); err == nil {
			took := resp.StatusCode == http.StatusOK && ok(resp)
			resp.Body.Close()
			if took {
				return nil
			}
		}
		if waitOut(within, clk, readyPoll) != nil {
			return errNotReady
		}
	}
}

// start brings the node of b to where each scenario starts, and gives why it could not, or "".
func (e *engine) start(ctx context.Context, b *boot) string {
	clk := clock.Real()
	if e.awaitReady(ctx, clk, e.w.readyBound(), "/redfish/v1", answers) != nil {
		if ctx.Err() == nil {
			b.fail(whyLost)
		}
		return whyLost
	}
	n := b.s.n
	// A firmware still forcing the computer off drops a power change, and may yet turn off what was just turned on.
	if why := settled(ctx, clk, n); why != "" {
		return why
	}
	if n.Powered() != b.on {
		if n.Power(b.on) != nil {
			return whyPowerNot
		}
		if why := settled(ctx, clk, n); why != "" {
			return why
		}
	}
	want := "Off"
	if b.on {
		want = "On"
	}
	if e.awaitReady(ctx, clk, agreeWithin, e.roles()["system"], powerIs(want)) != nil {
		return whyDisagrees
	}
	return ""
}

// settled gives why the machine of n did not come to rest with the firmware's power line let go, or "".
func settled(ctx context.Context, clk clock.Clock, n *node.Node) string {
	held := func() bool { return holdsPower(n) }
	switch {
	case settle(ctx, clk, n, held) == nil:
		return ""
	case held():
		return whyHeld
	}
	return whyPowerNot
}

// settle returns once s is at rest and held says no power line is held, or with an error once agreeWithin has passed.
func settle(ctx context.Context, clk clock.Clock, s settler, held func() bool) error {
	within, cancel := context.WithCancel(ctx)
	defer cancel()
	end := clk.AfterFunc(agreeWithin, cancel)
	defer end.Stop()
	for {
		at, changed := s.Settled()
		var again <-chan time.Time
		var poll clock.Timer
		if at {
			if !held() {
				return nil
			}
			poll = clk.NewTimer(linePoll)
			again = poll.C()
		}
		select {
		case <-changed:
		case <-again:
		case <-within.Done():
		}
		if poll != nil {
			poll.Stop()
		}
		if within.Err() != nil {
			return errNotReady
		}
	}
}

// roles are the paths the scenario's steps name: the machine's, and on an emulated node the firmware's over them.
func (e *engine) roles() map[string]string {
	if e.w.emu == nil {
		return e.m.roles
	}
	out := maps.Clone(e.m.roles)
	if out == nil {
		out = map[string]string{}
	}
	maps.Copy(out, e.w.emu.Roles)
	return out
}

// emulate runs s on the machine's emulated node for the bundle of l.
func (w *world) emulate(ctx context.Context, s *roost.Scenario, m *machine, l roost.Launch, rs *admission.Resolved,
	tools, own map[string]scenario.Client, res Result) (Result, error) {
	if pl := rs.Platform(); pl == nil || pl.Emulation["bmc"] == nil {
		res.Status, res.Why = NotApplicable, whyNoEmulation
		return res, nil
	}
	if rep, ok := scenario.Unoffered(s, unofferedEmulated); ok {
		res.Status, res.Why = NotApplicable, rep.Failure.String()
		return res, nil
	}
	entries, err := s.ScheduleOf(m.name, m.roles)
	switch {
	case err != nil:
		res.Status, res.Why = Fail, whySchedule
		return res, nil
	case len(entries) > 0: // the node is shared and already serving, so there is no start to load a schedule at
		res.Status, res.Why = NotApplicable, whySchedules
		return res, nil
	}
	e := newEngine(w, m, tools, own)
	e.shared, e.vmClk = true, clock.Real()
	defer e.close()
	b := w.boot(ctx, e, m, l, rs)
	if ctx.Err() != nil {
		return res, ctx.Err()
	}
	if b.why != "" {
		res.Status, res.Why = Fail, b.why
		return res, nil
	}
	e.cur = b.s
	for _, act := range []string{"protocol-faults-clear", "schedule-clear"} {
		if code, _, err := e.Operate(ctx, act, []byte(`{"all":true}`)); err != nil || code >= 300 {
			res.Status, res.Why = Fail, unmade("steps", errAct)
			return res, ctx.Err()
		}
	}
	if why := e.start(ctx, b); why != "" {
		res.Status, res.Why = Fail, why
		return res, ctx.Err()
	}
	return e.run(ctx, s, res)
}
