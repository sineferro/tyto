// SPDX-License-Identifier: BSD-3-Clause

package admission

import (
	"maps"
	"slices"
	"strings"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
)

// UsersError is how the bundles of a tree that serve IPMI differ in whose its users are.
type UsersError struct{ bundles []string }

// Error is each of the bundles, by name, with what its family says.
func (e *UsersError) Error() string { return strings.Join(e.bundles, ", ") }

// ipmiUsers is whose the users of the BMC's IPMI are on pl, the tree at where, as the profiles served at its bundles that
// serve IPMI say. Nothing says how a controller turns one form into the other as a node moves between two, so bundles that
// differ are refused. It is zero where none serves IPMI.
func ipmiUsers(table profile.Table, pl *platform.Platform, where string) (profile.IPMIUsers, error) {
	var users profile.IPMIUsers
	var said []string
	differ := false
	sets := pl.IPMISets(string(answerer.BMC))
	for _, b := range slices.Sorted(maps.Keys(sets)) {
		key := profile.Key{Family: pl.Topology.Controllers[string(answerer.BMC)].Family}
		if k := sets[b].ReferenceKey; k != nil {
			key.Line, key.Channel, key.Version = k.Image.Line, k.Image.Channel, k.Image.Version
		}
		p, _ := table.Select(key)
		differ = differ || said != nil && p.IPMI.Users.V != users
		users = p.IPMI.Users.V
		said = append(said, b+" "+users.String())
	}
	if differ {
		return 0, refuse(KindUsers, where, &UsersError{said})
	}
	return users, nil
}

// SplitUsers says whether the users of the BMC's IPMI are a table of their own: at each bundle of the platform alike, and
// at no bundle of one that serves no IPMI.
func (r *Resolved) SplitUsers() bool {
	if r.pl == nil {
		return false
	}
	// A capture directory may show another image than the capture its set takes its templates from, and so have another
	// profile; a node that serves one stays at its bundle.
	if s := r.pl.Sets[string(answerer.BMC)]; s != nil && s.IPMI != nil {
		return r.sel.Profile.IPMI.Users.V == profile.Split
	}
	return r.users == profile.Split
}
