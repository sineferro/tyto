// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"errors"
	"testing"

	"github.com/sineferro/roost/characterize/admission"
	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/node/blueprint"
)

// A start on a family that names accounts by their users is refused where one that it is given has a name that makes no path.
func TestAccountsByName(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]admission.Kind{"root": {}, "a b": blueprint.KindAccount} {
		cfg := levelRig(t, "relay", machines.Replace("families/relayed.yaml", "  sessions:\n",
			"  sessions:\n    accountsByName: {value: true, from: manual}\n"))
		cfg.Accounts = append(cfg.Accounts, controller.Account{UserName: name, Password: "pw-n-13579", RoleID: "Administrator"})
		n, err := cfg.New(t, clock.NewDriven(epoch))
		if err == nil {
			n.Close()
		}
		if got := refusalKind(err); got != want || errors.Is(err, controller.ErrAccountName) != (want != admission.Kind{}) {
			t.Errorf("an account of %q: New = %v, want kind %q", name, err, want)
		}
	}
}
