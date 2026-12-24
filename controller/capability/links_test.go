// SPDX-License-Identifier: BSD-3-Clause

package capability_test

import (
	"slices"
	"testing"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller/capability"
	"github.com/sineferro/tyto/machine"
)

// A pulled cable, or a link that is down, shows its interface's link down, and only that interface's, and only where the
// capture states a link.
func TestNetworkLinks(t *testing.T) {
	linked := func(collection string) *capability.Set {
		return built(t, over(capture()), platform.Capabilities{NetworkLinks: &platform.NetworkLinks{Collection: collection}})
	}
	cables := func(ports ...string) machine.Instant {
		out := map[statekey.Key]string{}
		for _, p := range ports {
			out[statekey.Unplugged("host", p)] = ""
		}
		return snapOf(out)
	}
	for _, collection := range []string{"", "{system}/EthernetInterfaces", portsAt} {
		t.Run("from collection "+collection, func(t *testing.T) {
			s := linked(collection)
			if got := shownAt(s, portAt, cables("Eth0")); len(got) != 1 || got["/LinkStatus"] != `"LinkDown"` {
				t.Errorf("a pulled cable shows %v, want the link down alone", got)
			}
			down := func(id string) machine.Instant {
				return snapOf(map[statekey.Key]string{statekey.LinkDown("host", id): ""})
			}
			if got := shownAt(s, portAt, down("Eth0")); len(got) != 1 || got["/LinkStatus"] != `"LinkDown"` {
				t.Errorf("a link that is down with its cable in shows %v, want the link down alone", got)
			}
			if got := shownAt(s, portAt, down("Eth1")); len(got) != 0 {
				t.Errorf("another port's link shows %v on this one, want what was captured", got)
			}
			if got := shownAt(s, portAt, cables("Eth1")); len(got) != 0 {
				t.Errorf("another port's cable shows %v on this one, want what was captured", got)
			}
			if got := shownAt(s, portAt, cables()); len(got) != 0 {
				t.Errorf("a cable that is in shows %v, want what was captured", got)
			}
		})
	}
	t.Run("a captured body with no link status, or a null one, is left as captured", func(t *testing.T) {
		s := linked("")
		for _, at := range []string{bareAt, nullAt} {
			if got := shownAt(s, at, cables("Eth1", "Eth2")); len(got) != 0 {
				t.Errorf("%s shows %v with its cable out, want what was captured", at, got)
			}
		}
	})
	t.Run("a cable of another computer's port shows nothing", func(t *testing.T) {
		other := snapOf(map[statekey.Key]string{statekey.Unplugged("arm", "Eth0"): ""})
		if got := shownAt(linked(""), portAt, other); len(got) != 0 {
			t.Errorf("shows %v, want what was captured", got)
		}
	})
	t.Run("a capture without the interfaces, or one with no id, is refused", func(t *testing.T) {
		for name, src := range map[string]neutral{
			"no collection":     func() neutral { n := capture(); delete(n, portsAt); return n }(),
			"an interface gone": func() neutral { n := capture(); delete(n, bareAt); return n }(),
			"an interface of no id": func() neutral {
				n := capture()
				n[bareAt] = `{"LinkStatus":"LinkUp"}`
				return n
			}(),
			"a system that links none": func() neutral {
				n := capture()
				n[sysAt] = `{"Links":{"ManagedBy":[{"@odata.id":"` + mgrAt + `"}]}}`
				return n
			}(),
		} {
			if _, err := capability.New(over(src), platform.Capabilities{NetworkLinks: &platform.NetworkLinks{}}); err == nil {
				t.Errorf("%s: built", name)
			}
		}
	})
}

// The ports are the ids of the interfaces the capture holds.
func TestPorts(t *testing.T) {
	want := []string{"Eth0", "Eth1", "Eth2"}
	for _, collection := range []string{"", portsAt} {
		if got := capability.Ports(over(capture()), collection); !slices.Equal(got, want) {
			t.Errorf("Ports(%q) = %v, want %v", collection, got, want)
		}
	}
	if got := capability.Ports(over(capture()), sysAt+"/Nowhere"); got != nil {
		t.Errorf("a collection not captured has ports %v, want none", got)
	}
	n := capture()
	n[bareAt] = `{}`
	if got := capability.Ports(over(n), ""); got != nil {
		t.Errorf("an interface of no id leaves ports %v, want none", got)
	}
}
