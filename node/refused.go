// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"errors"
	"time"

	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/belief"
	"github.com/sineferro/tyto/controller/pins"
	"github.com/sineferro/tyto/controller/update"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/view/fault"
	"github.com/sineferro/tyto/view/https"
	"github.com/sineferro/tyto/view/ipmi"
)

// A node whose BMC is a firmware's has the operator's calls that need what only the node's own controller has refused by
// name: its firmware answers its requests, and the node never reads or rewrites them.
var (
	// errEmulatedRequest is a fault, deviation or stored setting that needs a request read, or an answer rewritten.
	errEmulatedRequest = operator.Conflict("bmc-emulated-request",
		errors.New("node: an emulated controller answers its requests itself, and the node never reads or rewrites them"))
	// errEmulatedSimulated is a call on the simulated controller, which an emulated one has none of.
	errEmulatedSimulated = operator.Conflict("bmc-emulated-simulated",
		errors.New("node: the call is the simulated controller's, and the node's BMC is an emulated one"))
	// errOwnNumber is a number that an emulated controller brings with it and that no place of its board gives its firmware.
	errOwnNumber = operator.Conflict("emulated-own-number",
		errors.New("node: the firmware of the emulated controller has the number of its own, and its board has no place for one"))
	// errLost is a reset of an emulated controller that was lost or did not start, which runs nothing until its power comes
	// again, by the AC or as its part is put in.
	errLost = operator.Conflict("controller-lost",
		errors.New("node: the emulated controller was lost or did not start, and an AC cycle, a reseat or a replacement "+
			"starts it again"))
	// errOut is a call on a controller whose part is out of the machine, by itself or with what carries it.
	errOut = operator.Conflict("absent", errors.New("node: the controller is out of the machine"))
	// errHMCEmulated is a call on the simulated HMC of a node whose HMC alone is emulated.
	errHMCEmulated = operator.Conflict("hmc-emulated-simulated",
		errors.New("node: the call is the simulated controller's, and the node's HMC is an emulated one"))
)

// connectionLevel says whether f needs no request: a Redfish connection reset, held before any request or delayed, or an IPMI
// datagram delayed or dropped, with no method, path, network function or command named.
func connectionLevel(f fault.Fault) bool {
	switch f := f.(type) {
	case https.Fault:
		return f.Method == "" && f.Path == "" && (f.Kind == https.Reset || f.Kind == https.Latency ||
			f.Kind == https.Hang && f.Bytes < 0)
	case ipmi.Fault:
		return f.NetFn == nil && f.Command == nil && (f.Kind == ipmi.FaultLatency || f.Kind == ipmi.FaultDrop)
	}
	return false
}

// refuse takes from b every call that reaches the simulated controller or its views, and the pins, faults and deviations that
// rewrite what the firmware serves, and has each refused by name; what is the machine's, or the node's own, it leaves.
func (e *emulatedBMC) refuse(b *operator.Backend) {
	b.Faults = connectionFaults{b.Faults}
	b.SessionTimeout = func(time.Duration) error { return errEmulatedSimulated }
	b.Pin = func(pins.Pin) error { return errEmulatedRequest }
	b.Unpin = func(pins.Target) error { return errEmulatedRequest }
	b.Log = func(string, string, string) error { return errEmulatedSimulated }
	b.ApplyFails = func(string, string) error { return errEmulatedSimulated }
	b.AlarmAct = func(machine.Act) error { return errEmulatedSimulated }
	b.Snapshot = func() ([]byte, error) { return nil, errEmulatedSimulated }
	b.Requests = func() ([]controller.LogEntry, error) { return nil, errEmulatedSimulated }
	b.RedfishLog = b.Requests
	if b.IPMILog != nil {
		b.IPMILog = func() ([]controller.IPMILogEntry, error) { return nil, errEmulatedSimulated }
	}
	b.Restore = func([]byte) error { return errEmulatedSimulated }
	b.RestoreCheck = b.Restore
	if b.Level != nil {
		b.Level = func(string) error { return errEmulatedSimulated }
	}
	call := b.Controller
	b.Controller = func(id string, c operator.Call) error {
		if e.n.emulatedOf(answerer.ID(id)) == nil || c != operator.CallReset && c != operator.CallFactoryDefault {
			return errEmulatedSimulated
		}
		return call(id, c)
	}
	b.Desync = refusedDesyncs{b.Desync}
	b.Updates.Expected, b.Updates.Refusals, b.Updates.Stalls = refusing[update.Expectation]{},
		refusing[update.Arming]{}, refusing[update.Stalling]{}
	b.Surfaces = refusedSurfaces{b.Surfaces}
	b.Attestation = refusedAttestation{b.Attestation}
}

