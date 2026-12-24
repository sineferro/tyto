// SPDX-License-Identifier: BSD-3-Clause

package capability_test

import (
	"bytes"
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/testing/machines"
)

// namedPaths are the places a machine's capabilities, as their parameters name them, show state at: the system, where a boot
// or a staged setting works over it, and each resource a parameter names, with what lies below it.
func namedPaths(b *bmc) []string {
	where := func(p string) string {
		p = strings.Replace(p, "{system}", b.system, 1)
		return strings.Replace(p, "{manager}", b.mach.Manager(), 1)
	}
	c := b.caps
	var out []string
	add := func(ps ...string) {
		for _, p := range ps {
			if p != "" {
				out = append(out, where(p))
			}
		}
	}
	if c.BootOverride != nil || c.BootOrder != nil || c.MirroredBootOrder != nil || c.StagedSettings != nil {
		add(b.system)
	}
	if m := c.MirroredBootOrder; m != nil {
		add(m.Resource)
	}
	if s := c.StagedSettings; s != nil {
		add(s.Resource, s.Object, b.system+"/Bios")
	}
	if s := c.StoredSettings; s != nil {
		add(s.Resources...)
	}
	if p := c.PostCode; p != nil {
		add(p.Resource)
	}
	if v := c.VirtualMedia; v != nil {
		add(v.Collection)
	}
	return out
}

// liveState says whether p is an account or a session, or their collection: what the node holds itself, whatever a
// capture of the machine held.
func liveState(p string) bool {
	for _, live := range []string{"/redfish/v1/AccountService/Accounts", "/redfish/v1/SessionService/Sessions"} {
		if p == live || strings.HasPrefix(p, live+"/") {
			return true
		}
	}
	return false
}

// clockAt is the one time in a body that runs, in a log's service.
var clockAt = regexp.MustCompile(`"DateTime": ?"[^"]*"`)

// Before any write every resource of the capture the capabilities do not name reads as captured, byte for byte, but for the
// clock that the service of a log the controller grows shows.
func TestCapturedBytes(t *testing.T) {
	machines.Each(t, []string{"reset"}, func(t *testing.T, m *machines.M) {
		b := bmcOf(t, m)
		named, compared := namedPaths(b), 0
		for p, want := range b.tree.Files {
			if liveState(p) || slices.ContainsFunc(named, func(n string) bool {
				return p == n || strings.HasPrefix(p, n+"/")
			}) {
				continue // accounts and sessions are live state, and a capability shows what the machine holds in its resources
			}
			compared++
			a := b.send("GET", p, "", admin)
			if l := b.caps.EventLog; l != nil && slices.ContainsFunc(slices.Collect(maps.Values(l.Logs)),
				func(m platform.LogModel) bool { return strings.Replace(m.Service, "{system}", b.system, 1) == p }) {
				want = clockAt.ReplaceAll(want, clockAt.Find(a.Body))
			}
			if a.Status != 200 || !bytes.Equal(a.Body, want) {
				t.Errorf("GET %s = %d %s, want the captured bytes %s", p, a.Status, a.Body, want)
			}
		}
		if compared == 0 {
			t.Error("the machine holds no resource the capabilities leave alone")
		}
		// What the exemption leaves out is still served: the collections answer, and no session is listed before a login.
		for _, live := range []string{"/redfish/v1/AccountService/Accounts", "/redfish/v1/SessionService/Sessions"} {
			if _, held := b.tree.Files[live]; !held {
				continue
			}
			a := b.send("GET", live, "", admin)
			if a.Status != 200 {
				t.Errorf("GET %s = %d %s, want 200", live, a.Status, a.Body)
			}
			var coll struct{ Members []json.RawMessage }
			if strings.HasSuffix(live, "/Sessions") && (json.Unmarshal(a.Body, &coll) != nil || len(coll.Members) != 0) {
				t.Errorf("GET %s lists %s under basic authentication, want no member", live, a.Body)
			}
		}
	})
}
