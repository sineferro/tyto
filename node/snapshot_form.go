// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"

	"github.com/sineferro/libhootl/encoding/jsonwalk"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/belief"
	"github.com/sineferro/tyto/machine"
)

// A snapshot of a modelled node is one JSON object:
//
//	{"format": 1, "machine": <the machine's snapshot>,
//	 "controllers": {"<id>": <the controller's durable state>},
//	 "desync": {"<id>": <what the controller holds out of step with the machine>}}
//
// It holds each controller the node serves, and each it holds aside, dark at its level. desync is there only where a
// controller holds something out of step, so the snapshot of a node that never desynced is as it was before desync was.
//
// It bears credentials: each account's password as its digest. It holds no pin: pins bypass the node, and a restore
// drops them.
type snapshotForm struct {
	Format      int                       `json:"format"`
	Machine     jsontext.Value            `json:"machine"`
	Controllers map[string]jsontext.Value `json:"controllers"`
	Desync      map[string]jsontext.Value `json:"desync,omitempty"`
}

// writeSnapshot is the snapshot of the machine's part m, of the durable state of controllers, and of desync, what each of them
// holds out of step.
func writeSnapshot(m []byte, controllers map[string]controller.Durable, desync map[string]jsontext.Value) ([]byte, error) {
	s := snapshotForm{Format: 1, Machine: m, Controllers: map[string]jsontext.Value{}, Desync: desync}
	for id, d := range controllers {
		b, err := d.Encode()
		if err != nil {
			return nil, err
		}
		s.Controllers[id] = b
	}
	return jsonv2.Marshal(s, jsonv2.Deterministic(true))
}

// bounds are the most entries a controller's state may hold: values in its store, report entries and entries in its logs.
type bounds struct {
	store, reports, logs int
	aside                bool // the snapshot need not name it
}

// asideBounds are those of a controller that the level does not serve, whose rules the node has not at hand. The level that
// serves it checks the state whole.
var asideBounds = bounds{store: 1 << 16, reports: 1 << 16, logs: platform.MaxLogs * platform.MaxLogCapacity, aside: true}

// maxDurable is the most bytes a restore's body may hold beside the machine's snapshot: the controllers' states, which
// are also bounded entry by entry.
const maxDurable = 16 << 20

// The most bytes of a controller's id, and of the snapshot's format number, as written, quotes included.
const (
	maxID     = 8 << 10
	maxFormat = 32
)

// saved is what a snapshot was read to hold: the machine's part, raw, for the machine to judge, and by controller its durable
// state and what it held out of step.
type saved struct {
	machine     []byte
	controllers map[string]controller.Durable
	desync      map[string]*belief.State
}

// readSnapshot reads a node's snapshot of the controllers limits names, each list within its bound, of which those that
// desyncs names may hold something out of step. Every member but desync must be there once, and no other.
// It reads the snapshot once, in place, refusing what breaks a bound as soon as it is met.
func readSnapshot(b []byte, limits map[string]bounds, desyncs map[string]bool) (saved, error) {
	w := jsonwalk.New(b)
	var (
		format int
		out    = saved{controllers: map[string]controller.Durable{}, desync: map[string]*belief.State{}}
		seen   = map[string]bool{}
	)
	fields := map[string]func() error{
		"format": func() (err error) { format, err = w.Int(maxFormat); return err },
		"machine": func() (err error) {
			if w.Kind() != '{' {
				return jsonwalk.ErrShape
			}
			out.machine, err = w.Raw(machine.MaxSnapshot)
			return err
		},
		"controllers": func() error {
			return w.Members(maxID, func(id string) error {
				lim, ok := limits[id]
				if _, twice := out.controllers[id]; !ok || twice {
					return jsonwalk.ErrShape
				}
				d, err := controller.ReadDurable(w, lim.store, lim.reports, lim.logs)
				out.controllers[id] = d
				return err
			})
		},
		"desync": func() error {
			return w.Members(maxID, func(id string) error {
				if _, twice := out.desync[id]; twice || !desyncs[id] {
					return jsonwalk.ErrShape
				}
				st, err := belief.Read(w)
				out.desync[id] = st
				return err
			})
		},
	}
	err := w.Members(maxFormat, func(name string) error {
		f, ok := fields[name]
		if !ok || seen[name] {
			return jsonwalk.ErrShape
		}
		seen[name] = true
		return f()
	})
	if err == nil {
		err = w.End()
	}
	for id, lim := range limits {
		if _, named := out.controllers[id]; !named && !lim.aside {
			return saved{}, errSnapshot
		}
	}
	if err != nil || !seen["machine"] || !seen["controllers"] || format != 1 || len(b)-len(out.machine) > maxDurable {
		return saved{}, errSnapshot
	}
	return out, nil
}

// machinePart is the machine's part of the snapshot b, and nothing where it has none that can be read.
func machinePart(b []byte) (part []byte) {
	w := jsonwalk.New(b)
	_ = w.Members(maxFormat, func(name string) error {
		v, err := w.Raw(machine.MaxSnapshot)
		if name == "machine" {
			part = v
		}
		return err
	})
	return part
}
