// SPDX-License-Identifier: BSD-3-Clause

package nodeapi

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sineferro/libhootl/api/client"
	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/clock/duration"
	"github.com/sineferro/libhootl/files/bounded"

	"github.com/sineferro/tyto/nodeapi/bodies"
)

var (
	// ErrAddress is an operator address in neither of the forms that Dial takes.
	ErrAddress = errors.New("nodeapi: an operator address is host:port or unix:/path")
	// ErrNoAct is an act that the node's API does not have. Nothing was asked of the node's machine.
	ErrNoAct = errors.New("nodeapi: the node has no such act")
	// ErrTooOld is a node whose tyto lacks something that it is needed for. The error that wraps it says what.
	ErrTooOld     = errors.New("nodeapi: the node's tyto is too old")
	errOldChanges = fmt.Errorf("%w: it has no seed or no 'more' with the changes of its machine", ErrTooOld)
	errOldWait    = fmt.Errorf("%w: it does not wait for the changes of its machine", ErrTooOld)
	// ErrBody is an act whose body or instant has no JSON form, or a snapshot or a question that is not JSON that can be sent:
	// one value, no name twice in an object, and UTF-8. Nothing was sent.
	ErrBody = errors.New("nodeapi: what is to be sent cannot be written as JSON")
)

const (
	defaultLimit = 10 * time.Second
	// MaxAnswer is the most bytes of an answer, and so of a node's snapshot.
	MaxAnswer = 16 << 20
	// keptOpen is how many connections to a node stay open between requests: no fewer than the acts that are sent to it side by
	// side, as opening one anew takes a part of the time that an act has to come in.
	keptOpen = 16
)

// operation is where the API takes a request, and what its answer has to have for the client to read it.
type operation struct {
	method, path string
	gives        needs
}

// needs are the members that an answer has to have, none of them null: must are those of the answer itself, and rows has by its
// name what each row of a list must have. An answer that is a list itself has the name "". What the client does without is not
// here.
type needs struct {
	must []string
	rows map[string][]string
}

var (
	getStatus = operation{http.MethodGet, "/admin/v1/status",
		needs{[]string{"runValidity"}, map[string][]string{"captures": {"name", "digest"},
			"emulated": {"controller", "image", "level", "emulator"}}}}
	getClock   = operation{http.MethodGet, "/admin/v1/clock", needs{must: []string{"now", "scale"}}}
	getMachine = operation{http.MethodGet, "/admin/v1/machine",
		needs{[]string{"now", "life", "seq"}, map[string][]string{"state": {"key"}}}}
	getMachineChanges = operation{http.MethodGet, "/admin/v1/machine/changes",
		needs{[]string{"now", "life", "seq", "whole"}, map[string][]string{"changes": {"seq", "at", "key"}}}}
	getAlarms = operation{http.MethodGet, "/admin/v1/alarms",
		needs{rows: map[string][]string{"": {"name", "when", "of", "parts"}}}}
	getControllerClocks = operation{http.MethodGet, "/admin/v1/controller/clocks",
		needs{rows: map[string][]string{"": {"controller"}}}}
	getSchedule = operation{http.MethodGet, "/admin/v1/schedule",
		needs{rows: map[string][]string{"entries": {"id", "act", "due", "state"}}}}
	addSchedule     = operation{http.MethodPost, "/admin/v1/schedule/add", needs{must: []string{"id", "due"}}}
	clearSchedule   = operation{method: http.MethodPost, path: "/admin/v1/schedule/clear"}
	getSnapshot     = operation{method: http.MethodGet, path: "/admin/v1/snapshot"}
	getTaken        = operation{method: http.MethodGet, path: "/admin/v1/snapshot/taken"}
	restoreSnapshot = operation{method: http.MethodPost, path: "/admin/v1/restore"}
	checkRestore    = operation{method: http.MethodPost, path: "/admin/v1/restore/check"}
	getDocument     = operation{method: http.MethodGet, path: "/admin/v1/openapi.json"}
)

// Client is a Node over HTTP. A call whose context has no deadline gets one of ten seconds.
type Client struct {
	// Reader is the token of ReadAsReader, "" for none, asked for as Dial's is, with the context of the call. It is set before
	// the first request, or stays nil.
	Reader func(context.Context) string

	api   *client.Client
	clock clock.Clock

	reading chan struct{}    // held while known is read or written, so that a caller can give up its wait
	known   map[string]known // by operation id, nil until the node's document is read
}

