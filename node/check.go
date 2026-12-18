// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"time"

	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/clock"
)

// Check says whether a node can start the start r: it starts the node as New does, its model and its first life, and stops
// it without binding a listener. Whatever a node refuses at its start, the platform's or the family's profile's, is
// refused here as the node refuses it.
func Check(r *admission.Resolved) error {
	_, err := Remarks(r)
	return err
}

// Remark is what the set of a controller states that its capture makes no thing of, its Text to be read after the set's name.
type Remark struct{ Controller, Text string }

// Remarks checks the start r as Check does, and returns what it remarks on the sets of its controllers: no refusal.
func Remarks(r *admission.Resolved) ([]Remark, error) {
	n, err := start(r, Config{}, clock.NewDriven(time.Unix(0, 0).UTC()))
	if err != nil {
		return nil, err
	}
	if n.model != nil {
		defer n.model.m.Stop()
	}
	if _, _, _, err = n.compose(n.res, n.tree, n.model, 0); err != nil || n.model == nil {
		return nil, err
	}
	return n.model.remarks, nil
}
