// SPDX-License-Identifier: BSD-3-Clause

package nodetest

import (
	"context"
	"maps"
	"slices"
	"testing"

	"github.com/sineferro/libhootl/hwid"
	"github.com/sineferro/roost/platform/statekey"

	"github.com/sineferro/tyto/nodeapi"
)

// CardPlatform is the platform of tyto's test roost whose Card shows its serial number, its part number, and a MAC address and a
// GUID of its port CardPort, which is made from that.
const (
	CardPlatform = "integrity"
	Card         = "nic1"
	CardPort     = "P1"
)

// TakesReplacement runs how a node has a part replaced by one of another serial number, on a rig whose part is that of its start.
func TakesReplacement(t *testing.T, start Rig, part, port string) {
	r := &rig{t, start}
	serial, model := statekey.Serial(part).String(), statekey.PartNumber(part).String()
	mac, guid := statekey.MAC(part, port).String(), statekey.GUID(part, port).String()
	numbers := func() map[string]string {
		t.Helper()
		all, m := map[string]string{}, need(r, r.Node.Machine)
		for _, key := range []string{serial, model, mac, guid} {
			if all[key] = m.State[key].Text; all[key] == "" {
				r.Fatalf("it shows no %s", key)
			}
		}
		return all
	}
	replace := func(serial string, stated map[string]string) nodeapi.Act {
		body := map[string]any{"component": part, "serial": serial}
		if stated != nil {
			body["identity"] = stated
		}
		return nodeapi.Act{Name: "machine-replace", Body: body}
	}
	was := numbers()
	r.do(replace("NEW-1", map[string]string{"mac." + port: was[mac]}))
	is := numbers()
	all := need(r, func(ctx context.Context) (nodeapi.Changes, error) { return r.Node.Changes(ctx, 0) })
	if n := len(all.Changes); n == 0 || all.Changes[n-1].Seq >= all.Seq {
		r.Errorf("it lists every change that it counts by now, up to %d", all.Seq)
	}
	if is[serial] != "NEW-1" || is[model] != was[model] || is[mac] != was[mac] {
		r.Errorf("with its MAC address stated %v became %v", was, is)
	}
	r.do(replace("NEW-2", nil))
	if is = numbers(); is[serial] != "NEW-2" || is[model] != was[model] || is[mac] == was[mac] || is[guid] == was[guid] {
		r.Errorf("with nothing stated %v became %v", was, is)
	}
	r.do(replace("NEW-5", map[string]string{"part-number": "MODEL-2"}), replace("NEW-6", nil))
	if is = numbers(); is[serial] != "NEW-6" || is[model] != "MODEL-2" {
		r.Errorf("with a part number stated, and then another part with none, %v became %v", was, is)
	}
	last := is[serial]
	r.do(nodeapi.Act{Name: "machine-replace", Body: map[string]string{"component": part}})
	if is = numbers(); is[serial] == last || is[serial] == was[serial] || is[mac] == was[mac] || is[model] != "MODEL-2" {
		r.Errorf("with no serial number stated %v became %v", was, is)
	}
	r.do(replace(was[serial], nil))
	if is = numbers(); !maps.Equal(is, was) {
		r.Errorf("with the serial number of the start %v became %v", was, is)
	}
	r.do(nodeapi.Act{Name: "machine-remove", Body: map[string]string{"component": part}}, replace("NEW-3", nil))
	if _, out := need(r, r.Node.Machine).State[statekey.Faulted(part, statekey.FaultAbsent).String()]; out {
		r.Error("a part that was out is still out once it is replaced")
	}
	for what, stated := range map[string]map[string]string{
		"a part number of blanks":   {"part-number": " "},
		"its serial number twice":   {"serial": "NEW-4"},
		"a number that it has not":  {"mac.none": was[mac]},
		"a text that is no address": {"mac." + port: "N/A"},
		"the address of a group":    {"mac." + port: "FF:FF:FF:FF:FF:FF"},
	} {
		r.refused(what, r.Node.Do(r.Context(), replace("NEW-4", stated)), 400, "invalid")
	}
	for what, c := range map[string]struct {
		body   map[string]any
		reason string
	}{
		"a serial number of nothing":        {map[string]any{"component": part, "serial": ""}, "bad-body"},
		"no other numbers":                  {map[string]any{"component": part, "identity": map[string]string{}}, "bad-body"},
		"no serial number for no such part": {map[string]any{"component": "none"}, "bad-body"},
		"no resources":                      {map[string]any{"component": part, "resources": map[string]any{}}, "bad-body"},
		"a resource, which only a controller has": {map[string]any{"component": part,
			"resources": map[string]any{"/redfish/v1/Managers/1": map[string]string{"serial": "NEW-4"}}}, "invalid"},
	} {
		r.refused(what, r.Node.Do(r.Context(), nodeapi.Act{Name: "machine-replace", Body: c.body}), 400, c.reason)
	}
	none := nodeapi.Act{Name: "machine-replace", Body: map[string]string{"component": "none", "serial": "NEW-4"}}
	r.refused("no such part", r.Node.Do(r.Context(), none), 400, "invalid")
	r.holds(map[string]string{serial: "NEW-3"})
}

// GUIDFollows runs what becomes of a GUID that is made from the MAC address of its port, on a rig as TakesReplacement has it: it
// is made from the one that is stated for the new part, and so stays with that.
func GUIDFollows(t *testing.T, start Rig, part, port string) {
	r := &rig{t, start}
	mac, guid := statekey.MAC(part, port).String(), statekey.GUID(part, port).String()
	was := need(r, r.Node.Machine).State
	for serial, stated := range map[string]string{"NEW-1": was[mac].Text, "NEW-2": "02:00:5E:00:30:01"} {
		r.do(nodeapi.Act{Name: "machine-replace", Body: map[string]any{"component": part, "serial": serial,
			"identity": map[string]string{"mac." + port: stated}}})
		is := need(r, r.Node.Machine).State
		if made := hwid.Read(is[guid].Text); hwid.Read(is[mac].Text) != hwid.Read(stated) ||
			!slices.Contains(hwid.Read(stated).GUIDs(), made) ||
			(made == hwid.Read(was[guid].Text)) != (stated == was[mac].Text) {
			r.Errorf("with %s stated for %s the GUID %s became %s", stated, was[mac].Text, was[guid].Text, is[guid].Text)
		}
	}
}