var _ Node = (*Client)(nil)

// Dial is a client of the node whose operator API is at address, host:port or unix:/path. It does not connect yet. The token may
// be another by the next request: it is asked for at each, from many goroutines.
func Dial(address string, token func() string) (*Client, error) {
	return dial(address, token, clock.Real())
}

func dial(address string, token func() string, clk clock.Clock) (*Client, error) {
	if _, _, err := Transport(address); err != nil {
		return nil, err
	}
	at := address
	if !strings.HasPrefix(at, "unix:") {
		at = "http://" + at
	}
	api, err := client.Dial(client.Config{Address: at, Token: token, MaxAnswer: MaxAnswer, Clock: clk})
	if err != nil {
		return nil, ErrAddress
	}
	return &Client{api: api, clock: clk, reading: make(chan struct{}, 1)}, nil
}

// Close ends the connections that no request uses.
func (c *Client) Close() { c.api.Close() }

// Transport reaches the operator API at address, in either form that Dial takes, whatever a request names. The host is for the
// requests' URLs.
func Transport(address string) (host string, t *http.Transport, err error) {
	network, target, host := "tcp", address, address
	if path, ok := strings.CutPrefix(address, "unix:"); ok {
		if !strings.HasPrefix(path, "/") {
			return "", nil, ErrAddress
		}
		network, target, host = "unix", path, "localhost"
	} else if h, port, err := net.SplitHostPort(address); err != nil || h == "" {
		return "", nil, ErrAddress
	} else if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
		return "", nil, ErrAddress
	}
	return host, &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, network, target)
		},
		IdleConnTimeout:     90 * time.Second,
		MaxIdleConnsPerHost: keptOpen,
	}, nil
}

// statusBody is what the client reads of a status. What is in the validity is the server's own.
type statusBody struct {
	Seed     string            `json:"seed"`
	Validity json.RawMessage   `json:"runValidity"`
	Emulated []bodies.Emulated `json:"emulated"`
	bodies.Origin
}

// documentBody is what the client reads of the API's document.
type documentBody struct {
	Paths map[string]map[string]json.RawMessage `json:"paths"`
}

// Suits is ErrTooOld for a node that lacks one of the calls. It reads the node's document anew, as the next run of a node may be
// of another tyto.
func (c *Client) Suits(ctx context.Context, calls ...string) error {
	return c.within(ctx, defaultLimit, func(ctx context.Context) error {
		all, err := c.operations(ctx, true)
		if err != nil {
			return err
		}
		var lacks []string
		for _, id := range calls {
			if op, has := all[id]; !has || op.method == http.MethodGet {
				lacks = append(lacks, "no "+id)
			}
		}
		if lacks != nil {
			return fmt.Errorf("%w: it has %s", ErrTooOld, strings.Join(lacks, ", "))
		}
		return nil
	})
}

// Status is what the node says of itself.
func (c *Client) Status(ctx context.Context) (Status, error) {
	var w statusBody
	if err := c.call(ctx, getStatus, "", nil, &w); err != nil {
		return Status{}, err
	}
	if !isObject(w.Validity) {
		return Status{}, errNotAPI
	}
	s := Status{Seed: w.Seed, Validity: w.Validity, Roost: w.RoostDigest}
	for _, c := range w.Captures {
		if s.Captures == nil {
			s.Captures = map[string]string{}
		}
		s.Captures[c.Name] = c.Digest
	}
	for _, e := range w.Emulated {
		if s.Emulated == nil {
			s.Emulated = map[string]Emulated{}
		}
		s.Emulated[e.Controller] = Emulated{Image: e.Image, Level: e.Level, Emulator: e.Emulator}
	}
	return s, nil
}

// Clock is the node's clock.
func (c *Client) Clock(ctx context.Context) (Clock, error) {
	var now Clock
	if err := c.call(ctx, getClock, "", nil, &now); err != nil {
		return Clock{}, err
	}
	return now, nil
}

// Machine is everything that the node's machine holds.
func (c *Client) Machine(ctx context.Context) (Machine, error) {
	var w bodies.MachineState
	if err := c.call(ctx, getMachine, "", nil, &w); err != nil {
		return Machine{}, err
	}
	m := Machine{Now: w.Now, Life: w.Life, Seq: w.Seq, State: make(map[string]Value, len(w.State))}
	for _, v := range w.State {
		m.State[v.Key] = valueOf(v)
	}
	return m, nil
}

