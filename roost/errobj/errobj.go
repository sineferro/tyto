// SPDX-License-Identifier: BSD-3-Clause

// Package errobj builds the error object of a machine's failure from the Base registry. It is apart from roost so that the
// packages that read a roost need not carry the registry.
package errobj

import (
	"errors"
	"strconv"
	"strings"

	"github.com/sineferro/tyto/platform/registry"
	"github.com/sineferro/tyto/roost"
)

// The refusals of Of.
var (
	ErrNoCode    = errors.New("errobj: an error with no code or message")
	ErrNoMessage = errors.New("errobj: an error naming no Base registry message")
)

// Of is the machine's error object, for a code and a Base registry message with its arguments; ${path} in one is the
// path asked for. Each argument stands as written in the message.
func Of(x *roost.Expanded, e *roost.ErrorObject, path string) ([]byte, error) {
	if e.Code == "" || e.MessageID == "" {
		return nil, ErrNoCode
	}
	m, ok := registry.Lookup(e.MessageID)
	if !ok {
		return nil, ErrNoMessage
	}
	args := make([]any, len(e.Args))
	pairs := make([]string, 0, 2*len(args))
	for i, a := range e.Args {
		a = strings.ReplaceAll(a, "${path}", path)
		args[i] = a
		pairs = append(pairs, "%"+strconv.Itoa(i+1), a)
	}
	// One pass, so an argument holding a placeholder is not substituted in turn.
	text := strings.NewReplacer(pairs...).Replace(m.Text)
	env := x.ErrorCodes
	return roost.Encode(roost.Object{{Name: "error", Value: roost.Object{{Name: "code", Value: env.Code + e.Code},
		{Name: "message", Value: env.Message}, {Name: "@Message.ExtendedInfo", Value: []any{roost.Object{
			{Name: "MessageId", Value: env.MessageID + e.MessageID}, {Name: "Severity", Value: m.Severity},
			{Name: "Resolution", Value: m.Resolution}, {Name: "Message", Value: text}, {Name: "MessageArgs", Value: args},
			{Name: "RelatedProperties", Value: []any{}}}}}}}}, roost.AnswerStyle{}), nil
}

// For is Of for x, as the function Records takes.
func For(x *roost.Expanded) func(e *roost.ErrorObject, path string) ([]byte, error) {
	return func(e *roost.ErrorObject, path string) ([]byte, error) { return Of(x, e, path) }
}
