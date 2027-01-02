// SPDX-License-Identifier: BSD-3-Clause

package operator

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/sineferro/libhootl/api/eventlog"
	htime "github.com/sineferro/libhootl/clock/duration"

	"github.com/sineferro/tyto/nodeapi"
	"github.com/sineferro/tyto/nodeapi/bodies"
)

// ErrConflict is a refusal that is the node's state, not the request: a 409. ErrUnavailable is a node that could not
// answer: a 500. Any other error a Backend part returns is a refusal of the request, a 400.
var (
	ErrConflict    = errors.New("operator: the request conflicts with the node's state")
	ErrUnavailable = errors.New("operator: the node could not answer")
)

// Run modes and failure kinds the status block names.
const (
	RunReplay      = "R-replay"
	RunModelled    = "L0"
	KindPanic      = "panic"
	KindListen     = "listen"
	KindHost       = "host"
	KindController = "controller"
)

const (
	apiPrefix    = "/admin/v1/"
	documentPath = apiPrefix + "openapi.json"
	maxActBytes  = 4 << 10
	// maxEntryBytes is the most a schedule entry holds: the body of any act but of a change of more numbers than fit in
	// the longest list, of links or of inputs, and what any act may take for the rest. The
	// entry's act still takes no more than the same act from outside does.
	maxEntryBytes = max(nodeapi.MaxLinksBody, nodeapi.MaxInputsBody) + maxActBytes
)

// refusal is an answer that is a status, and for one that gives a reason the one reason it gives, with the number that it
// is about where it is about one: the only error body of the API.
type refusal struct {
	status int
	word   string
	at     place // nil for nowhere
}

var words = map[int]string{400: "bad-request", 401: "unauthorized", 404: "not-found", 405: "method-not-allowed",
	409: "conflict", 413: "too-large", 415: "unsupported-media-type", 500: "internal"}

// refuse is the refusal of status: one that gives a reason says word, and any other nothing.
func refuse(status int, word string) refusal {
	if !givesReason(status) {
		word = ""
	}
	return refusal{status: status, word: word}
}

func (e refusal) Error() string           { return words[e.status] }
func (e refusal) GetStatus() int          { return e.status }
func (refusal) ContentType(string) string { return "application/json" }

// answer is the refusal an error from a Backend part is answered with.
func answer(err error) error {
	if err == nil {
		return nil
	}
	r := reasoning(err)
	r.at = located(err)
	return r
}

func reasoning(err error) refusal {
	switch {
	case errors.Is(err, errOff), errors.Is(err, errNoAlarm):
		return refuse(http.StatusNotFound, "")
	case errors.Is(err, ErrConflict):
		return refuse(http.StatusConflict, reasonOf(err, "conflict"))
	case errors.Is(err, eventlog.ErrBusy):
		return refuse(http.StatusServiceUnavailable, "busy")
	case errors.Is(err, ErrUnavailable):
		return refuse(http.StatusInternalServerError, "")
	case errors.Is(err, ErrBody):
		return refuse(http.StatusBadRequest, reasonOf(err, "bad-body"))
	}
	return refuse(http.StatusBadRequest, reasonOf(err, "bad-request"))
}

// installErrors makes every refusal Huma raises a refusal of this API, once for the process: its constructors are
// package variables. A status Huma reports as 408 (a stalled body), 422 (a schema) or 500 (a body that failed mid-read)
// is a 400, as a body this API cannot read always was. answer builds its own 500, so none reaches here from a handler.
var installErrors = sync.OnceFunc(func() {
	// Other APIs of the process, as the edge beside this one, keep Huma's own errors, which they make their refusals of.
	plain := huma.NewError
	huma.NewError = func(status int, _ string, _ ...error) huma.StatusError {
		switch status {
		case http.StatusRequestTimeout, http.StatusUnprocessableEntity, http.StatusInternalServerError:
			status = http.StatusBadRequest
		}
		return refuse(status, "bad-body")
	}
	huma.NewErrorWithContext = func(ctx huma.Context, status int, msg string, errs ...error) huma.StatusError {
		if ctx != nil && !underAPI(ctx) {
			return plain(status, msg, errs...)
		}
		return huma.NewError(status, msg, errs...)
	}
})

// underAPI says whether a request is of this API.
func underAPI(ctx huma.Context) bool {
	u := ctx.URL()
	return strings.HasPrefix(u.Path, apiPrefix)
}

var errNull = errors.New("operator: null where a value is taken")

// nullOnlyRaw refuses JSON null decoded into anything that is not an interface (Huma's schema pass) or a raw JSON
// value, so a null member, body or discriminator is refused whether or not the schema looks at it.
var nullOnlyRaw = jsonv2.WithUnmarshalers(jsonv2.UnmarshalFromFunc(func(dec *jsontext.Decoder, v any) error {
	t := reflect.TypeOf(v).Elem()
	if dec.PeekKind() == 'n' && t.Kind() != reflect.Interface && t != reflect.TypeFor[jsontext.Value]() {
		return errNull
	}
	return errors.ErrUnsupported
}))

