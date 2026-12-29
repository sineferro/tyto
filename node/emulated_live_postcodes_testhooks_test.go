// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

// livePosts is the Redfish log of the host's POST codes, by which the firmware tells what its service of them took.
const livePosts = liveSystem + "/LogServices/PostCodes/Entries"

// loggedPost is one entry of that log: when the firmware took it, and its code. The times are all of one form and zone.
type loggedPost struct{ at, code string }

// posts is the entries of the firmware's log that it took after since, in the order it took them, none where it does not
// answer. The log itself has the boots from the last to the first, and the firmware does not keep every entry.
func (f *liveBMC) posts(since string) (out []loggedPost) {
	_, body := f.redfish("GET", livePosts, "")
	members, _ := body["Members"].([]any)
	for _, m := range members {
		e, _ := m.(map[string]any)
		at, _ := e["Created"].(string)
		if args, _ := e["MessageArgs"].([]any); len(args) == 3 && at > since {
			out = append(out, loggedPost{at, strings.ToLower(fmt.Sprint(args[2]))})
		}
	}
	slices.SortStableFunc(out, func(a, b loggedPost) int { return strings.Compare(a.at, b.at) })
	return out
}

func (f *liveBMC) does(t *testing.T, act machine.Act) {
	t.Helper()
	if r := f.e.n.Machine().Do(machine.Command{From: byOperator(), Act: act}); r.Outcome != machine.Applied {
		t.Fatalf("%+v: %+v", act, r)
	}
}

// restarts has the firmware restart itself, and returns once it is ready again.
func (f *liveBMC) restarts(t *testing.T) {
	t.Helper()
	if code, _ := f.redfish("POST", liveManager+"/Actions/Manager.Reset", `{"ResetType":"GracefulRestart"}`); code >= 300 {
		t.Fatalf("the firmware answered %d to the manager's reset", code)
	}
	f.leaves(t)
	f.ready(t, "the firmware back")
}

// leaves returns once the firmware's service does not answer.
func (f *liveBMC) leaves(t *testing.T) {
	t.Helper()
	f.await(t, "the firmware gone", liveSettle, func() bool {
		code, _ := f.redfish("GET", liveSystem, "")
		return code != 200
	})
}

// livePostCodes has the firmware see the codes of the host's POST: those of a whole boot, the last of one that hangs, and none
// again after the firmware was started anew in the middle of one, or another BMC took its place.
func livePostCodes(t *testing.T, f *liveBMC) {
	if strings.Contains(f.e.n.cfg.Log.(*guardedBuffer).String(), "the emulator has no port for the host's POST codes") {
		t.Skipf("PENDING: the emulator that %s names has no port for the host's POST codes", liveQEMU)
	}
	hung := machine.Fault{Target: "host", Name: statekey.FaultPostHang, Arg: f.e.n.modelNow().host.Post[1].State}
	clears := machine.Fault{Target: "host", Name: statekey.FaultPostHang, Clear: true}
	reset := machine.Reset{Target: "host", Class: machine.HostReset}
	if !f.e.n.Machine().Powered("host") {
		f.reset(t, "On")
		f.follows(t, "On", "On")
	}
	f.booted(t)
	last := ""
	f.await(t, "the last code of the boot before", liveSettle, func() bool {
		all := f.posts("")
		if len(all) == 0 || all[len(all)-1].code != "0xaa" {
			return false
		}
		last = all[len(all)-1].at
		return true
	})
	// gets requires that the codes the firmware took since the last call are want.
	gets := func(what string, want ...string) {
		t.Helper()
		var got []loggedPost
		if !waited(liveSettle, func() bool { got = f.posts(last); return len(got) >= len(want) }) ||
			!slices.EqualFunc(got, want, func(p loggedPost, code string) bool { return p.code == code }) {
			f.fail(t, fmt.Sprintf("%s: the firmware's log has %v, want %v", what, got, want))
		}
		last = got[len(got)-1].at
	}
	f.does(t, reset)
	f.booted(t)
	gets("a boot", "0x01", "0x19", "0xaa")
	f.does(t, hung)
	f.does(t, reset)
	gets("a boot that hangs", "0x01", "0x19")
	f.restarts(t)
	f.does(t, clears)
	f.booted(t)
	gets("the rest of a boot after the firmware's restart", "0xaa")

	f.does(t, hung)
	f.does(t, reset)
	gets("another boot that hangs", "0x01", "0x19")
	adminWant(t, f.e.n, 204, "POST", replaceAt, theBMC)
	f.leaves(t)
	f.ready(t, "another BMC")
	f.does(t, clears)
	f.booted(t)
	last = "" // it has none of the other's
	gets("the rest of a boot in another BMC", "0xaa")
}
