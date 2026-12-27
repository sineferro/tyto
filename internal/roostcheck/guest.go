// SPDX-License-Identifier: BSD-3-Clause

package roostcheck

import (
	"errors"

	"github.com/sineferro/roost/characterize/admission"
	"github.com/sineferro/roost/format/roostdir"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/internal/guestfile"
	"github.com/sineferro/tyto/node"
)

// Guest is the machine of the start req of r as the guest of its computer is to be shown it. A start that serve would refuse
// is refused in the words that roost check has for it.
func Guest(r *roostdir.Roost, req admission.Request) (*guestfile.Machine, error) {
	res, err := admission.Resolve(r, req)
	var told *node.Told
	if err == nil {
		told, err = node.ToldOf(res)
	}
	var ref *admission.Refusal
	switch {
	case errors.As(err, &ref):
		return nil, Refused(ref)
	case err != nil:
		return nil, ErrInternal
	}
	pl := res.Platform()
	return &guestfile.Machine{Tree: res.Tree(), Bundle: res.Bundle(), Hardware: &pl.Hardware, PCI: pl.PCI[told.Computer],
		Tells: told.Tells, Text: func(k statekey.Key) string { return told.State.All[k.String()] }}, nil
}