// marshal writes v as json.Marshal of v1 would, and a newline: the same bytes the API always sent. A refusal is its
// reason, or nothing where it gives none.
func marshal(w io.Writer, v any) error {
	switch v := v.(type) {
	case encoded:
		_, err := w.Write(v)
		return err
	case refusal:
		if v.word == "" {
			return nil
		}
		members := ""
		if v.at != nil {
			members = v.at.members()
		}
		_, err := io.WriteString(w, `{"reason":"`+v.word+`"`+members+"}\n")
		return err
	}
	if err := jsonv2.MarshalWrite(w, v, json.DefaultOptionsV1()); err != nil {
		return err
	}
	_, err := w.Write([]byte{'\n'})
	return err
}

// encoded is a body that encode has already written out.
type encoded []byte

// encode encodes a body whole before its status is written, so that a value that cannot be is a 500, never half a 200.
// The status written first is the one that stands: statusOnly drops the success Huma writes after it.
func encode(ctx huma.Context, _ string, v any) (any, error) {
	var b bytes.Buffer
	if marshal(&b, v) != nil {
		ctx.SetStatus(http.StatusInternalServerError)
		return encoded(nil), nil
	}
	return encoded(b.Bytes()), nil
}

func unmarshal(data []byte, v any) error {
	return jsonv2.Unmarshal(data, v, jsonv2.RejectUnknownMembers(true), nullOnlyRaw)
}

var format = huma.Format{Marshal: marshal, Unmarshal: unmarshal}

// builder holds the registration list of one node's API: what the gate, the mux and the document are all made from.
type builder struct {
	b        Backend
	table    routes
	register []func(huma.API) // registers each operation, in the order added; it holds nothing of the node
}

// routes are the operations by path and method.
type routes map[string]map[string]route

// put adds r at path.
func (rs routes) put(path string, r route) {
	if rs[path] == nil {
		rs[path] = map[string]route{}
	}
	rs[path][r.method] = r
}

// at is the routes at path by method, or those of the pattern that it fits, which ends in a name.
func (rs routes) at(path string) map[string]route {
	if is, held := rs[path]; held {
		return is
	}
	return rs[path[:strings.LastIndexByte(path, '/')+1]+"{name}"]
}

// route is one registered operation.
type route struct {
	method string
	max    int64 // the most body bytes it reads; 0 when it reads none
	// forReaders is a call that a token which may only read is enough for. One that does not say so is the admin's alone.
	forReaders bool
	// alone is an act a schedule entry may not name, as one would fire inside what fires it.
	alone bool
	turn  *sync.Mutex   // held for each request, where the node takes one at a time; else nil
	guard time.Duration // how long its body may take to arrive
	// handle is the node's handler, which the operation, one for every node of the process, finds in its request's context.
	handle any
}

// handleKey is the key of a route's handler in the context of a request.
type handleKey struct{}

func newBuilder(b Backend) *builder { return &builder{b: b, table: routes{}} }

// api is the operations of the nodes that hold the same routes, registered once, as describing their bodies to Huma costs
// far more than a node's own part of them.
type api struct {
	huma.API
	mux  *http.ServeMux
	once sync.Once
	doc  []byte
}

// apis holds the api of each set of routes built so far, by the routes and the read guard, each a func() *api that builds it
// once: it is made of them alone.
var apis sync.Map

// api is the api of what the steps registered.
func (bl *builder) api() *api {
	key := make([]string, 0, len(bl.table))
	for path, by := range bl.table {
		for _, r := range by {
			key = append(key, fmt.Sprintf("%s %s %d", r.method, path, r.max))
		}
	}
	slices.Sort(key)
	key = append(key, bl.b.ReadGuard.String())
	register := bl.register
	a, _ := apis.LoadOrStore(strings.Join(key, "\n"), sync.OnceValue(func() *api { return newAPI(register) }))
	return a.(func() *api)()
}

func newAPI(register []func(huma.API)) *api {
	installErrors()
	schemas := huma.NewMapRegistry("#/components/schemas/", namer)
	schemas.RegisterTypeAlias(reflect.TypeFor[bodies.ScheduleEntry](), reflect.TypeFor[scheduleEntry]())
	schemas.RegisterTypeAlias(reflect.TypeFor[bodies.AlarmSet](), reflect.TypeFor[alarmSet]())
	schemas.RegisterTypeAlias(reflect.TypeFor[bodies.Failure](), reflect.TypeFor[Failure]())
	schemas.RegisterTypeAlias(reflect.TypeFor[htime.Duration](), reflect.TypeFor[string]()) // as it is written
	cfg := huma.Config{
		OpenAPI: &huma.OpenAPI{
			OpenAPI: "3.1.0",
			Info:    &huma.Info{Title: "tyto operator API", Version: "v1"},
			Components: &huma.Components{
				Schemas:         schemas,
				SecuritySchemes: map[string]*huma.SecurityScheme{"bearer": {Type: "http", Scheme: "bearer"}},
			},
		},
		Formats:       map[string]huma.Format{"application/json": format},
		DefaultFormat: "application/json",
		Transformers:  []huma.Transformer{encode},
	}
	cfg.OnAddOperation = append(cfg.OnAddOperation, documented)
	mux := http.NewServeMux()
	a := &api{API: humago.New(mux, cfg), mux: mux}
	for _, r := range register {
		r(a)
	}
	describe(a.OpenAPI())
	mux.HandleFunc(http.MethodGet+" "+documentPath, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(a.document())
	})
	return a
}

