// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"time"

	"github.com/sineferro/roost/characterize/admission"
	"github.com/sineferro/roost/clock"
	"github.com/sineferro/tyto/node/blueprint"
)

// Check says whether a node can start the start r: it starts the node as New does, its model and its first life, and stops
// it without binding a listener. Whatever a node refuses at its start, the platform's or the family's profile's, is
// refused here as the node refuses it.
func Check(r *admission.Resolved) error {
	_, err := Remarks(r)
	return err
}

// Remarks checks the start r as Check does, and returns what it remarks on the sets of its controllers and on the BMC's
// family: no refusal.
func Remarks(r *admission.Resolved) ([]blueprint.Remark, error) {
	n, err := start(r, Config{}, clock.NewDriven(time.Unix(0, 0).UTC()))
	if err != nil {
		return nil, err
	}
	defer n.Close()
	_, c, err := n.compose(n.res, n.tree, n.model, 0)
	if err != nil {
		return nil, err
	}
	return c.Remarks, nil
}