func valueOf(v bodies.MachineValue) Value {
	if v.Value == nil {
		return Value{Validity: v.Validity}
	}
	return Value{Text: *v.Value, Validity: v.Validity}
}

// Changes is what changed in the machine after the change numbered after.
func (c *Client) Changes(ctx context.Context, after uint64) (Changes, error) {
	out, _, err := c.changes(ctx, after, "", 0)
	return out, err
}

// ChangesWait is Changes, held by the node for up to wait. Without a deadline of the caller's it has the usual one beyond wait.
func (c *Client) ChangesWait(ctx context.Context, after uint64, mark string, wait time.Duration) (Changes, error) {
	out, told, err := c.changes(ctx, after, mark, wait)
	if err == nil && !told { // it would answer at once for ever
		return Changes{}, errOldWait
	}
	return out, err
}

// changes says too whether the node tells what went wrong in it, which is one that can wait.
func (c *Client) changes(ctx context.Context, after uint64, mark string, wait time.Duration) (Changes, bool, error) {
	var w struct {
		bodies.MachineChanges
		More        *bool           `json:"more"` // nil of an old tyto
		RunValidity json.RawMessage `json:"runValidity"`
	}
	query := "after=" + strconv.FormatUint(after, 10)
	if wait != 0 {
		query += "&wait=" + duration.Of(wait).String()
		if mark != "" {
			query += "&mark=" + url.QueryEscape(mark)
		}
	}
	limit := max(wait, 0) + defaultLimit
	if err := c.within(ctx, limit, func(ctx context.Context) error {
		return inWords(ctx, c.ask(ctx, "", getMachineChanges, query, nil, &w, limit))
	}); err != nil {
		return Changes{}, false, err
	}
	if w.Seed == "" || w.More == nil { // a new run would go unnoticed, or that there is more to read
		return Changes{}, false, errOldChanges
	}
	out := Changes{Now: w.Now, Life: w.Life, Seq: w.Seq, Whole: w.Whole, More: *w.More, Seed: w.Seed, Mark: w.Mark,
		Wrong: Status{Validity: w.RunValidity}.Wrong()}
	for _, v := range w.Changes {
		out.Changes = append(out.Changes, Change{Seq: v.Seq, At: v.At, Key: v.Key, Value: valueOf(v.MachineValue), Gone: v.Gone})
	}
	return out, isObject(w.RunValidity), nil
}

// Alarms are the alarms of the machine, by name.
func (c *Client) Alarms(ctx context.Context) (out []bodies.Alarm, err error) {
	return out, c.call(ctx, getAlarms, "", nil, &out)
}

// ControllerClocks is the date that each controller shows, or why it shows none. A node that has none to give refuses, or gives
// an empty list.
func (c *Client) ControllerClocks(ctx context.Context) ([]ControllerClock, error) {
	var w []ControllerClock
	if err := c.call(ctx, getControllerClocks, "", nil, &w); err != nil {
		return nil, err
	}
	return clocksOf(w)
}

// ControllerClocksAsReader is ControllerClocks as ReadAsReader reads them.
func (c *Client) ControllerClocksAsReader(ctx context.Context) ([]ControllerClock, error) {
	token, err := c.readToken(ctx)
	if err != nil {
		return nil, err
	}
	var w []ControllerClock
	if err := c.within(ctx, defaultLimit, func(ctx context.Context) error {
		return c.askAsReader(ctx, token, getControllerClocks, "", nil, &w)
	}); err != nil {
		return nil, err
	}
	return clocksOf(w)
}

func clocksOf(w []ControllerClock) (out []ControllerClock, err error) {
	for _, v := range w {
		switch {
		case v.Reason != "":
			v.Now = time.Time{}
		case v.Now.IsZero():
			return nil, errNotAPI
		}
		out = append(out, v)
	}
	return out, nil
}

// Do has the node do an act now. One that the node's API does not have is ErrNoAct.
func (c *Client) Do(ctx context.Context, a Act) error {
	_, err := c.do(ctx, a, false)
	return err
}

// DoAnswered is Do for an act that Answers, and gives the answer as the node wrote it.
func (c *Client) DoAnswered(ctx context.Context, a Act) (json.RawMessage, error) {
	return c.do(ctx, a, true)
}

