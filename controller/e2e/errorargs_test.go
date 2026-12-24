// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"strings"
	"testing"

	"github.com/sineferro/roost/platform/profile"
)

// TestArgumentsSubstituteInOnePass pins that an argument holding a placeholder is carried as written, in each
// envelope: a ResetType of "%2" stands for itself in the message, not for the property named after it.
func TestArgumentsSubstituteInOnePass(t *testing.T) {
	want := "The value '%2' for the property 'ResetType' is not in the list of acceptable values."
	for _, env := range []profile.Envelope{profile.Wrapped, profile.Direct} {
		w := writeRigWith(t, families[1], profile.Errors{Envelope: profile.Value[profile.Envelope]{V: env},
			Code: direct.Code, MessageID: direct.MessageID}, tagged(), managing(t, managerAt))
		got := w.write("POST", managerResetAt, `{"ResetType":"%2"}`)
		if got.Status != formsB.NotInList.V.Status {
			t.Fatalf("envelope %v: the refusal = %d %s", env, got.Status, got.Body)
		}
		if !strings.Contains(string(got.Body), `"Message":"`+want+`"`) {
			t.Errorf("envelope %v: body %s, want the message %q", env, got.Body, want)
		}
	}
}
