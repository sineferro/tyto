// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"testing"

	"github.com/sineferro/libhootl/redfish"
	"github.com/sineferro/tyto/controller"
)

// FuzzSettingsPatch sends any body as an Administrator's PATCH of the account service or the session service. A
// refused write leaves the service reading as it did; whatever a write stores, a restore of the controller's state
// takes back.
func FuzzSettingsPatch(f *testing.F) {
	for _, s := range []string{writtenPolicy.body(), `{"MinPasswordLength":21}`, `{"MaxPasswordLength":0}`,
		`{"AccountLockoutThreshold":-1}`, `{"AccountLockoutDuration":1048577}`, `{"MinPasswordLength":"10"}`,
		`{"MinPasswordLength":10.0}`, `{"MinPasswordLength":1e1}`, `{"MinPasswordLength":99999999999999999999}`,
		`{"MinPasswordLength":30,"MaxPasswordLength":40}`, `{"PasswordExpirationDays":10}`, `{}`, ``, `[`,
		setTimeout(45), setTimeout(29), setTimeout(86401), `{"SessionTimeout":null}`, `{"SessionTimeout":-0}`,
		`{"SessionTimeout": 45 }`} {
		f.Add(s, false)
		f.Add(s, true)
	}
	tree := settingsTree(settingsMap, policyA, capturedTimeout)
	f.Fuzz(func(t *testing.T, body string, timeout bool) {
		w := settingsRig(t, families[0], tree)
		path := accountService
		if timeout {
			path = sessionService
		}
		was := w.read(path).Body
		var parsed *controller.Write
		if sets, ok := redfish.ReadPatch([]byte(body)); ok {
			parsed = &controller.Write{Props: sets}
		}
		got := w.writeAs("PATCH", path, []byte(body), parsed)
		if now := w.read(path).Body; got.Status/100 != 2 && !bytes.Equal(now, was) {
			t.Fatalf("the refused PATCH %q (%d) changed %s from %s to %s", body, got.Status, path, was, now)
		}
		if err := settingsRig(t, families[0], tree).sim.Restore(w.sim.Save()); err != nil {
			t.Fatalf("after the PATCH %q (%d) the state does not restore: %v", body, got.Status, err)
		}
	})
}