func (c *Client) do(ctx context.Context, a Act, answered bool) (answer json.RawMessage, err error) {
	body, err := bodyOf(a)
	if err != nil {
		return nil, err
	}
	var out any
	if answered {
		out = &answer
	}
	err = c.within(ctx, defaultLimit, func(ctx context.Context) error {
		op, err := c.operation(ctx, a.Name)
		if err != nil {
			return err
		}
		if op.method == http.MethodGet {
			return ErrNoAct
		}
		return c.send(ctx, op.operation, "", body, out)
	})
	return answer, err
}

// Answers says whether an act is answered with more than that it was done.
func (c *Client) Answers(ctx context.Context, act string) (answers bool, err error) {
	err = c.within(ctx, defaultLimit, func(ctx context.Context) error {
		op, err := c.operation(ctx, act)
		if err == nil && op.method == http.MethodGet {
			err = ErrNoAct
		}
		answers = err == nil && op.answers
		return err
	})
	return answers, err
}

// Read is the answer to a read by its operation id, as the node wrote it. One that the node's API does not have is ErrNoAct.
func (c *Client) Read(ctx context.Context, id, query string) (json.RawMessage, error) {
	return c.read(ctx, id, func(ctx context.Context, op operation, out any) error {
		return c.send(ctx, op, query, nil, out)
	})
}

// ReadAsReader is Read by the token of Reader. A node that does not take that is ErrToken.
func (c *Client) ReadAsReader(ctx context.Context, id, query string) (json.RawMessage, error) {
	token, err := c.readToken(ctx)
	if err != nil {
		return nil, err
	}
	return c.read(ctx, id, func(ctx context.Context, op operation, out any) error {
		return c.askAsReader(ctx, token, op, query, nil, out)
	})
}

// QuestionAsReader asks by the token of Reader, as ReadAsReader does.
func (c *Client) QuestionAsReader(ctx context.Context, body json.RawMessage) (answer json.RawMessage, err error) {
	token, err := c.readToken(ctx)
	if err != nil {
		return nil, err
	}
	err = c.within(ctx, defaultLimit, func(ctx context.Context) error {
		op, err := c.operation(ctx, Question)
		if err != nil {
			return err
		}
		return c.askAsReader(ctx, token, op.operation, "", body, &answer)
	})
	return answer, err
}

func (c *Client) readToken(ctx context.Context) (string, error) {
	if c.Reader != nil {
		if token := c.Reader(ctx); token != "" {
			return token, nil
		}
	}
	return "", ErrNoReadToken
}

func (c *Client) askAsReader(ctx context.Context, token string, op operation, query string, body []byte, out any) error {
	err := c.ask(ctx, token, op, query, body, out, 0)
	if no, is := errors.AsType[*client.Refusal](err); is && no.Status == http.StatusForbidden {
		return &Refusal{Status: no.Status, Reason: word(no.Reason)}
	}
	return inWords(ctx, err)
}

func (c *Client) read(ctx context.Context, id string, send func(context.Context, operation, any) error) (
	answer json.RawMessage, err error) {
	err = c.within(ctx, defaultLimit, func(ctx context.Context) error {
		op, err := c.operation(ctx, id)
		if err != nil {
			return err
		}
		if op.method != http.MethodGet {
			return ErrNoAct
		}
		return send(ctx, op.operation, &answer)
	})
	return answer, err
}

// Schedule has the node do a at an instant of its clock. The entry has its id, act and due, and no state: one that was due
// already may be done.
func (c *Client) Schedule(ctx context.Context, at time.Time, a Act) (Entry, error) {
	body, err := bodyOf(a)
	if err != nil {
		return Entry{}, err
	}
	var w bodies.ScheduleAdded
	if err := c.call(ctx, addSchedule, "", bodies.AddSchedule{At: &at, Act: a.Name, Body: body}, &w); err != nil {
		return Entry{}, err
	}
	return Entry{ID: w.ID, Act: a.Name, Due: w.Due}, nil
}

// Entries is the node's schedule, with the entries done of late.
func (c *Client) Entries(ctx context.Context) ([]Entry, error) {
	var w bodies.Schedule
	if err := c.call(ctx, getSchedule, "", nil, &w); err != nil {
		return nil, err
	}
	var out []Entry
	for _, v := range w.Entries {
		e := Entry{ID: v.ID, Act: v.Act, Due: v.Due, State: v.State, Status: v.Status, Reason: word(v.Reason)}
		if v.At != nil {
			e.At = *v.At
		}
		out = append(out, e)
	}
	return out, nil
}

