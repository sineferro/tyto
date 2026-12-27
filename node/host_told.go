// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"time"

	"github.com/sineferro/roost/characterize/admission"
	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine/vm"
)

// Told is what the state port of a start tells the guest of the computer that the BMC powers.
type Told struct {
	Computer string   // "" where the BMC powers none
	State    vm.State // as the machine starts
	may      func(statekey.Key) bool
}

// Tells says whether the port can tell of k while the machine runs, whether or not it does as the machine starts.
func (t *Told) Tells(k statekey.Key) bool { return guestReads(k) && t.may(k) }

// ToldOf is what the guest of a node of the start r would be told. It starts the node as Check does, and refuses what Check
// refuses, and a start of no platform.
func ToldOf(r *admission.Resolved) (*Told, error) {
	n, err := start(r, Config{}, clock.NewDriven(time.Unix(0, 0).UTC()))
	if err != nil {
		return nil, err
	}
	defer n.Close()
	if r.Platform() == nil {
		return nil, ErrConfig
	}
	if _, _, err := n.compose(n.res, n.tree, n.model, 0); err != nil {
		return nil, err
	}
	state, _ := n.hostState()
	return &Told{Computer: n.model.computer, State: state, may: n.model.m.MayHold}, nil
}
