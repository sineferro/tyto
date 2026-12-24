// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"errors"
	"time"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/belief"
	"github.com/sineferro/tyto/controller/pins"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/platform/answerer"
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
	// errLost is a reset of an emulated controller that was lost, which runs nothing until its power comes again.
	errLost = operator.Conflict("controller-lost",
		errors.New("node: the emulated controller was lost, and only an AC cycle starts it again"))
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
	b.Snapshot = func() ([]byte, error) { return nil, errEmulatedSimulated }
	b.Requests = func() ([]operator.Request, error) { return nil, errEmulatedSimulated }
	b.RedfishLog = b.Requests
	if b.IPMILog != nil {
		b.IPMILog = func() ([]operator.IPMILogged, error) { return nil, errEmulatedSimulated }
	}
	b.Restore = func([]byte) error { return errEmulatedSimulated }
	if b.Level != nil {
		b.Level = func(string) error { return errEmulatedSimulated }
	}
	if call := b.Controller; call != nil {
		b.Controller = func(id string, c operator.Call) error {
			if e.n.emulatedOf(answerer.ID(id)) == nil || c != operator.CallReset && c != operator.CallFactoryDefault {
				return errEmulatedSimulated
			}
			return call(id, c)
		}
	}
	b.Desync = refusedDesyncs{b.Desync}
	b.Updates = refusedUpdates{b.Updates}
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
	hmc := string(hmcID)
	b.Snapshot = func() ([]byte, error) { return nil, errHMCEmulated }
	b.Restore = func([]byte) error { return errHMCEmulated }
	if b.Level != nil {
		b.Level = func(string) error { return errHMCEmulated }
	}
	if pin, unpin, fails := b.Pin, b.Unpin, b.ApplyFails; pin != nil && unpin != nil && fails != nil {
		b.Pin = func(p pins.Pin) error { return unlessHMC(p.Controller, func() error { return pin(p) }) }
		b.Unpin = func(t pins.Target) error { return unlessHMC(t.Controller, func() error { return unpin(t) }) }
		b.ApplyFails = func(id, m string) error { return unlessHMC(id, func() error { return fails(id, m) }) }
	}
	if b.Desync != nil {
		b.Desync = hmcDesyncs{b.Desync, hmc}
	}
}

// unlessHMC is do's error, or the refusal where id is the emulated HMC.
func unlessHMC(id string, do func() error) error {
	if id == string(hmcID) {
		return errHMCEmulated
	}
	return do()
}

type hmcDesyncs struct {
	operator.Desyncs
	hmc string
}

func (d hmcDesyncs) Arm(id string, a belief.Arm) (int, error) {
	if id == d.hmc {
		return 0, errHMCEmulated
	}
	return d.Desyncs.Arm(id, a)
}

type refusedDesyncs struct{ operator.Desyncs }

func (refusedDesyncs) Arm(string, belief.Arm) (int, error) { return 0, errEmulatedRequest }
func (refusedDesyncs) Clear(int) error                     { return errEmulatedRequest }

type refusedUpdates struct{ operator.Updates }

func (refusedUpdates) Expect(controller.Expectation) (int, error) { return 0, errEmulatedSimulated }
func (refusedUpdates) ClearExpect(int) error                      { return errEmulatedSimulated }
func (refusedUpdates) ClearExpects() error                        { return errEmulatedSimulated }
func (refusedUpdates) Refuse(controller.Arming) (int, error)      { return 0, errEmulatedSimulated }
func (refusedUpdates) ClearRefuse(int) error                      { return errEmulatedSimulated }
func (refusedUpdates) ClearRefuses() error                        { return errEmulatedSimulated }
func (refusedUpdates) Stall(controller.Stalling) (int, error)     { return 0, errEmulatedSimulated }
func (refusedUpdates) ClearStall(int) error                       { return errEmulatedSimulated }
func (refusedUpdates) ClearStalls() error                         { return errEmulatedSimulated }

type refusedSurfaces struct{ operator.Surfaces }

func (refusedSurfaces) Set(string, string, string, time.Duration) error { return errEmulatedSimulated }

type refusedAttestation struct{ operator.Attestation }

func (refusedAttestation) Arm(string, string) error   { return errEmulatedSimulated }
func (refusedAttestation) Clear(string, string) error { return errEmulatedSimulated }
