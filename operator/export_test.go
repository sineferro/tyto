// SPDX-License-Identifier: BSD-3-Clause

package operator

import (
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"
)

// Registered is one operation of the API, as the gate and the document hold it.
type Registered struct {
	ID, Method, Path string
	Max              int64         // the cap the gate holds the body to
	Timeout          time.Duration // what Huma will give the body to arrive, as it holds the operation
	Readers          bool          // a token that may only read is enough
}

// Undescribed is n APIs over b, whose routes no document made so far describes, and what makes the document of each.
func Undescribed(token func() Tokens, b Backend, n int) (hs []http.Handler, documentOf []func() []byte) {
	apis.Clear()
	for range n {
		bl := newBuilder(b)
		for _, r := range bl.steps() {
			r()
		}
		h, a := bl.handler(token)
		hs, documentOf = append(hs, h), append(documentOf, a.document)
	}
	return hs, documentOf
}

// Documents is how many documents have been made.
func Documents() int {
	n := 0
	apis.Range(func(_, a any) bool {
		if a.(func() *api)().doc != nil {
			n++
		}
		return true
	})
	return n
}

// Forget has the vocabulary of the acts built afresh by whatever next needs it.
func Forget() { built.once, built.v = sync.Once{}, nil }

// Vocabulary is the vocabulary of the acts as built so far: nil for none, and one value for each building of it.
func Vocabulary() any {
	if built.v == nil {
		return nil
	}
	return built.v
}

// Registrations builds the API over b with its registration steps in the order arrange leaves them, and lists its
// operations by path.
func Registrations(token func() Tokens, b Backend, arrange func([]func())) (http.Handler, []Registered) {
	bl := newBuilder(b)
	steps := bl.steps()
	arrange(steps)
	for _, r := range steps {
		r()
	}
	apis.Clear() // registered afresh, so the order the steps ran in is what the document is made of
	h, a := bl.handler(token)
	var out []Registered
	for path, item := range a.OpenAPI().Paths {
		for _, op := range []*huma.Operation{item.Get, item.Post, item.Put, item.Patch} {
			if op != nil {
				at := strings.Replace(path, "{name}", "hot", 1) // a name, as a client asks
				out = append(out, Registered{op.OperationID, op.Method, at, bl.table[path][op.Method].max,
					op.BodyReadTimeout, bl.table[path][op.Method].forReaders})
			}
		}
	}
	slices.SortFunc(out, func(a, b Registered) int { return strings.Compare(a.Path+a.Method, b.Path+b.Method) })
	return h, out
}

// Texts names what there is a text for, as TestDocumentTexts looks for it in the document.
func Texts() []string {
	var out []string
	for id, c := range callTexts {
		out = append(out, id)
		for name := range c.params {
			out = append(out, id+"."+name)
		}
		for word := range c.means {
			out = append(out, id+" reason "+word)
		}
	}
	for schema, members := range fieldTexts {
		for member := range members {
			out = append(out, "member "+schema+"."+member)
		}
	}
	for word := range reasonTexts {
		out = append(out, "reason "+word)
	}
	for _, g := range groups {
		out = append(out, "group "+g.Name)
	}
	return out
}

// Refusals are the reasons that the texts of each call have it list.
func Refusals() map[string][]string {
	out := map[string][]string{}
	for id, c := range callTexts {
		out[id] = c.refuses
	}
	return out
}
