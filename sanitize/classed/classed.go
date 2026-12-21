// SPDX-License-Identifier: BSD-3-Clause

// Package classed reads the identity values a body holds in the members the embedded base rules class. It is apart from
// sanitize so that what only reads those values need not carry the sanitizer.
package classed

import (
	"sync"

	"github.com/sineferro/tyto/internal/identity"
	"github.com/sineferro/tyto/internal/rules"
)

// Identities calls f for each identity value of a member that the base rules class in body, with the names of the members
// it is under, its own last, which are valid only while f runs. A body that is not JSON gives none.
func Identities(body []byte, f func(o identity.Original, names []string)) {
	_, _ = base().Walk(body, func(h rules.Hit) {
		if h.Kind == rules.Identify {
			f(h.Original, h.Names)
		}
	})
}

var base = sync.OnceValue(func() *rules.Set { return must(rules.New(must(rules.Embedded("base")))) })

func must[T any](v T, err error) T {
	if err != nil {
		panic(err) // the base file is embedded, so it fails only in a broken build
	}
	return v
}
