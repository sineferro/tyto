// SPDX-License-Identifier: BSD-3-Clause

// Package admitted starts what a roost declares through admission: the tests' way to a resolved start.
package admitted

import (
	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/platform/profile"
	"github.com/sineferro/tyto/roost"
	"github.com/sineferro/tyto/testing/machines"
)

// Resolved is req resolved against the roost at dir, tyto's own test roost where dir is empty.
func Resolved(dir string, req admission.Request) (*admission.Resolved, error) {
	r, err := open(dir)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return admission.Resolve(r, req)
}

// To is how a node moves to another bundle of the platform tree req names, in the roost at dir: admission.To, with the roost
// opened for each move.
func To(dir string, req admission.Request) func(bundle string) (*admission.Resolved, error) {
	return func(bundle string) (*admission.Resolved, error) {
		r, err := open(dir)
		if err != nil {
			return nil, err
		}
		defer r.Close()
		return admission.To(r, req)(bundle)
	}
}

// Families are the families of the roost at dir, tyto's own beside them.
func Families(dir string) (profile.Table, error) {
	if dir == "" {
		var err error
		if dir, err = machines.OwnDir(); err != nil {
			return profile.Table{}, err
		}
	}
	return roost.FamilyTable(dir)
}

// PlatformIn is the platform tree of the roost at dir at bundle.
func PlatformIn(dir, tree, bundle string) (*platform.Platform, error) {
	r, err := open(dir)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return r.Platform(tree, bundle)
}

// open opens the roost at dir, tyto's own test roost where dir is empty.
func open(dir string) (*roost.Roost, error) {
	if dir == "" {
		var err error
		if dir, err = machines.OwnDir(); err != nil {
			return nil, err
		}
	}
	return roost.Open(dir)
}
