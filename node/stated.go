// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sineferro/roost/identity"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/ingest/replica"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/node/blueprint"
)

// Why a number may not be stated, beside what machine.Parts says of its text.
var (
	ErrNoNode = errors.New("the run serves no node of this number")
	ErrNoPart = errors.New("the platform gives no part of this name a number")
	ErrKept   = errors.New("another part has the address in the capture and keeps it")
	ErrShared = errors.New("the capture has one number for this and for another, which is the one to state")
	ErrPlace  = errors.New("the capture has one number for this and for a place that no row names")
	ErrTwice  = errors.New("the address is stated of another part or port too")
)

// StatedError is a number stated that a node cannot have. It names the number and does not tell it.
type StatedError struct {
	Node       int
	Part, Name string // empty where the ones before them are what is wrong
	Err        error
}

func (e *StatedError) Error() string {
	at := fmt.Sprintf("node %d", e.Node)
	for _, name := range []string{e.Part, e.Name} {
		if name != "" {
			at += fmt.Sprintf(", %q", name)
		}
	}
	return at + ": " + e.Err.Error()
}

func (e *StatedError) Unwrap() error { return e.Err }

// ofStated is err as the refusal of a number stated of the node where that is what no FRU inventory device can hold.
func ofStated(node int, err error) error {
	unfit, ok := errors.AsType[*blueprint.NumberError](err)
	if !ok {
		return err
	}
	return statedAt(node, unfit.Key, fmt.Errorf("IPMI cannot show it: %w", unfit.Err))
}

func statedAt(node int, k statekey.Key, err error) *StatedError {
	part, name, _ := strings.Cut(k.Name(), ".")
	return &StatedError{node, part, name, err}
}

// statedNumbers are the numbers given of the nodes of, by the keys of their parts, or a StatedError for the first that cannot be.
// bp is the nodes' blueprint, nil where they are not modelled.
func statedNumbers(of replica.Nodes, given map[int]map[string]map[string]string,
	bp *blueprint.Blueprint) (map[int]map[statekey.Key]string, error) {
	type holder struct {
		node int
		part string
		kind statekey.NumberKind
	}
	out, held := map[int]map[statekey.Key]string{}, map[string]holder{}
	for _, node := range slices.Sorted(maps.Keys(given)) {
		if node < of.First || node >= of.First+of.Count {
			return nil, &StatedError{Node: node, Err: ErrNoNode}
		}
		out[node] = map[statekey.Key]string{}
		for _, part := range slices.Sorted(maps.Keys(given[node])) {
			if !platform.IsName(part) || bp == nil {
				return nil, &StatedError{Node: node, Part: part, Err: ErrNoPart}
			}
			for _, name := range slices.Sorted(maps.Keys(given[node][part])) {
				k, text := statekey.Quantity(part+"."+name), given[node][part][name]
				err := of.Parts.Check(k, text)
				_, kind, _ := k.Identity()
				if _, number := of.Parts.Number(k, text); err == nil && kind != statekey.SerialKind && kind != statekey.UUIDKind {
					// One port's GUID may be the card's own too, and is made from the port's address.
					a, ok := identity.CardAddressIn(number, number)
					by := holder{node, part, kind}
					was, twice := held[a.String()]
					if twice && (was.node != node || was.part != part || was.kind == kind) {
						err = ErrTwice
					}
					if ok {
						held[a.String()] = by
					}
				}
				if errors.Is(err, machine.ErrNoRow) {
					if by, shared := bp.SharedBy(k); shared {
						other, name, _ := strings.Cut(by.Name(), ".")
						err = fmt.Errorf("%w: %q, %q", ErrShared, other, name)
						if named, _, _ := by.Identity(); named == "" {
							err = fmt.Errorf("%w: %s", ErrPlace, by.Name())
						}
					} else if !of.Parts.Has(part) {
						return nil, &StatedError{Node: node, Part: part, Err: ErrNoPart}
					}
				}
				if err != nil {
					return nil, &StatedError{node, part, name, err}
				}
				out[node][k] = text
			}
		}
		if k, kept := of.Parts.Kept(out[node]); kept && !of.Drawn {
			return nil, statedAt(node, k, ErrKept)
		}
	}
	return out, nil
}
