// SPDX-License-Identifier: BSD-3-Clause

package operator

import (
	"context"
	"errors"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
)

// maxNumbersBytes is the most that a call to change numbers may hold: all that a large machine gives, sent back.
const maxNumbersBytes = 1 << 20

// Numbers are numbers of the machine's hardware by their names: those of its parts, by the part, and those that the resources of
// its controllers show and no part has, by the path of the resource. Waiting has, of a controller that runs its firmware, the
// names of the numbers that it gets at its next start, by the controller and the path: it states nothing where it is given.
type Numbers struct {
	Parts     map[string]map[string]string   `json:"parts,omitempty"`
	Resources map[string]map[string]string   `json:"resources,omitempty"`
	Waiting   map[string]map[string][]string `json:"waiting,omitempty"`
}

// NumberAt is where a number is: of a part or in a resource, and its name there.
type NumberAt struct{ Part, Resource, Name string }

type locatedError struct {
	at  NumberAt
	err error
}

func (e locatedError) Error() string { return e.err.Error() }
func (e locatedError) Unwrap() error { return e.err }

// At is err, whose answer says which number it is about too, where that is a name that some machine may have.
func At(at NumberAt, err error) error { return locatedError{at, err} }

func (bl *builder) numbers() {
	const path = "machine/identity"
	if bl.b.Numbers != nil {
		op := openRead(path)
		op.OperationID = "machine-identity-read"
		add(bl, op, 0, func(context.Context, *struct{}) (*reply[Numbers], error) {
			return &reply[Numbers]{bl.b.Numbers()}, nil
		})
	}
	if bl.b.Renumber != nil {
		add(bl, huma.Operation{Method: http.MethodPatch, Path: path}, maxNumbersBytes,
			func(_ context.Context, in *named[Numbers]) (*reply[Numbers], error) {
				if len(in.Body.Parts)+len(in.Body.Resources) == 0 {
					return nil, ErrBody
				}
				for _, by := range []map[string]map[string]string{in.Body.Parts, in.Body.Resources} {
					for _, numbers := range by {
						if len(numbers) == 0 {
							return nil, ErrBody
						}
					}
				}
				now, err := bl.b.Renumber(in.Body)
				if err != nil {
					return nil, err
				}
				return &reply[Numbers]{now}, nil
			})
	}
}

// located is where err says that its number is.
func located(err error) NumberAt {
	if e, ok := errors.AsType[locatedError](err); ok {
		return e.at
	}
	return NumberAt{}
}
