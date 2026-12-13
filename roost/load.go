// SPDX-License-Identifier: BSD-3-Clause

package roost

import "github.com/sineferro/tyto/platform/profile"

// FamilyTable is the families tyto holds and, when dir is not empty, those of the roost at dir beside them. A directory that
// is not there is ErrNoDir, and one that is not a roost, or holds a family that cannot be read, is refused in words
// that quote nothing of what it holds.
func FamilyTable(dir string) (profile.Table, error) {
	if dir == "" {
		return profile.Families()
	}
	r, err := Open(dir)
	if err != nil {
		return profile.Table{}, err
	}
	defer r.Close()
	return profile.Families(r.Families())
}
