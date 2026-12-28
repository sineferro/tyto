// SPDX-License-Identifier: BSD-3-Clause

package operator

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"mime"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
)

// Why a question in GraphQL has no answer, beside Mistakes.
var (
	ErrDeep = errors.New("operator: the question goes too deep")
	ErrMuch = errors.New("operator: the question visits too much")
)

// Mistakes is a question that is none of the schema's.
type Mistakes []Mistake

func (Mistakes) Error() string { return "operator: the question does not fit the schema" }

// Mistake is one, in the form that GraphQL has for it.
type Mistake struct {
	Message   string     `json:"message"`
	Locations []Location `json:"locations,omitempty"`
}

// Location is a place in a question, from 1.
type Location struct {
	Line   int `json:"line"`
	Column int `json:"column"`
}

// Moment is what an answer is of: a life of the node, the last event in it, and the node's time.
type Moment struct {
	Life int       `json:"life"`
	Seq  uint64    `json:"seq"`
	Now  time.Time `json:"now"`
}

const (
	graphqlPath = "graphql"
	graphqlType = "application/graphql-response+json"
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
	Reason string   `json:"reason"`
	Errors Mistakes `json:"errors"`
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
	mistakes Mistakes
}

// unanswered is the refusal of a question for err, of which it tells the writer around it.
func unanswered(ctx context.Context, err error) error {
	no := ctx.Value(toldKey{}).(*told)
	mistakes, are := errors.AsType[Mistakes](err)
	switch {
	case are:
		no.mistakes = mistakes
		return Invalid("bad-question")
	case errors.Is(err, ErrDeep):
		return Invalid("too-deep")
	case errors.Is(err, ErrMuch):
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
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != apiPrefix+graphqlPath {
			next.ServeHTTP(w, r)
			return
		}
		no := &told{}
		q := &questionWriter{ResponseWriter: w, own: wantsGraphQL(strings.Join(r.Header.Values("Accept"), ","))}
		next.ServeHTTP(q, r.WithContext(context.WithValue(r.Context(), toldKey{}, no)))
		q.refuse(no)
	})
}

// wantsGraphQL says whether a client names GraphQL's type, and wants JSON's no more than that.
func wantsGraphQL(accept string) bool {
	its, plain, closest := 0., 0., 0
	for one := range strings.SplitSeq(accept, ",") {
		name, with, err := mime.ParseMediaType(one)
		if err != nil {
			continue
		}
		q := 1.
		if text, is := with["q"]; is {
			q, _ = strconv.ParseFloat(text, 64) //nolint:errcheck // 0 for none
		}
		if name == graphqlType {
			its = q
		}
		if near := 1 + slices.Index([]string{"*/*", "application/*", "application/json"}, name); near > closest {
			plain, closest = q, near
		}
	}
	return its > 0 && its >= plain
}

type questionWriter struct {
	http.ResponseWriter
	own     bool // answer with GraphQL's type
	refused int  // the status of a refusal, 0 for none
	body    []byte
}

// Unwrap is for http.ResponseController, by which a body has its time.
func (w *questionWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *questionWriter) WriteHeader(status int) {
	if status >= http.StatusBadRequest {
		w.refused = status
		return
	}
	w.typed()
	w.ResponseWriter.WriteHeader(status)
}

func (w *questionWriter) Write(b []byte) (int, error) {
	if w.refused == 0 {
		return w.ResponseWriter.Write(b)
	}
	w.body = append(w.body, b...)
	return len(b), nil
}

func (w *questionWriter) typed() {
	kind := "application/json"
	if w.own {
		kind = graphqlType
	}
	w.Header().Set("Content-Type", kind)
}

// refuse writes the refusal that was held, where there is one.
func (w *questionWriter) refuse(no *told) {
	if w.refused == 0 {
		return
	}
	is := unansweredBody{Reason: cmp.Or(no.word, Reason(w.refused, w.body), words[w.refused]), Errors: no.mistakes}
	if is.Errors == nil {
		is.Errors = Mistakes{{Message: inWords(is.Reason, w.refused)}}
	}
	w.typed()
	w.ResponseWriter.WriteHeader(w.refused)
	var b bytes.Buffer
	_ = marshal(&b, is) // texts alone
	_, _ = w.ResponseWriter.Write(b.Bytes())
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
			r.Content[graphqlType] = r.Content["application/json"]
			continue
		}
		r.Content = map[string]*huma.MediaType{"application/json": no, graphqlType: no}
	}
}
