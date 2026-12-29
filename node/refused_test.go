// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"errors"
	"net"
	"reflect"
	"testing"

	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/start/admission"
)

// A node with an emulated BMC keeps a simulated controller behind the firmware, so a part of the operator's backend that
// nobody refused would reach it. Every part is refused or named here as the machine's or the node's own; a method of an
// interface part counts as a part of its own, unless the whole field is named.
func TestEmulatedBMCBackendRefusesTheSimulatedController(t *testing.T) {
	own := map[string]bool{
		"Validity": true, "Seed": true, "Captures": true, "RoostDigest": true, "RoostRevision": true,
		"RestoreBytes": true, "ReadGuard": true, "Clock": true, "Schedule": true, "Faults": true,
		"Act": true, "Console": true, "Power": true, "Machine": true, "Changes": true, "Clocks": true,
		"Structure": true, "Presentation": true, "Ask": true, "Numbers": true, "Renumber": true, "Replace": true,
		// Reads and clears, which the simulated controller answers with nothing its clients can meet.
		"Desync.ClearAll": true, "Desync.Report": true, "Updates.Report": true, "Updates.Counts": true,
		"Surfaces.List": true, "Attestation.Root": true,
	}
	n := &Node{model: &model{}, ipmi: struct{ net.Listener }{},
		cfg: Config{Level: func(string) (*admission.Resolved, error) { return nil, nil }}}
	n.bmc = &emulatedBMC{n: n, id: answerer.BMC}
	b := reflect.ValueOf(n.backend())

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
			in[i] = reflect.Zero(call.Type().In(i))
		}
		out := call.Call(in)
		var err error
		if len(out) > 0 {
			err, _ = out[len(out)-1].Interface().(error)
		}
		if !errors.Is(err, errEmulatedSimulated) && !errors.Is(err, errEmulatedRequest) {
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
