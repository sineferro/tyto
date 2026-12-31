// SPDX-License-Identifier: BSD-3-Clause

package nodetest

import (
	"testing"

	"github.com/sineferro/tyto/nodeapi"
)

// TakesBMC runs how a node has its BMC taken out and put back in.
func TakesBMC(t *testing.T, start Rig) {
	r := &rig{t, start}
	is := func(what string, out bool) {
		t.Helper()
		if _, is := need(r, r.Node.Machine).State["f:"+nodeapi.BMC+".absent"]; is != out {
			r.Errorf("%s it is out: %v", what, is)
		}
	}
	seat := func(how string) nodeapi.Act {
		return nodeapi.Act{Name: "machine-" + how, Body: map[string]string{"component": nodeapi.BMC}}
	}
	is("at the start", false)
	r.do(seat("remove"))
	is("once it is taken out", true)
	r.do(seat("reseat"))
	is("back in", false)
}

// TakesPart runs how a node has the part of its link taken out and seated again, on a rig that has it in.
func TakesPart(t *testing.T, start Rig) {
	r := &rig{t, start}
	set, absent := r.Link+".link-set", "f:"+r.Link+".absent"
	own := need(r, r.Node.Machine).State[r.linkKey()].Text
	holds := func(what, width, wasSet string, out bool) {
		t.Helper()
		m := need(r, r.Node.Machine).State
		if _, is := m[absent]; m[r.linkKey()].Text != width || m[set].Text != wasSet || is != out {
			r.Errorf("%s its link is at %q and set to %q, and it is out: %v", what, m[r.linkKey()].Text, m[set].Text, is)
		}
	}
	seat := func(how string) nodeapi.Act {
		return nodeapi.Act{Name: "machine-" + how, Body: map[string]string{"component": r.Link}}
	}
	holds("at the start", own, own, false)
	r.do(seat("remove"))
	holds("once it is taken out", "0", own, true)
	r.refused("a width of it", r.Node.Do(r.Context(), r.width(0)), 409, "absent")
	r.do(seat("reseat"), r.width(0))
	holds("with its link down", "0", "0", false)
	r.do(seat("remove"), seat("reseat"))
	if m := need(r, r.Node.Machine).State; m[set].Text != own {
		r.Errorf("a reseat sets its link to %q, want %q", m[set].Text, own)
	}
	r.do(seat("misseat"))
	if m := need(r, r.Node.Machine).State; m[set].Text != own || m[r.linkKey()].Text == own {
		r.Errorf("seated badly its link is at %q and set to %q", m[r.linkKey()].Text, m[set].Text)
	}
}
