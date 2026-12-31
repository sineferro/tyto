// SPDX-License-Identifier: BSD-3-Clause

package operator

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller/pins"
	"github.com/sineferro/tyto/nodeapi/bodies"
)

// Tokens are those that the operator API takes at one moment: Admin may do everything, and each of Readers only read.
type Tokens struct {
	Admin   string
	Readers []string
}

// everythingKey marks, in its context, a request that may do everything: one that bears the admin's token, or one that the
// program makes of itself, which bears none. No request off a connection comes with it.
type everythingKey struct{}

func mayDoEverything(ctx context.Context) bool { return ctx.Value(everythingKey{}) != nil }

func withEverything(ctx context.Context) context.Context {
	return context.WithValue(ctx, everythingKey{}, true)
}

// Withheld is why a value cannot be read by a token that may only read: it may be a secret that a client gave.
const Withheld = "withheld"

// secretive says whether the value of key may be a secret: a setting can be a password, which the machine holds as it was
// given, and the address of an image can have one in it.
func secretive(key string) bool {
	switch statekey.Key(key).Class() {
	case statekey.StagedKey, statekey.SettingKey, statekey.MediaKey:
		return true
	}
	return false
}

// ValuesFor is state as the request of ctx may read it. It leaves state as it is.
func ValuesFor(ctx context.Context, state []bodies.MachineValue) []bodies.MachineValue {
	if mayDoEverything(ctx) {
		return state
	}
	state = slices.Clone(state)
	for i := range state {
		state[i] = withheld(state[i])
	}
	return state
}

func withheld(v bodies.MachineValue) bodies.MachineValue {
	if v.Value != nil && secretive(v.Key) {
		v.Value, v.Validity = nil, Withheld
	}
	return v
}

func changesFor(ctx context.Context, changes []bodies.MachineChange) []bodies.MachineChange {
	if mayDoEverything(ctx) {
		return changes
	}
	changes = slices.Clone(changes)
	for i := range changes {
		changes[i].MachineValue = withheld(changes[i].MachineValue)
	}
	return changes
}

// seedFor is the seed for the request of ctx. Who knows it can work out the token of every session over Redfish, and so write
// to the node.
func (bl *builder) seedFor(ctx context.Context) string {
	if mayDoEverything(ctx) {
		return bl.b.Seed
	}
	return ""
}

// pinsFor are the pins without their values for a token that may only read: a client can have written them, where a replay
// keeps what is written as pins.
func pinsFor(ctx context.Context, held []pins.Pin) []pins.Pin {
	if mayDoEverything(ctx) {
		return held
	}
	held = slices.Clone(held)
	for i := range held {
		held[i].Value = json.RawMessage("null")
	}
	return held
}

func desyncFor(ctx context.Context, d *desyncStatus) *desyncStatus {
	if d == nil || mayDoEverything(ctx) {
		return d
	}
	out := &desyncStatus{slices.Clone(d.Controllers)}
	for i := range out.Controllers {
		differs := slices.Clone(out.Controllers[i].Differs)
		for j := range differs {
			if secretive(differs[j].Key) {
				differs[j].Truth, differs[j].Belief = nil, nil
			}
		}
		out.Controllers[i].Differs = differs
	}
	return out
}
