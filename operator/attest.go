// SPDX-License-Identifier: BSD-3-Clause

package operator

import (
	"context"
)

// Attestation is the node's attestation as the operator acts on it: it arms and clears a symptom on a part one of the
// controllers attests, refusing a part none attests and a symptom of no word, and gives the test CA's root.
type Attestation interface {
	Arm(part, symptom string) error
	Clear(part, symptom string) error
	// Root is the test CA's root certificate, PEM; nil where the node runs none.
	Root() []byte
}

// symptomBody is a symptom of a part, as an arm or a clear names it.
type symptomBody struct {
	Part    string `json:"part" minLength:"1"`
	Symptom string `json:"symptom" minLength:"1"`
}

// rootBody is the test CA's root certificate, PEM.
type rootBody struct {
	Root string `json:"root"`
}

func (bl *builder) attestation() {
	a := bl.b.Attestation
	if a == nil {
		return
	}
	add(bl, post("attestation/arm"), maxActBytes, func(_ context.Context, in *named[symptomBody]) (*ack, error) {
		return nil, a.Arm(in.Body.Part, in.Body.Symptom)
	})
	add(bl, post("attestation/clear"), maxActBytes, func(_ context.Context, in *named[symptomBody]) (*ack, error) {
		return nil, a.Clear(in.Body.Part, in.Body.Symptom)
	})
	if root := a.Root(); root != nil {
		add(bl, openRead("attestation/root"), 0, func(context.Context, *struct{}) (*reply[rootBody], error) {
			return &reply[rootBody]{rootBody{string(root)}}, nil
		})
	}
}