// Cancel takes a pending entry off the node's schedule.
func (c *Client) Cancel(ctx context.Context, id int) error {
	return c.call(ctx, clearSchedule, "", bodies.Clear{ID: &id}, nil)
}

// Snapshot is the state of the node's machine and controllers.
func (c *Client) Snapshot(ctx context.Context) (json.RawMessage, error) {
	return c.snapshot(ctx, getSnapshot, "")
}

// Taken is the snapshot that the node took last, by its name.
func (c *Client) Taken(ctx context.Context, name string) (json.RawMessage, error) {
	return c.snapshot(ctx, getTaken, url.Values{"name": {name}}.Encode())
}

// snapshot looks at no more than that it is an object: what is in it is the node's own. Anything else would be found out only as
// it is to be restored.
func (c *Client) snapshot(ctx context.Context, op operation, query string) (json.RawMessage, error) {
	var out json.RawMessage
	if err := c.call(ctx, op, query, nil, &out); err != nil {
		return nil, err
	}
	if !isObject(out) {
		return nil, errNotAPI
	}
	return out, nil
}

func isObject(value json.RawMessage) bool { return len(value) > 0 && value[0] == '{' }

// Restorable says whether the node would take a snapshot.
func (c *Client) Restorable(ctx context.Context, snapshot json.RawMessage) error {
	return c.within(ctx, defaultLimit, func(ctx context.Context) error { return c.send(ctx, checkRestore, "", snapshot, nil) })
}

// Restore makes a snapshot the node's state.
func (c *Client) Restore(ctx context.Context, snapshot json.RawMessage) error {
	return c.within(ctx, defaultLimit, func(ctx context.Context) error { return c.send(ctx, restoreSnapshot, "", snapshot, nil) })
}

// bodyOf is an act's body as the API takes it, which is always an object.
func bodyOf(a Act) (json.RawMessage, error) {
	body, err := json.Marshal(a.Body)
	if err != nil {
		return nil, ErrBody
	}
	if string(body) == "null" {
		return json.RawMessage("{}"), nil
	}
	return body, nil
}

// known is an operation of the node's document.
type known struct {
	operation
	answers bool // with a body where it was done
}

// operation is where the node takes the operation of an id.
func (c *Client) operation(ctx context.Context, id string) (known, error) {
	all, err := c.operations(ctx, false)
	op, ok := all[id]
	if err == nil && !ok {
		err = ErrNoAct
	}
	return op, err
}

// operations is what the node's document has, by operation id, as it was last read, or read anew.
func (c *Client) operations(ctx context.Context, anew bool) (map[string]known, error) {
	select {
	case c.reading <- struct{}{}:
		defer func() { <-c.reading }()
	case <-ctx.Done():
		return nil, errLate
	}
	if c.known != nil && !anew {
		return c.known, nil
	}
	var w documentBody
	if err := c.send(ctx, getDocument, "", nil, &w); err != nil {
		return nil, err
	}
	all := operationsOf(w)
	if len(all) == 0 {
		return nil, errNotAPI
	}
	c.known = all
	return all, nil
}

// operationsOf is every operation of a document. A path also has members that are none.
func operationsOf(w documentBody) map[string]known {
	all := map[string]known{}
	for path, item := range w.Paths {
		// A path goes on the address as it is: any other would change the host, and take the token there.
		if !strings.HasPrefix(path, "/") {
			continue
		}
		for method, raw := range item {
			var op struct {
				ID        string                     `json:"operationId"`
				Responses map[string]json.RawMessage `json:"responses"`
			}
			if json.Unmarshal(raw, &op) != nil || op.ID == "" {
				continue
			}
			_, answers := op.Responses["200"]
			all[op.ID] = known{operation{method: strings.ToUpper(method), path: path}, answers}
		}
	}
	return all
}

func (c *Client) call(ctx context.Context, op operation, query string, in, out any) error {
	var body []byte
	if in != nil {
		var err error
		if body, err = json.Marshal(in); err != nil {
			return ErrBody
		}
	}
	return c.within(ctx, defaultLimit, func(ctx context.Context) error { return c.send(ctx, op, query, body, out) })
}

