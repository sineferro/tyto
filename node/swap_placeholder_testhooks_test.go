// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/operator"
)

const (
	noMAC, noUUID = "00:00:00:00:00:00", "00000000-0000-0000-0000-000000000000"
	bmcSerialAt   = countedBMC + "#/SerialNumber"
	bmcUUIDAt     = countedBMC + "#/UUID"
	bmcMACAt      = nodetest.TheOnlyLAN + "#/MACAddress"
)

// A place of a BMC that the capture has a placeholder at goes with the BMC once it holds a number, whenever it was given that.
func TestBMCPlaceholderReplaced(t *testing.T) {
	t.Parallel()
	served := func(t *testing.T) *replay {
		t.Helper()
		return partedRun(t,
			machines.Replace(countedFile, strings.ToUpper(unitUUID)+", SerialNumber: N/A", "\""+noUUID+"\", SerialNumber: N/A"),
			machines.Replace(countedFile, `      MACAddress: "02:00:5E:00:00:08"`, `      MACAddress: "`+noMAC+`"`))
	}
	places := []string{bmcSerialAt, bmcUUIDAt, bmcMACAt}
	none := map[string]string{bmcSerialAt: "N/A", bmcUUIDAt: noUUID, bmcMACAt: noMAC}
	given := map[string]string{bmcSerialAt: "SYN-BMC-0001", bmcUUIDAt: "0b8f2c1d-4e5a-4b6c-9d7e-8f9a0b1c2d3e",
		bmcMACAt: "02:00:5E:00:40:01"}
	give := func(t *testing.T, r *replay) {
		t.Helper()
		body, err := json.Marshal(operator.Numbers{Resources: map[string]map[string]string{
			countedBMC: {"serial": given[bmcSerialAt], "uuid": given[bmcUUIDAt]}, nodetest.TheOnlyLAN: {"mac": given[bmcMACAt]}}})
		testkit.Must(t, err)
		patched(t, r, string(body))
	}
	reads := func(t *testing.T, r *replay) map[string]string {
		t.Helper()
		out := map[string]string{}
		for _, place := range places {
			path, pointer, _ := strings.Cut(place, "#")
			out[place] = nodetest.ShownText(t, r, path, pointer)
		}
		return out
	}
	replace := func(t *testing.T, r *replay, body string) map[string]string {
		t.Helper()
		adminWant(t, r.n, 204, "POST", replaceAt, body)
		boots(t, r.n)
		return reads(t, r)
	}
	serial := func(s string) string { return fmt.Sprintf(`{"component":"bmc","serial":%q}`, s) }
	for name, before := range map[string]func(*testing.T, *replay){
		"before the first boot": func(*testing.T, *replay) {},
		"after it":              func(t *testing.T, r *replay) { adminWant(t, r.n, 204, "POST", baselineAt, `{}`) },
	} {
		t.Run("given numbers "+name, func(t *testing.T) {
			r := served(t)
			before(t, r)
			give(t, r)
			seen := map[string]bool{noUUID: true, noMAC: true, "N/A": true}
			for _, text := range given {
				seen[text] = true
			}
			for i, body := range []string{theBMC, serial("SYN-BMC-0002"), theBMC} {
				for place, text := range replace(t, r, body) {
					if seen[text] {
						t.Errorf("replacement %d shows %q at %s, which was there before", i+1, text, place)
					}
					seen[text] = true
				}
			}
			second := replace(t, r, serial("SYN-BMC-0002"))
			replace(t, r, theBMC)
			replace(t, r, serial("SYN-BMC-0002"))
			shows(t, "the second one, put in again,", r, second)
		})
	}
	t.Run("the first one's serial number brings back what was set up", func(t *testing.T) {
		r := served(t)
		give(t, r)
		replace(t, r, theBMC)
		replace(t, r, serial(given[bmcSerialAt]))
		shows(t, "the first one", r, given)
	})
	t.Run("one that was given none stays", func(t *testing.T) {
		r := served(t)
		for range 2 {
			replace(t, r, serial("SYN-BMC-0002"))
			shows(t, "another", r, none)
		}
	})
	t.Run("one that was set up over a number stays", func(t *testing.T) {
		r := partedRun(t, machines.Replace(countedFile, "SerialNumber: N/A", "SerialNumber: SYN-BMC-0001"))
		patched(t, r, ofResource(countedBMC, "serial", "N/A"))
		replace(t, r, theBMC)
		shows(t, "another", r, map[string]string{bmcSerialAt: "N/A"})
	})
}
