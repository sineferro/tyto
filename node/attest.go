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

// known refuses a symptom of no word, and a part that no set of the node's model attests, or only that of an emulated HMC.
func (a attests) known(part, symptom string) error {
	if !slices.Contains(platform.Symptoms, symptom) {
		return operator.ErrBody
	}
	by := a.n.attesting(func(p platform.AttestedPart) bool { return p.Part == part })
	switch {
	case len(by) == 0:
		return operator.Invalid("no-attested-part")
	case a.n.behind != nil && slices.Equal(by, []string{string(a.n.behind.id)}):
		return errHMCEmulated
	}
	return nil
}

// attesting are the controllers whose sets in the node's model attest a part that is so.
func (n *Node) attesting(is func(platform.AttestedPart) bool) (ids []string) {
	if n.model == nil {
		return nil
	}
	for id, s := range n.model.pl.Sets {
		if at := s.Capabilities.Attestation; at != nil && slices.ContainsFunc(at.Parts, is) {
			ids = append(ids, id)
		}
	}
	return ids
}

// attestsAny says whether a set of the node's model attests a part.
func (n *Node) attestsAny() bool {
	return len(n.attesting(func(platform.AttestedPart) bool { return true })) > 0
}