// within runs f with a deadline, limit from now where the caller has none. Only the caller's own context tells a cancelled call
// from one that ran out of time.
func (c *Client) within(caller context.Context, limit time.Duration, f func(context.Context) error) error {
	ctx := caller
	if _, ok := caller.Deadline(); !ok {
		limited, cancel := clock.WithTimeout(caller, c.clock, limit)
		defer cancel()
		ctx = limited
	}
	err := f(ctx)
	if errors.Is(err, ErrNoAnswer) && errors.Is(caller.Err(), context.Canceled) {
		return context.Canceled
	}
	return err
}

func (c *Client) send(ctx context.Context, op operation, query string, body []byte, out any) error {
	return inWords(ctx, c.ask(ctx, "", op, query, body, out, 0))
}

// ask reads what the node answers to a token, "" for that of the client, into out, nil for an answer that nobody reads. The
// api client limits each request too where the context tells no deadline, as that of within does not: a limit of 0 is its usual
// one, and no limit here may be shorter than that of within.
func (c *Client) ask(ctx context.Context, token string, op operation, query string, body []byte, out any,
	limit time.Duration) error {
	with, err := url.ParseQuery(query)
	if err != nil {
		return errNotAPI
	}
	call := client.Call{Method: op.method, Path: op.path, Query: with, Token: token, Limit: limit}
	if body != nil {
		v := jsontext.Value(body)
		if !v.IsValid() { // it would not be written, and the node be blamed
			return ErrBody
		}
		call.Body = v
	}
	if out == nil {
		return c.api.Do(ctx, call, nil)
	}
	var got jsontext.Value
	if err := c.api.Do(ctx, call, &got); err != nil {
		return err
	}
	if json.Unmarshal(got, out) != nil || !op.gives.met(got) {
		return errNotAPI
	}
	return nil
}

// inWords is the error of this package for one of the client.
func inWords(ctx context.Context, err error) error {
	no, refused := errors.AsType[*client.Refusal](err)
	on, unreached := errors.AsType[syscall.Errno](err)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrBody):
		return ErrBody
	case refused && (no.Status == http.StatusUnauthorized || no.Status == http.StatusForbidden):
		return ErrToken
	case refused:
		return &Refusal{Status: no.Status, Reason: word(no.Reason)}
	case errors.Is(err, bounded.ErrTooLong):
		return ErrTooBig
	case !errors.Is(err, client.ErrNoAnswer): // also a method that the node's document has wrong
		return errNotAPI
	case ctx.Err() != nil:
		return errLate
	case unreached:
		return fmt.Errorf("%w: %w", errUnreachable, on)
	}
	return ErrNoAnswer
}

var reasonWord = regexp.MustCompile("^" + bodies.ReasonForm + "$")

// word is a reason that the API could give, and "" for any other text.
func word(reason string) string {
	if reasonWord.MatchString(reason) {
		return reason
	}
	return ""
}

// met says whether body, which is JSON, has what is needed. A list may be null, which is an empty one.
func (n needs) met(body []byte) bool {
	// encoding/json has read it, and takes a name in other letter case, which is a missing member here.
	d := jsontext.NewDecoder(bytes.NewBuffer(body))
	if row, is := n.rows[""]; is {
		return allHave(d, row)
	}
	return len(n.must)+len(n.rows) == 0 || has(d, n.must, n.rows)
}

// has reads a value, and says whether it is an object with what is needed.
func has(d *jsontext.Decoder, must []string, rows map[string][]string) bool {
	if d.PeekKind() != jsontext.KindBeginObject {
		return false
	}
	missing := slices.Clone(must)
	for d.ReadToken(); d.PeekKind() != jsontext.KindEndObject; { //nolint:errcheck // it was read once
		name, err := d.ReadToken()
		if err != nil {
			return false
		}
		member := name.String()
		if d.PeekKind() != jsontext.KindNull {
			missing = slices.DeleteFunc(missing, func(m string) bool { return m == member })
		}
		if row, is := rows[member]; is {
			if !allHave(d, row) {
				return false
			}
		} else if d.SkipValue() != nil {
			return false
		}
	}
	_, err := d.ReadToken()
	return err == nil && len(missing) == 0
}

// allHave reads a list, and says whether each row of it is an object with what is needed.
func allHave(d *jsontext.Decoder, must []string) bool {
	if d.PeekKind() != jsontext.KindBeginArray {
		return d.SkipValue() == nil
	}
	for d.ReadToken(); d.PeekKind() != jsontext.KindEndArray; { //nolint:errcheck // it was read once
		if !has(d, must, nil) {
			return false
		}
	}
	_, err := d.ReadToken()
	return err == nil
}
