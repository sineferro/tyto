// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"slices"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/operator"
)

// attests is the node's attestation as the operator acts on it.
type attests struct{ n *Node }

// Arm arms symptom on part: a part no set of the node attests, a symptom of no word, or a node with no model to attest,
// is a bad request.
func (a attests) Arm(part, symptom string) error {
	a.n.opmu.Lock()
	defer a.n.opmu.Unlock()
	if err := a.known(part, symptom); err != nil {
		return err
	}
	serial, _ := a.n.model.m.View().Value(statekey.Serial(part))
	a.n.att.Armed.Arm(part, symptom, serial.Text)
	return nil
}

// Clear clears symptom on part, whether or not it stands.
func (a attests) Clear(part, symptom string) error {
	a.n.opmu.Lock()
	defer a.n.opmu.Unlock()
	if err := a.known(part, symptom); err != nil {
		return err
	}
	a.n.att.Armed.Clear(part, symptom)
	return nil
}

// Root is the test CA's root, PEM; nil where the node runs none.
func (a attests) Root() []byte {
	if a.n.att.CA == nil {
		return nil
	}
	return a.n.att.CA.Root()
}

// known refuses a symptom of no word, and a part that no set of the node's model attests.
func (a attests) known(part, symptom string) error {
	switch {
	case !slices.Contains(platform.Symptoms, symptom):
		return operator.ErrBody
	case !a.n.attests(func(p platform.AttestedPart) bool { return p.Part == part }):
		return operator.Invalid("no-attested-part")
	}
	return nil
}

// attests says whether a set of the node's model attests a part that is so.
func (n *Node) attests(is func(platform.AttestedPart) bool) bool {
	if n.model == nil {
		return false
	}
	for _, s := range n.model.pl.Sets {
		if at := s.Capabilities.Attestation; at != nil && slices.ContainsFunc(at.Parts, is) {
			return true
		}
	}
	return false
}

// attestsAny says whether a set of the node's model attests a part.
func (n *Node) attestsAny() bool { return n.attests(func(platform.AttestedPart) bool { return true }) }
