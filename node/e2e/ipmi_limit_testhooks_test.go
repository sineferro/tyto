// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/net/rmcp"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller/ipmitable"
)

// The status has the channel's limit that is in force, and says whether a client set it.
func TestIPMILimitInValidity(t *testing.T) {
	t.Parallel()
	for name, stated := range map[string]string{"surface": "administrator from provisional", "counted": "operator from manual"} {
		n, err := levelRig(t, name).New(t, clock.NewDriven(time.Unix(0, 0)))
		testkit.Must(t, err)
		shows := func(what, want string) {
			t.Helper()
			var got []string
			for _, s := range n.Validity().Source {
				if s.Name == "IPMI channel limit" {
					got = append(got, s.Value.(string)+" from "+s.From)
				}
			}
			if !slices.Equal(got, []string{want}) {
				t.Errorf("%s, %s: %q, want %q", name, what, got, want)
			}
		}
		set := func(level rmcp.Privilege) {
			testkit.Must(t, n.Sim().IPMITable(t.Context(), func() error { return nil }).SetChannel(
				func(active, kept *ipmitable.ChannelAccess) bool {
					active.Limit, kept.Limit = level, rmcp.PrivilegeCallback
					return true
				}))
		}
		_, before := n.Sim().IPMITable(t.Context(), nil).Channel()
		shows("as stated", stated)
		set(rmcp.PrivilegeUser)
		shows("set", "user from client")
		set(before.Limit)
		shows("set as stated", stated)
	}
}
