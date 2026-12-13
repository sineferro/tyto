// SPDX-License-Identifier: BSD-3-Clause

package machines_test

import (
	"slices"
	"testing"
)

func TestUnreached(t *testing.T) {
	t.Parallel()
	t.Run("the mockup's four orphans are the resources no followed link reaches", func(t *testing.T) {
		want := []string{
			"/redfish/v1/AccountService/Accounts/2",
			"/redfish/v1/Chassis/1U/Sensors/CPU1Power",
			"/redfish/v1/Systems/437XR1138R2/SecureBoot/SecureBootDatabases/dbDefault/Signatures/1",
			"/redfish/v1/Systems/437XR1138R2/SecureBoot/SecureBootDatabases/dbxDefault/Signatures/1",
		}
		if got := ours(t, "public-rackmount1").Unreached(t); !slices.Equal(got, want) {
			t.Errorf("unreached %v, want %v", got, want)
		}
	})
	t.Run("a machine whose resources are all linked has none unreached", func(t *testing.T) {
		for _, name := range []string{"plain", "relay", "stage"} {
			if got := ours(t, name).Unreached(t); len(got) != 0 {
				t.Errorf("machine %s: unreached %v, want none", name, got)
			}
		}
	})
}
