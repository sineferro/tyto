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

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/format/roostdir"
	"github.com/sineferro/roost/format/scenariofile"
	"github.com/sineferro/roost/start/admission"
	"github.com/sineferro/tyto/node"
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

// unofferedEmulated are the acts that leave a scenario not applicable to an emulated node. The node refuses more by name, such
// as a level or a pin, and a scenario with one of those fails: a list of what to run leaves it out.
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

// boot is the node of e's machine on the bundle of l, made and waited for by the first scenario that needs it.
func (x *Emulated) boot(ctx context.Context, e *engine, l roostdir.Launch, rs *admission.Resolved) *boot {
	m := e.m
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
	b.s, err = serveOn(ctx, rs, clock.Real(), e.w.levelTo(m), func(c *node.Config) {
		c.Emulate = &node.EmulatedBMC{QEMU: x.QEMU, Image: x.Image, Directory: b.dir, NoSandbox: x.NoSandbox}
		c.Log = x.Log
	})
	if err != nil {
		b.why = unmade("node", err)
		return b
	}
	b.on = b.s.n.Powered()
	e.cur = b.s
	if err := e.awaitReady(ctx, clock.Real(), x.readyBound(), e.roles()["system"], answers); err != nil {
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

func (x *Emulated) readyBound() time.Duration {
	if x.Ready == 0 {
		return defaultReady
	}
	return x.Ready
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
	within, cancel := clock.WithTimeout(ctx, clk, bound)
	defer cancel()
	url := "https://" + e.cur.n.RedfishAddr().String() + path
	for {
		req, err := http.NewRequestWithContext(within, http.MethodGet, url, nil)
		if err != nil {
			return err
		}
		req.SetBasicAuth(e.login.User, e.login.Password)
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
func (x *Emulated) start(ctx context.Context, e *engine, b *boot) string {
	clk := clock.Real()
	if e.awaitReady(ctx, clk, x.readyBound(), "/redfish/v1", answers) != nil {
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
	within, cancel := clock.WithTimeout(ctx, clk, agreeWithin)
	defer cancel()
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

// roles are the paths the scenario's steps name: the machine's, and over them the node's own, where it has any.
func (e *engine) roles() map[string]string {
	if len(e.over) == 0 {
		return e.m.roles
	}
	out := maps.Clone(e.m.roles)
	if out == nil {
		out = map[string]string{}
	}
	maps.Copy(out, e.over)
	return out
}

// dress sets e to what a scenario finds of an emulated node: the firmware's account and paths, a firmware that may answer a
// ping out of turn, and a clock that is real. The firmware follows the machine with delays of its own, so a wait's poll
// waits its whole length.
func (x *Emulated) dress(e *engine) {
	e.login, e.over, e.fenced = scenario.Login{User: x.User, Password: x.Password}, x.Roles, false
	e.advance = firmwareAdvance(clock.Real())
}

func firmwareAdvance(clk clock.Clock) func(context.Context, []byte, bool) (int, string, error) {
	return onClock(clk, func(ctx context.Context, by time.Duration) error { return waitOut(ctx, clk, by) })
}

// serve has the machine's scenarios of l's bundle run on one node, which the machine holds and e does not, and brings it
// to where each starts.
func (x *Emulated) serve(ctx context.Context, e *engine, s *scenariofile.Scenario, l roostdir.Launch, rs *admission.Resolved) (
	Status, string, error) {
	if pl := rs.Platform(); pl == nil || pl.Emulation["bmc"] == nil {
		return NotApplicable, whyNoEmulation, nil
	}
	if rep, ok := scenario.Unoffered(s, unofferedEmulated); ok {
		return NotApplicable, rep.Failure.String(), nil
	}
	entries, err := s.ScheduleOf(e.m.name, e.m.roles)
	switch {
	case err != nil:
		return Fail, whySchedule, nil
	case len(entries) > 0: // the node is shared and already serving, so there is no start to load a schedule at
		return NotApplicable, whySchedules, nil
	}
	x.dress(e)
	b := x.boot(ctx, e, l, rs)
	if ctx.Err() != nil {
		return 0, "", ctx.Err()
	}
	if b.why != "" {
		return Fail, b.why, nil
	}
	e.cur = b.s
	for _, act := range []string{"protocol-faults-clear", "schedule-clear"} {
		if code, _, err := e.Operate(ctx, act, []byte(`{"all":true}`)); err != nil || code >= 300 {
			return Fail, unmade("steps", errAct), ctx.Err()
		}
	}
	if why := x.start(ctx, e, b); why != "" {
		return Fail, why, ctx.Err()
	}
	return 0, "", nil
}