// document describes the operations. It is made when it is first asked for, as that costs more than the rest of the API.
func (a *api) document() []byte {
	a.once.Do(func() {
		var err error
		if a.doc, err = a.OpenAPI().MarshalJSON(); err != nil {
			panic("operator: the API cannot be described")
		}
		a.doc = append(a.doc, '\n')
	})
	return a.doc
}

// documented gives an operation the answer of each refusal it can make, in place of Huma's error model: some give a reason,
// and the others no body, but for those of a question. It says whether a token that may only read is enough. It gives the
// cap its body is read to too, which Huma does not write, and what the API says of it.
func documented(oapi *huma.OpenAPI, op *huma.Operation) {
	delete(op.Responses, "default")
	codes, _ := op.Metadata["refusals"].([]int)
	open := op.Metadata[forReaders] == true
	if !open {
		codes = append(codes, http.StatusForbidden)
	}
	for _, c := range append([]int{http.StatusUnauthorized}, codes...) {
		r := &huma.Response{}
		if givesReason(c) {
			r.Content = map[string]*huma.MediaType{"application/json": {
				Schema: oapi.Components.Schemas.Schema(reflect.TypeFor[reasonBody](), true, "")}}
		}
		op.Responses[fmt.Sprint(c)] = r
	}
	if op.Metadata[question] == true {
		answeredInGraphQL(oapi, op)
	}
	op.Extensions = map[string]any{"x-read-only-token": open}
	if op.RequestBody != nil {
		op.Extensions["x-max-body-bytes"] = op.MaxBodyBytes
	}
	describeCall(op)
}

// The metadata that marks an operation as one a schedule entry may not name, as one of those that a
// node takes in turn, by the lock that they share, as the one that takes a question, whose refusals have the form of GraphQL,
// and as one that a token which may only read is enough for: it changes nothing, and its answer holds no secret or leaves it
// out for such a token.
const (
	unschedulable = "unschedulable"
	inTurn        = "in-turn"
	question      = "question"
	forReaders    = "for-readers"
)

// add registers one operation behind the mapper, so no plain error reaches Huma, and notes h as this node's. An
// operation that takes a body reads it to max bytes, within the backend's read guard.
func add[I, O any](bl *builder, op huma.Operation, max int64, h func(context.Context, *I) (*O, error)) {
	if op.OperationID == "" { // one of two at a path has its own
		op.OperationID = strings.ReplaceAll(op.Path, "/", "-")
	}
	op.Path = apiPrefix + op.Path
	op.Security = []map[string][]string{{"bearer": {}}}
	extra, _ := op.Metadata["refusals"].([]int) // a refusal of a Backend part no rule below gives it
	refusals := append([]int{http.StatusInternalServerError}, extra...)
	if max > 0 {
		op.MaxBodyBytes, op.BodyReadTimeout = max, bl.b.ReadGuard
		refusals = append(refusals, http.StatusBadRequest, http.StatusRequestEntityTooLarge)
		if bl.b.ReadGuard <= 0 {
			panic("operator: a held part takes a body and Backend.ReadGuard is not positive")
		}
	}
	r := route{method: op.Method, max: max, guard: bl.b.ReadGuard, forReaders: op.Metadata[forReaders] == true,
		alone: op.Metadata[unschedulable] == true, handle: h}
	r.turn, _ = op.Metadata[inTurn].(*sync.Mutex)
	asks := op.Metadata[question] == true
	switch {
	case asks:
		refusals = append(refusals, http.StatusNotFound)
	case op.Method != http.MethodGet:
		refusals = append(refusals, http.StatusConflict)
	}
	op.Metadata = map[string]any{"refusals": refusals, question: asks, forReaders: r.forReaders}
	bl.table.put(op.Path, r)
	bl.register = append(bl.register, func(api huma.API) {
		huma.Register(api, op, func(ctx context.Context, in *I) (*O, error) {
			handle := ctx.Value(handleKey{}).(func(context.Context, *I) (*O, error))
			out, err := handle(ctx, in)
			if err != nil {
				return nil, answer(err)
			}
			return out, nil
		})
	})
}

// named is a body, as a handler takes it.
type named[B any] struct{ Body B }

// reply is a body, as a handler answers it.
type reply[B any] struct{ Body B }

// ack is no answer: a success with no body.
type ack = struct{}
