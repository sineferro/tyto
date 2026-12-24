// SPDX-License-Identifier: BSD-3-Clause

package admission_test

import (
	"errors"
	"testing"

	"github.com/sineferro/roost/testing/fixtures"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/admission"
)

const (
	levelsFamily = "families/levels.yaml"
	levelsL1     = "platforms/levels/controllers/bmc/L1.yaml"
	levelsL2     = "platforms/levels/controllers/bmc/L2.yaml"
)

// servingIPMI has a set of the levels platform serve IPMI: L1 is bundle b1's, and L2 that of b2 and b3.
func servingIPMI(set string) machines.Change {
	return machines.Replace(set, "stated:", "ipmi: {}\nstated:")
}

// usersAtL2 has the image of L2 say whose the users of IPMI are.
func usersAtL2(users string) machines.Change {
	const last = "withoutDateTime: true}, from: manual}\n"
	return machines.Replace(levelsFamily, last, last+"      ipmi: {users: {value: "+users+", from: manual}}\n")
}

func allSplit() machines.Change {
	return machines.Replace(levelsFamily, "\ndefaults:\n", "\ndefaults:\n  ipmi: {users: {value: split, from: manual}}\n")
}

// Whose the users of IPMI are is one answer of the platform, the same at each of its bundles, that only those which serve
// IPMI give.
func TestResolveIPMIUsers(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		changes []machines.Change
		split   bool
		differ  string
	}{
		{"joined by default", []machines.Change{servingIPMI(levelsL1), servingIPMI(levelsL2)}, false, ""},
		{"split at each", []machines.Change{servingIPMI(levelsL1), servingIPMI(levelsL2), allSplit()}, true, ""},
		{"split, where the one that serves it says so", []machines.Change{servingIPMI(levelsL2), usersAtL2("split")}, true, ""},
		{"joined, where the one that says split serves none", []machines.Change{servingIPMI(levelsL1), usersAtL2("split")},
			false, ""},
		{"split, which no bundle serves", []machines.Change{allSplit()}, false, ""},
		{"two that differ", []machines.Change{servingIPMI(levelsL1), servingIPMI(levelsL2), usersAtL2("split")}, false,
			"b1 joined, b2 split, b3 split"},
		{"two that differ, the first split", []machines.Change{servingIPMI(levelsL1), servingIPMI(levelsL2), allSplit(),
			usersAtL2("joined")}, false, "b1 split, b2 joined, b3 joined"},
		{"two that differ, with no capture to start on", []machines.Change{servingIPMI(levelsL1), servingIPMI(levelsL2),
			usersAtL2("split"), machines.Replace(levelsL1, "{machine: levels}", "{sanitized: far}"),
			machines.Replace(levelsL2, "{machine: levels, on: [l2]}", "{sanitized: far}")}, false,
			"b1 joined, b2 split, b3 split"},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, bundle := range []string{"b1", "b2"} {
				got, err := resolved(t, "levels", bundle, c.changes...)
				if c.differ == "" {
					if err != nil {
						t.Fatal(err)
					}
					if got.SplitUsers() != c.split {
						t.Errorf("at %s the users are split: %v, want %v", bundle, got.SplitUsers(), c.split)
					}
					continue
				}
				wantKind(t, bundle, err, admission.KindUsers, "platforms/levels")
				if d, ok := errors.AsType[*admission.UsersError](err); !ok || d.Error() != c.differ {
					t.Errorf("at %s the cause is %v, want %q", bundle, d, c.differ)
				}
			}
		})
	}
}

// A capture directory shows its set's own image, where the set takes its templates from another: its users are what the
// profile that it is served on, and that the status lists, says.
func TestResolveIPMIUsersOfADirectory(t *testing.T) {
	t.Parallel()
	dir := machines.Crafted(t, servingIPMI(levelsL1), servingIPMI(levelsL2), usersAtL2("split"),
		machines.Replace(levelsL2, "captures: [{machine: levels, on: [l2]}]", "templatesFrom: bmc/L1"))
	for capture, split := range map[*admission.Capture]bool{
		nil: false, {Dir: machines.Named(t, "levels").Crawl(t, fixtures.CrawlDir, "l2")}: true} {
		req := admission.Request{Platform: "levels", Bundle: "b2", Capture: capture}
		if capture != nil {
			req.Family = "levels"
		}
		got, err := admission.Resolve(openRoost(t, dir), req)
		if err != nil {
			t.Fatal(err)
		}
		if got.SplitUsers() != split {
			t.Errorf("with the capture %v the users are split: %v, want %v", capture, got.SplitUsers(), split)
		}
	}
}
