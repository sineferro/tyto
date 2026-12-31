// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"slices"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/start/admission"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/ingest/recorded"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/node/blueprint"
	surf "github.com/sineferro/tyto/view/life"
)

// sensorHook is the id that the sensors of IPMI follow the machine under. A machine tells its hooks in the order of their ids,
// and what the sensors read is what the controller's own has it believe.
const sensorHook = string(answerer.BMC) + ".sensors"

// logHooks has the logs of sim, the controller id, follow m under an id that sorts after that of the controller's own hook.
func logHooks(m *machine.Core, id answerer.ID, sim *controller.Sim) {
	if h := sim.LogHook(); h != nil {
		m.Hook(string(id)+".logs", h)
	}
}

// compose builds the controllers of the node's life number, of the start res, from t, its capture as the node serves it, and on
// the model mo, nil for a replay: the BMC, which answers on the listeners, and each controller that it relays to behind its own
// relay, watched by n. All answer through the node's pins. What refuses first is what the start is refused with.
func (n *Node) compose(res *admission.Resolved, t *recorded.Tree, mo *model, number int) (*life, *blueprint.Composition, error) {
	seed := n.lifeSeed(number)
	c, err := blueprint.Compose(res, t, mo.making(), blueprint.Life{Clock: n.clk, Seed: seed, Accounts: n.cfg.Accounts,
		Generated: n.cfg.Generated, Emulated: n.cfg.Emulate != nil, Undelayed: n.cfg.Undelayed, PinWrites: n.cfg.PinWrites,
		Expands: n.expands(), SOL: mo.sol(), SOLRows: mo.solStarts()})
	if err != nil {
		return nil, nil, err
	}
	l := newLife(n.index)
	l.codes = c.PostCodes
	clk := clock.Guarded(n.clk, n.guard(l, "surface")) // the controllers guard their own
	shared := []controller.Option{controller.WithPins(t.Pins(n.pins), n.cfg.PinWrites), controller.WithItself(n.itself)}
	relays, err := n.relays(l, c, t, mo, seed, clk, shared)
	if err != nil {
		return nil, nil, err
	}
	opts := append(slices.Clip(shared), relays)
	if mo != nil {
		opts = append(opts, controller.WithGuard(n.guard(l, string(answerer.BMC))), controller.WithACCycle(n.cycle))
	}
	freeze := mo.freeze(clk, c.Reports, l.controllers)
	l.surface = surfaceOf(mo, clk, freeze, l.ladder(mo.ladder(answerer.BMC), seed, answerer.BMC))
	if l.surface != nil {
		// The service holds the sessions in memory, so they go with a process that does not exit cleanly.
		l.surface.OnLoss(func(lost int) { l.ctl.EndSessions(lost) })
	}
	if l.ipmi, err = n.ipmiOf(l, mo, c, seed, clk, freeze); err != nil {
		return nil, nil, err
	}
	if len(l.surfaces()) > 0 {
		opts = append(opts, controller.WithRebooted(func(by string) { n.rebooted(l, by) }))
	}
	if l.ctl, err = c.BMC.New(clk, opts...); err != nil {
		return nil, nil, err
	}
	for _, r := range l.relays {
		r.bmc = l.ctl
	}
	if h := l.ctl.IPMI().SensorHook(); h != nil {
		mo.m.Hook(sensorHook, h)
	}
	if mo != nil {
		logHooks(mo.m, answerer.BMC, l.ctl)
		for id, r := range l.relays {
			logHooks(mo.m, id, r.rc)
		}
	}
	return l, c, nil
}

// relays gives l the controllers that the BMC of c relays to, each behind its relay, and the BMC its way to them.
func (n *Node) relays(l *life, c *blueprint.Composition, t *recorded.Tree, mo *model, seed []byte, clk clock.Clock,
	shared []controller.Option) (controller.Option, error) {
	relayed := map[answerer.ID]*relay{}
	var all []controller.Relayer
	for _, id := range c.Relayed {
		of, err := c.Relay(id)
		if err != nil {
			return nil, err
		}
		r := &relay{n: n, id: id, rep: c.Reports[id], skew: of.Skew, host: of.Host, ready: of.Ready, notReady: of.NotReady,
			queries: of.Queries, view: of.View}
		opts := slices.Clip(shared)
		if ld := l.ladder(mo.ladder(id), seed, id); ld != nil {
			r.load = surf.New(clk, platform.Surface{}, nil, ld)
			opts = append(opts, controller.WithRebooted(r.load.Rebooted))
		}
		// Each build is the controller composed again after a panic.
		build := func() (*controller.Sim, error) {
			var (
				rc  *controller.Sim
				err error
			)
			guard := func(f func()) {
				defer caught(func() { r.crashed(rc) })
				f()
			}
			rc, err = of.New(clk, append(slices.Clip(opts), controller.WithGuard(guard))...)
			return rc, err
		}
		if r.rc, err = build(); err != nil {
			return nil, err
		}
		if n.emulatedOf(id) != nil {
			r.load = nil // the firmware bears its own load
		}
		if mo != nil {
			r.rebuild = build
			l.relays[id] = r
		}
		relayed[id], all = r, append(all, r)
	}
	l.loads = func(path string) *surf.Surface {
		if r, ok := relayed[t.Owner(path)]; ok {
			return r.load
		}
		return nil
	}
	if len(relayed) == 0 {
		return controller.WithRelays(nil), nil
	}
	return controller.WithRelays(func(path string) controller.Relayer {
		if r, ok := relayed[t.Owner(path)]; ok {
			if e := n.emulatedOf(r.id); e != nil {
				return emulatedRelay{r, e}
			}
			return r
		}
		return nil
	}, all...), nil
}
