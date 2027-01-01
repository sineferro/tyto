// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"errors"
	"net"
	"reflect"
	"slices"
	"testing"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/start/admission"
	"github.com/sineferro/tyto/controller/capability"
	"github.com/sineferro/tyto/operator"
)

// A node with an emulated BMC keeps a simulated controller behind the firmware, so a part of the operator's backend that
// nobody refused would reach it. Every part is refused or named here as the machine's or the node's own; a method of an
// interface part counts as a part of its own, unless the whole field is named.
func TestEmulatedBMCBackendRefusesTheSimulatedController(t *testing.T) {
	own := map[string]bool{
		"Validity": true, "Seed": true, "Captures": true, "RoostDigest": true, "RoostRevision": true, "Emulated": true,
		"RestoreBytes": true, "ReadGuard": true, "Clock": true, "Schedule": true, "Faults": true,
		"Act": true, "Alarms": true, "Console": true, "Power": true, "Machine": true, "Changes": true, "Clocks": true,
		"Stirs": true, "Real": true,
		"Structure": true, "Presentation": true, "Ask": true, "Numbers": true, "Renumber": true, "Replace": true,
		// Reads and clears, which the simulated controller answers with nothing its clients can meet.
		"Desync.ClearAll": true, "Desync.Report": true, "Updates.Report": true, "Updates.Counts": true,
		"Surfaces.List": true, "Attestation.Root": true,
	}
	n := &Node{model: &model{}, ipmi: struct{ net.Listener }{},
		cfg: Config{Level: func(string) (*admission.Resolved, error) { return nil, nil }}}
	n.bmc = &emulatedBMC{n: n, id: answerer.BMC}
	refusesAll(t, n.backend(), own, "", errEmulatedSimulated, errEmulatedRequest)
}

// Beside a simulated BMC, an emulated HMC has each call refused that names it and that needs the simulated one, by the same walk.
func TestEmulatedHMCBackendRefusesTheSimulatedController(t *testing.T) {
	own := map[string]bool{
		"Validity": true, "Seed": true, "Captures": true, "RoostDigest": true, "RoostRevision": true, "Emulated": true,
		"RestoreBytes": true, "ReadGuard": true, "Clock": true, "Schedule": true, "Faults": true,
		"Act": true, "Alarms": true, "AlarmAct": true,
		"Console": true, "Power": true, "Machine": true, "Changes": true, "Clocks": true,
		"Stirs": true, "Real": true,
		"Structure": true, "Presentation": true, "Ask": true, "Numbers": true, "Renumber": true, "Replace": true,
		// The BMC's: its views take each of these, whatever is behind it.
		"SessionTimeout": true, "Requests": true, "RedfishLog": true, "IPMILog": true, "Surfaces": true,
		"Updates.Expected": true, "Attestation.Root": true,
		// A symptom names a part: see TestEmulatedHMCSymptoms.
		"Attestation.Arm": true, "Attestation.Clear": true,
		// A reset is the firmware's to do. The node itself refuses the other calls, and an entry of a log.
		"Controller": true, "Log": true,
		// These name an entry, and none is of the HMC.
		"Desync.Clear": true, "Desync.ClearAll": true, "Desync.Report": true, "Updates.Refusals.Clear": true,
		"Updates.Refusals.ClearAll": true, "Updates.Stalls.Clear": true, "Updates.Stalls.ClearAll": true,
		"Updates.Report": true, "Updates.Counts": true,
	}
	n := &Node{model: &model{}, ipmi: struct{ net.Listener }{},
		cfg: Config{Level: func(string) (*admission.Resolved, error) { return nil, nil }}}
	n.bmc, n.behind = &simBMC{n: n}, &emulatedBMC{n: n, id: hmcID}
	refusesAll(t, n.backend(), own, string(hmcID), errHMCEmulated)
}

// A symptom stands on a part, so it is refused where nothing but the emulated HMC attests that part, and no other time.
func TestEmulatedHMCSymptoms(t *testing.T) {
	attesting := func(parts ...string) *platform.Set {
		at := &platform.Attestation{}
		for _, part := range parts {
			at.Parts = append(at.Parts, platform.AttestedPart{Part: part})
		}
		return &platform.Set{Capabilities: platform.Capabilities{Attestation: at}}
	}
	n := &Node{model: &model{pl: &platform.Platform{Sets: map[string]*platform.Set{
		"bmc": attesting("near", "shared"), string(hmcID): attesting("far", "shared")}}},
		att: capability.Attesting{Armed: capability.NewArmed()}}
	n.bmc = &simBMC{n: n}
	clears := func(part string, want error) {
		t.Helper()
		if err := n.backend().Attestation.Clear(part, platform.SymptomMismatch); !errors.Is(err, want) {
			t.Errorf("clear of %s = %v, want %v", part, err, want)
		}
	}
	clears("far", nil)
	n.behind = &emulatedBMC{n: n, id: hmcID}
	clears("near", nil)
	clears("shared", nil)
	clears("far", errHMCEmulated)
	if err := n.backend().Attestation.Arm("far", platform.SymptomMismatch); !errors.Is(err, errHMCEmulated) {
		t.Errorf("arm of far = %v, want %v", err, errHMCEmulated)
	}
}

// refusesAll fails for each part of backend that is not listed in own and that does not answer, given controller as each text
// and as the Controller of each entry, one of the refusals.
func refusesAll(t *testing.T, backend operator.Backend, own map[string]bool, controller string, refusals ...error) {
	t.Helper()
	b := reflect.ValueOf(backend)

	refused := func(name string, call reflect.Value) {
		if own[name] {
			return
		}
		if call.Kind() != reflect.Func || call.IsNil() {
			t.Errorf("%s: neither refused nor listed as the node's own", name)
			return
		}
		defer func() {
			if p := recover(); p != nil {
				t.Errorf("%s: reaches the node: %v", name, p)
			}
		}()
		in := make([]reflect.Value, call.Type().NumIn())
		for i := range in {
			in[i] = reflect.New(call.Type().In(i)).Elem()
			named := in[i]
			if named.Kind() == reflect.Struct {
				named = named.FieldByName("Controller")
			}
			if named.IsValid() && named.Kind() == reflect.String {
				named.SetString(controller)
			}
		}
		out := call.Call(in)
		var err error
		if len(out) > 0 {
			err, _ = out[len(out)-1].Interface().(error)
		}
		if !slices.ContainsFunc(refusals, func(want error) bool { return errors.Is(err, want) }) {
			t.Errorf("%s: answered %v, not an emulated controller's refusal", name, err)
		}
	}
	var walk func(prefix string, part reflect.Value)
	walk = func(prefix string, part reflect.Value) {
		for f, v := range part.Fields() {
			name := prefix + f.Name
			switch {
			case own[name]:
			case f.Type.Kind() == reflect.Pointer && f.Type.Elem().Kind() == reflect.Struct && !v.IsNil():
				walk(name+".", v.Elem())
			case f.Type.Kind() != reflect.Interface:
				refused(name, v)
			default:
				for m := range f.Type.Methods() {
					var call reflect.Value
					if !v.IsNil() {
						call = v.Elem().MethodByName(m.Name)
					}
					refused(name+"."+m.Name, call)
				}
			}
		}
	}
	walk("", b)
}
