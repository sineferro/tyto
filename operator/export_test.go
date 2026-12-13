// SPDX-License-Identifier: BSD-3-Clause

package operator

import (
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
)

// Registered is one operation of the API, as the gate and the document hold it.
type Registered struct {
	ID, Method, Path string
	Max              int64         // the cap the gate holds the body to
	Timeout          time.Duration // what Huma will give the body to arrive, as it holds the operation
}

// Registrations builds the API over b with its registration steps in the order arrange leaves them, and lists its
// operations by path.
func Registrations(token string, b Backend, arrange func([]func())) (http.Handler, []Registered) {
	bl := newBuilder(b)
	steps := bl.steps()
	arrange(steps)
	for _, r := range steps {
		r()
	}
	documents.Clear() // described afresh, so the order the steps ran in is what the document is made of
	h := bl.handler(token)
	var out []Registered
	for path, item := range bl.api.OpenAPI().Paths {
		for _, op := range []*huma.Operation{item.Get, item.Post, item.Put} {
			if op != nil {
				out = append(out, Registered{op.OperationID, op.Method, path, bl.table[path].max, op.BodyReadTimeout})
			}
		}
	}
	slices.SortFunc(out, func(a, b Registered) int { return strings.Compare(a.Path, b.Path) })
	return h, out
}
