// SPDX-License-Identifier: BSD-3-Clause

package nodetest

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/platform/statekey/statekeytest"

	"github.com/sineferro/tyto/nodeapi"
)

// CardRoost is a copy of tyto's test roost in which Card has a link, and so may sit badly, and the BMC of CardPlatform is a part.
func CardRoost(t *testing.T, roost string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "roost")
	if err := os.CopyFS(dir, os.DirFS(roost)); err != nil {
		t.Fatal(err)
	}
	platform, err := os.OpenRoot(filepath.Join(dir, "platforms", CardPlatform))
	if err != nil {
		t.Fatal(err)
	}
	defer platform.Close()
	const file = "hardware.yaml"
	was, err := platform.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	const parts, power = "\ncomponents:\n", "\npower:\n"
	text := strings.Replace(string(was), parts, parts+"  bmc: {kind: bmc}\n", 1)
	text = strings.Replace(text, power, "\nlinks: {"+Card+": {width: 16}}"+power, 1)
	if err := platform.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// CardAt is where Card shows its serial number in Redfish.
const CardAt = "/redfish/v1/Chassis/1/NetworkAdapters/Nic1"

// TakesNumbers runs how a node gives a part that is in other numbers, and takes them for those of its start, on a rig as
// TakesReplacement has it, whose part may sit badly and whose computer has not booted. The part shows its serial number at the
// resource at.
func TakesNumbers(t *testing.T, start Rig, part, port, at string) {
	r := &rig{t, start}
	serial, model := statekey.Serial(part).String(), statekey.PartNumber(part).String()
	mac, guid := statekey.MAC(part, port).String(), statekey.GUID(part, port).String()
	misseat := statekey.Faulted(part, statekey.FaultMisseat).String()
	state := func() map[string]string {
		t.Helper()
		all := map[string]string{}
		m := need(r, r.Node.Machine)
		for _, key := range []string{serial, model, mac, guid} {
			all[key] = m.State[key].Text
		}
		_, faulty := m.State[misseat]
		all["faulty"] = map[bool]string{true: "yes"}[faulty]
		return all
	}
	parts := func(numbers map[string]string) nodeapi.Act {
		return nodeapi.Act{Name: "machine-identity", Body: map[string]any{"parts": map[string]any{part: numbers}}}
	}
	body := map[string]any{"component": part}
	replace := func(serial string) nodeapi.Act {
		return nodeapi.Act{Name: "machine-replace", Body: map[string]any{"component": part, "serial": serial}}
	}
	baseline := func(again bool) nodeapi.Act {
		return nodeapi.Act{Name: "machine-baseline", Body: map[string]bool{"again": again}}
	}
	const other = "02:00:5E:00:30:01"

	was := state()
	r.do(nodeapi.Act{Name: "machine-misseat", Body: body})
	r.do(parts(map[string]string{"serial": "NEW-1", "mac." + port: other}))
	is := state()
	if is[serial] != "NEW-1" || is[mac] != other || is[model] != was[model] || is[guid] == was[guid] || is["faulty"] != "yes" {
		r.Errorf("with a serial number and a MAC address %v became %v", was, is)
	}
	r.do(nodeapi.Act{Name: "machine-identity", Body: map[string]any{"resources": map[string]any{
		at: map[string]string{"serial": "NEW-2"}}}})
	if is = state(); is[serial] != "NEW-2" || is[mac] != other {
		r.Errorf("with a serial number at a resource it is %v", is)
	}
	setUp := is
	for what, a := range map[string]nodeapi.Act{
		"a number that it has not beside one that it has": parts(map[string]string{"serial": "NEW-3", "mac.none": other}),
		"the address of a group":                          parts(map[string]string{"mac." + port: "FF:FF:FF:FF:FF:FF"}),
	} {
		r.refused(what, r.Node.Do(r.Context(), a), 400, "invalid")
	}
	if is = state(); !maps.Equal(is, setUp) {
		r.Errorf("a refusal had %v become %v", setUp, is)
	}

	var read struct{ Parts map[string]map[string]string }
	raw := need(r, func(ctx context.Context) (json.RawMessage, error) {
		return r.Node.Read(ctx, "machine-identity-read", "")
	})
	err := json.Unmarshal(raw, &read)
	if of := read.Parts[part]; err != nil || of["serial"] != "NEW-2" || of["mac."+port] != other {
		r.Errorf("its numbers read %s, %v", raw, err)
	}
	var shows struct {
		Redfish []struct{ Path, Pointer, Key string }
	}
	raw = need(r, func(ctx context.Context) (json.RawMessage, error) {
		return r.Node.Read(ctx, "machine-presentation", "")
	})
	found := false
	err = json.Unmarshal(raw, &shows)
	for _, row := range shows.Redfish {
		found = found || row.Path == at && row.Pointer == "/SerialNumber" && row.Key == serial
	}
	if !found {
		r.Errorf("nothing says that %s shows %s, %v", at, serial, err)
	}

	r.do(replace("NEW-4"), replace("NEW-2"))
	setUp["faulty"] = ""
	if is = state(); !maps.Equal(is, setUp) {
		r.Errorf("the part that was set up came back as %v, and was %v", is, setUp)
	}
	r.do(baseline(false))
	r.refused("a second baseline", r.Node.Do(r.Context(), baseline(false)), 409, "baseline-frozen")
	r.do(replace("NEW-5"))
	was = state()
	r.do(baseline(true), replace("NEW-6"), replace("NEW-5"))
	if is = state(); !maps.Equal(is, was) {
		r.Errorf("the part of the second baseline came back as %v, and was %v", is, was)
	}
}

// JudgesNumbers runs which numbers a node takes for a part, on a rig as TakesReplacement has it: those that fit as statekey has
// it, and of any other the whole act is refused, be it of new numbers or of a new part.
func JudgesNumbers(t *testing.T, start Rig, part, port string) {
	r := &rig{t, start}
	names := map[statekey.NumberKind]string{statekey.SerialKind: "serial", statekey.PartNumberKind: "part-number",
		statekey.MACKind: "mac." + port, statekey.PortGUIDKind: "guid." + port}
	const most = 1 << 10 // an act of a longer text may be refused by its size
	for i, c := range statekeytest.Numbers {
		name, has := names[c.Kind]
		if !has || c.Was != "" || len(c.Text) > most || !utf8.ValidString(c.Text) { // which JSON cannot say
			continue
		}
		numbers := map[string]string{name: c.Text}
		replace := map[string]any{"component": part, "serial": "NEW-" + strconv.Itoa(i), "identity": numbers}
		if c.Kind == statekey.SerialKind {
			replace = map[string]any{"component": part, "serial": c.Text}
		}
		for _, a := range []nodeapi.Act{
			{Name: "machine-identity", Body: map[string]any{"parts": map[string]any{part: numbers}}},
			{Name: "machine-replace", Body: replace},
		} {
			was := need(r, r.Node.Machine).State
			err := r.Node.Do(r.Context(), a)
			if c.Err == nil {
				if err != nil {
					r.Errorf("%s with %s: %v", a.Name, c.Name, err)
				}
				continue
			}
			r.refused(a.Name+" with "+c.Name, err, 400, "invalid")
			if is := need(r, r.Node.Machine).State; !maps.Equal(is, was) {
				r.Errorf("%s with %s was refused, and changed the machine", a.Name, c.Name)
			}
		}
	}
}
