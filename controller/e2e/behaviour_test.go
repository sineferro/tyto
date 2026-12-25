// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"testing"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
)

// carrying is one behaviour for the write path: a binder's acts and a family's judgements, values and actions.
type carrying struct {
	*recBinder
	*famDouble
}

// behaving is a write rig whose controller has b for its behaviour, or none, on a machine that applies every act.
func behaving(t *testing.T, f family, b controller.Behaviour) *wrig {
	t.Helper()
	ws := writesWith(f.forms, nil)
	ws.Properties, ws.Behaviour = familyProps, b
	w := writeRigOn(t, f, familyTree(), controller.WithWrites(ws))
	return w.takingMedia()
}

// takingMedia has the machine attach what a media act names as well.
func (w *wrig) takingMedia() *wrig {
	w.m.Script(func(c machine.Command, s machine.Instant) (machine.Result, []machine.Change) {
		if a, isMedia := c.Act.(machine.Media); isMedia && w.outcome == machine.Applied {
			return machine.Result{Outcome: machine.Applied},
				[]machine.Change{{Key: statekey.Attached(a.Computer, a.Slot), Value: ok(a.Image)}}
		}
		return w.script(c, s)
	})
	return w
}

func TestBehaviour(t *testing.T) {
	insert := `{"Image":"//share/a.iso","TransferProtocolType":"CIFS"}`
	for _, f := range families {
		t.Run(f.name+": one behaviour judges a bound write, carries it, and carries out an action", func(t *testing.T) {
			b := &carrying{&recBinder{}, &famDouble{}}
			w := behaving(t, f, b)
			w.wantDone("a value it passes", w.write("PATCH", sys1, `{"Boot":{"BootSourceOverrideMode":3}}`))
			w.wantRefusal("a value it refuses", w.write("PATCH", sys1, `{"Boot":{"BootSourceOverrideMode":"Odd"}}`),
				f.forms.NotInList, "Odd", "Boot/BootSourceOverrideMode")
			if got := len(b.called()); got != 1 {
				t.Errorf("the behaviour carried %d bound writes, want the one it passed", got)
			}
			w.wantDone("an insert it carries out", w.write("POST", insertAt, insert))
			w.wantCommands("the passed write and the insert", machine.Boot{Computer: computers[sys1]},
				machine.Media{Computer: "host", Slot: "VirtualMedia1", Image: "//share/a.iso"})
		})
		t.Run(f.name+": none builds, refuses a bound write as unapplied, and takes no action", func(t *testing.T) {
			w := behaving(t, f, nil)
			w.wantRefusal("a bound write", w.write("PATCH", sys1, `{"Boot":{"BootSourceOverrideTarget":"Pxe"}}`),
				f.forms.Machine)
			w.wantNoCommand("a bound write with no behaviour")
			w.wantRefusal("an insert", w.write("POST", insertAt, insert), f.forms.Unsupported)
			w.wantRefusal("an unread body, which falls through as an unsupported action",
				w.writeAs("POST", insertAt, []byte(`{"Image":`), nil), f.forms.Unsupported)
			w.wantDone("a stored property", w.write("PATCH", syslog, `{"EnableSyslog":true}`))
		})
	}
}