// connectionFaults are the faults of a node whose BMC is a firmware's: only those that need no request read.
type connectionFaults struct{ operator.FaultTable }

func (t connectionFaults) Add(f fault.Fault) (fault.Listed, error) {
	if !connectionLevel(f) {
		return fault.Listed{}, errEmulatedRequest
	}
	return t.FaultTable.Add(f)
}

// refuseSimulatedHMC has b refuse by name the calls that would take, land or move a state of the simulated HMC, which an
// emulated one has none of, and the pins, deviations and failures armed on it, which its firmware never meets.
func refuseSimulatedHMC(b *operator.Backend) {
	b.Snapshot = func() ([]byte, error) { return nil, errHMCEmulated }
	b.Restore = func([]byte) error { return errHMCEmulated }
	b.RestoreCheck = b.Restore
	if b.Level != nil {
		b.Level = func(string) error { return errHMCEmulated }
	}
	pin, unpin, fails := b.Pin, b.Unpin, b.ApplyFails
	b.Pin = func(p pins.Pin) error { return unlessHMC(p.Controller, func() error { return pin(p) }) }
	b.Unpin = func(t pins.Target) error { return unlessHMC(t.Controller, func() error { return unpin(t) }) }
	b.ApplyFails = func(id, m string) error { return unlessHMC(id, func() error { return fails(id, m) }) }
	b.Desync = hmcDesyncs{b.Desync}
	u := *b.Updates
	u.Refusals = hmcArmed[update.Arming]{u.Refusals, func(a update.Arming) string { return a.Controller }}
	u.Stalls = hmcArmed[update.Stalling]{u.Stalls, func(s update.Stalling) string { return s.Controller }}
	b.Updates = &u
}

// unlessHMC is do's error, or the refusal where id is the emulated HMC.
func unlessHMC(id string, do func() error) error {
	if id == string(hmcID) {
		return errHMCEmulated
	}
	return do()
}

type hmcDesyncs struct{ operator.Desyncs }

func (d hmcDesyncs) Arm(id string, a belief.Arm) (int, error) {
	if id == string(hmcID) {
		return 0, errHMCEmulated
	}
	return d.Desyncs.Arm(id, a)
}

// hmcArmed is a table whose entries may name a controller, as of gives it, and takes none that names the emulated HMC.
type hmcArmed[A any] struct {
	operator.Armed[A]
	of func(A) string
}

func (t hmcArmed[A]) Arm(a A) (id int, err error) {
	err = unlessHMC(t.of(a), func() error { id, err = t.Armed.Arm(a); return err })
	return id, err
}

type refusedDesyncs struct{ operator.Desyncs }

func (refusedDesyncs) Arm(string, belief.Arm) (int, error) { return 0, errEmulatedRequest }
func (refusedDesyncs) Clear(int) error                     { return errEmulatedRequest }

// refusing is a table of the simulated controller's that takes no entry and no clear.
type refusing[A any] struct{}

func (refusing[A]) Arm(A) (int, error) { return 0, errEmulatedSimulated }
func (refusing[A]) Clear(int) error    { return errEmulatedSimulated }
func (refusing[A]) ClearAll() error    { return errEmulatedSimulated }

type refusedSurfaces struct{ operator.Surfaces }

func (refusedSurfaces) Set(string, string, string, time.Duration) error { return errEmulatedSimulated }

type refusedAttestation struct{ operator.Attestation }

func (refusedAttestation) Arm(string, string) error   { return errEmulatedSimulated }
func (refusedAttestation) Clear(string, string) error { return errEmulatedSimulated }
