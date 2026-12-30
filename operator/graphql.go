// SPDX-License-Identifier: BSD-3-Clause

package operator

import (
	"cmp"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"net/http"
	"reflect"
	"strconv"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/sineferro/libhootl/api/gqlguard"
)

// Moment is what an answer is of: a life of the node, the last event in it, and the node's time.
type Moment struct {
	Life int       `json:"life"`
	Seq  uint64    `json:"seq"`
	Now  time.Time `json:"now"`
}

const (
	graphqlPath = "graphql"
	graphqlOff  = "graphql-off"
	// maxQuestionBytes is the most the body of a question holds.
	maxQuestionBytes = 32 << 10
)

// errOff is a question to a node that answers none.
var errOff = errors.New("operator: questions are turned off")

// questionBody has the members that clients of GraphQL send. They send null for one that they have not.
type questionBody struct {
	Query         string         `json:"query" minLength:"1"`
	OperationName jsontext.Value `json:"operationName,omitempty"`
	Variables     jsontext.Value `json:"variables,omitempty"`
	Extensions    jsontext.Value `json:"extensions,omitempty"`
}

func (questionBody) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Properties["operationName"] = &huma.Schema{Type: huma.TypeString, Nullable: true}
	for _, name := range []string{"variables", "extensions"} {
		s.Properties[name] = &huma.Schema{Type: huma.TypeObject, Nullable: true, AdditionalProperties: true}
	}
	return s
}

// answeredBody has no members but those that GraphQL has for an answer.
type answeredBody struct {
	Data       json.RawMessage `json:"data"`
	Extensions Moment          `json:"extensions"`
}

func (answeredBody) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Properties["data"] = &huma.Schema{Type: huma.TypeObject, AdditionalProperties: true}
	return s
}

// unansweredBody is the body of every refusal of a question: the word of this API, and what GraphQL has for people.
type unansweredBody struct {
	Reason string            `json:"reason"`
	Errors gqlguard.Mistakes `json:"errors"`
}

func (unansweredBody) TransformSchema(r huma.Registry, s *huma.Schema) *huma.Schema {
	return reasonBody{}.TransformSchema(r, s)
}

func (bl *builder) graphql() {
	b := bl.b
	if b.Structure == nil {
		return
	}
	add(bl, huma.Operation{Method: http.MethodPost, Path: graphqlPath, DefaultStatus: http.StatusOK,
		Metadata: map[string]any{question: true, forReaders: true}}, maxQuestionBytes,
		func(ctx context.Context, in *named[questionBody]) (*reply[answeredBody], error) {
			if b.Ask == nil {
				return nil, unanswered(ctx, errOff)
			}
			var operation string
			var variables map[string]any
			if err := errors.Join(given(in.Body.OperationName, &operation), given(in.Body.Variables, &variables)); err != nil {
				return nil, ErrBody
			}
			data, at, err := b.Ask(ctx, in.Body.Query, operation, variables)
			if err != nil {
				return nil, unanswered(ctx, err)
			}
			return &reply[answeredBody]{answeredBody{data, at}}, nil
		})
}

// given decodes a member that may be left out.
func given(v jsontext.Value, into any) error {
	if len(v) == 0 {
		return nil
	}
	return json.Unmarshal(v, into)
}

// toldKey is the key of a question's *told in its context.
type toldKey struct{}

// told is what the refusal of a question says beyond what any other could.
type told struct {
	word     string
	mistakes gqlguard.Mistakes
}

// unanswered is the refusal of a question for err, of which it tells the writer around it.
func unanswered(ctx context.Context, err error) error {
	no := ctx.Value(toldKey{}).(*told)
	mistakes, are := errors.AsType[gqlguard.Mistakes](err)
	switch {
	case are:
		no.mistakes = mistakes
		return Invalid("bad-question")
	case errors.Is(err, gqlguard.ErrDeep):
		return Invalid("too-deep")
	case errors.Is(err, gqlguard.ErrMuch):
		return Invalid("too-much")
	case errors.Is(err, errOff):
		no.word = graphqlOff
		return err
	}
	return errors.Join(ErrUnavailable, err)
}

// inGraphQL gives the call for questions the form that GraphQL has over HTTP: every refusal has errors, and the type of an
// answer is GraphQL's own for a client that wants it. It stands outside all that keeps the refusals of other calls bare.
func inGraphQL(next http.Handler) http.Handler {
	questions := gqlguard.OverHTTP(next, unansweredFor)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != apiPrefix+graphqlPath {
			next.ServeHTTP(w, r)
			return
		}
		questions.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), toldKey{}, &told{})))
	})
}

// unansweredFor is the body of a refusal, of which body is what any other call would have said.
func unansweredFor(r *http.Request, status int, body []byte) any {
	no := r.Context().Value(toldKey{}).(*told)
	is := unansweredBody{Reason: cmp.Or(no.word, Reason(status, body), words[status]), Errors: no.mistakes}
	if is.Errors == nil {
		is.Errors = gqlguard.Mistakes{{Message: inWords(is.Reason, status)}}
	}
	return is
}

// unansweredTexts are what the refusals say to people that no call lists a reason for.
var unansweredTexts = map[int]string{
	http.StatusUnauthorized:          "The call bears no token of the node's.",
	http.StatusNotFound:              "The path is not one of the node's.",
	http.StatusMethodNotAllowed:      "A question is asked by POST.",
	http.StatusRequestEntityTooLarge: "The body has more than 32768 bytes.",
	http.StatusInternalServerError:   "The node could not answer.",
}

func inWords(reason string, status int) string {
	if t := reasonTexts[reason]; t.status == status {
		return t.text
	}
	return unansweredTexts[status]
}

// answeredInGraphQL gives each answer of op in the document the body and the types that questions have.
func answeredInGraphQL(oapi *huma.OpenAPI, op *huma.Operation) {
	no := &huma.MediaType{Schema: oapi.Components.Schemas.Schema(reflect.TypeFor[unansweredBody](), true, "")}
	for code, r := range op.Responses {
		if code == strconv.Itoa(op.DefaultStatus) {
			r.Content[gqlguard.ContentType] = r.Content["application/json"]
			continue
		}
		r.Content = map[string]*huma.MediaType{"application/json": no, gqlguard.ContentType: no}
	}
}
