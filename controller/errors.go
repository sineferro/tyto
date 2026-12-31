// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/libhootl/redfish"
	"github.com/sineferro/libhootl/redfish/dmtf"
	"github.com/sineferro/roost/platform/profile"
)

// message is the Base registry's message id, empty for none; those a controller answers with have its wording.
// A query's refusal names nothing of the query, so those carry no argument.
func message(id string) dmtf.Message {
	m, _ := dmtf.BaseMessage(id)
	return m
}

// places is how many arguments text has places for.
func places(text string) int {
	n := 0
	for strings.Contains(text, "%"+strconv.Itoa(n+1)) {
		n++
	}
	return n
}

// said is how a Base message's text says the arguments that a form's args tag names.
var said = map[string]string{"property": "property '%1'", "action": "action '%1'",
	"value,property":      "value '%1' for the property '%2'",
	"type,property,value": "type '%1' with the property '%2' with the value '%3'"}

// fills says whether args, the arguments of a refusal, are those the message id takes.
func fills(id, args string) bool {
	text, as := message(id).Text, said[args]
	return places(text) == 0 || as != "" && strings.Contains(text, as) && places(text) == places(as)
}

// wrappedInfo and directInfo are one extended entry in each envelope, fields in the order each writes them.
type wrappedInfo struct {
	MessageID         string   `json:"MessageId"`
	Severity          string   `json:"Severity"`
	Resolution        string   `json:"Resolution"`
	Message           string   `json:"Message"`
	MessageArgs       []string `json:"MessageArgs"`
	RelatedProperties []string `json:"RelatedProperties"`
}

type directInfo struct {
	Type            string   `json:"@odata.type"`
	Message         string   `json:"Message"`
	MessageArgs     []string `json:"MessageArgs"`
	MessageID       string   `json:"MessageId"`
	MessageSeverity string   `json:"MessageSeverity"`
	Resolution      string   `json:"Resolution"`
}

type wrapped struct {
	Error struct {
		Code    string        `json:"code"`
		Message string        `json:"message"`
		Info    []wrappedInfo `json:"@Message.ExtendedInfo"`
	} `json:"error"`
}

type direct struct {
	Error struct {
		Info    []directInfo `json:"@Message.ExtendedInfo"`
		Code    string       `json:"code"`
		Message string       `json:"message"`
	} `json:"error"`
}

// errorBody is the error object for message id with its arguments, in the controller's envelope; arguments past
// those the message takes are left out.
func errorBody(e profile.Errors, id string, args ...string) []byte {
	m := message(id)
	args = append([]string{}, args[:min(len(args), places(m.Text))]...)
	text := m.Fill(args...)
	var v any
	if e.Envelope.V == profile.Wrapped {
		var w wrapped
		w.Error.Code, w.Error.Message = e.Code.V+"GeneralError", message("GeneralError").Text
		w.Error.Info = []wrappedInfo{{MessageID: e.MessageID.V + id, Severity: m.Severity, Resolution: m.Resolution,
			Message: text, MessageArgs: args, RelatedProperties: []string{}}}
		v = w
	} else {
		var d direct
		d.Error.Info = []directInfo{{Type: "#Message.v1_3_1.Message", Message: text, MessageArgs: args,
			MessageID: e.MessageID.V + id, MessageSeverity: m.Severity, Resolution: m.Resolution}}
		d.Error.Code, d.Error.Message = e.Code.V+id, text
		v = d
	}
	b, _ := json.Marshal(v) // strings and slices of strings only
	return b
}

// notFound is the 404 of a path the capture holds none of: in the form the family gives an unknown member of the
// collection the path's parent is, by the collection's captured type, else in its not-found form. A member is named
// in either slash form.
func (s *Sim) notFound(path string) Answer {
	form := s.errs.NotFound.V
	member := strings.TrimSuffix(path, "/")
	if i := strings.LastIndexByte(member, '/'); len(s.errs.Members) > 0 && i > 0 && i < len(member)-1 {
		if res, ok := s.src.Captured(member[:i]); ok && res.Status/100 == 2 {
			if f := s.errs.Members[redfish.ResourceTypeOf(res.Body)].V; f != 0 {
				form = f
			}
		}
	}
	return s.absent(form, path)
}

// missing is notFound dated at now on the reference.
func (s *Sim) missing(path string, now time.Time) Answer {
	a := s.notFound(path)
	a.Header = s.dated(a.Header, now)
	return a
}

// absent is the 404 of a path the capture holds none of, in form.
func (s *Sim) absent(form profile.Form, path string) Answer {
	a := Answer{Status: http.StatusNotFound, Header: s.errorHeadOf(form)}
	switch form {
	case profile.Page:
		a.Body = []byte(s.errs.Page.V)
	case profile.Redfish:
		parent, name := segments(path)
		a.Body = errorBody(s.errs, "ResourceNotFound", parent, name)
	}
	if ex, ok := s.src.Example(form); ok && form != profile.Redfish {
		a.Body, a.Coding = ex.Body, ex.Coding
	}
	return a
}

// errorHeadOf is the head of an error answer in form f: the capture's own answer not found in that form, else the
// family's head for the form, else the controller's own head with the type a body of the form is sent with.
func (s *Sim) errorHeadOf(f profile.Form) []wire.Header {
	if ex, ok := s.src.Example(f); ok {
		return slices.Clone(ex.Header)
	}
	if h, ok := s.errs.Heads[f]; ok {
		out := make([]wire.Header, len(h.V))
		for i, x := range h.V {
			out[i] = wire.Header{Name: x[0], Value: x[1]}
		}
		return out
	}
	return typed(s.src.Head(), f)
}

// segments are the last two segments of path: the collection and the member it names.
func segments(path string) (parent, name string) {
	path = strings.Trim(path, "/")
	i := strings.LastIndexByte(path, '/')
	name = path[i+1:]
	if i > 0 {
		rest := path[:i]
		parent = rest[strings.LastIndexByte(rest, '/')+1:]
	}
	return parent, name
}

func (s *Sim) notAllowed(method string, res Resource) Answer {
	msg := s.errs.NotAllowed.V
	if method == http.MethodDelete {
		msg = "ResourceCannotBeDeleted"
	}
	h := s.errorHead()
	for _, a := range res.Header {
		if strings.EqualFold(a.Name, "Allow") {
			h = append(h, wire.Header{Name: a.Name, Value: a.Value})
		}
	}
	return Answer{Status: http.StatusMethodNotAllowed, Header: h, Body: errorBody(s.errs, msg)}
}

// errorHead is the head of a Redfish error this controller answers.
func (s *Sim) errorHead() []wire.Header { return s.errorHeadOf(profile.Redfish) }

// typed is head with the Content-Type a body of form f is sent with, in its place: the head's own for an error
// object, an HTML page's, or none for no body.
func typed(head []wire.Header, f profile.Form) []wire.Header {
	out := make([]wire.Header, 0, len(head)+1)
	set := false
	for _, h := range head {
		if !strings.EqualFold(h.Name, "Content-Type") {
			out = append(out, h)
			continue
		}
		switch f {
		case profile.Page:
			out = append(out, wire.Header{Name: h.Name, Value: "text/html"})
		case profile.Redfish:
			out = append(out, h)
		}
		set = true
	}
	if !set && f != profile.Empty {
		ct := "application/json"
		if f == profile.Page {
			ct = "text/html"
		}
		out = append(out, wire.Header{Name: "Content-Type", Value: ct})
	}
	return out
}

// EndsAtHead says whether a client reads an answer of status to its head's end, whatever length the head states. A 205 has
// no body either, but only its length says so.
func EndsAtHead(status int) bool {
	return status/100 == 1 || status == http.StatusNoContent || status == http.StatusNotModified
}

// borrowed is head, captured with an answer of another status, as an answer of status has it: without that one's length
// where the status itself ends the answer at its head.
func borrowed(head []wire.Header, status int) []wire.Header {
	if !EndsAtHead(status) {
		return head
	}
	return slices.DeleteFunc(slices.Clone(head), func(h wire.Header) bool { return strings.EqualFold(h.Name, "Content-Length") })
}

// Failure is the error answer at status to path, in the error form of the controller that answers path: this one's,
// or for a path a relay owns, that relayed controller's, which answers it only while the relay is open: else the
// answer is the Standin a read gets.
func (s *Sim) Failure(path string, status int) Answer {
	snap := s.m.View()
	if rl := s.relayOf(path); rl != nil {
		if !rl.Open(snap) {
			return s.notReady(rl, snap)
		}
		return rl.Failure(path, status, Live(snap))
	}
	return s.unavailable(status, snap.Now())
}

// Unavailable is the controller's own error at status, whatever path it is asked for, as it refuses a request it is too
// loaded to take: never a relay's form.
func (s *Sim) Unavailable(status int) Answer { return s.unavailable(status, s.m.View().Now()) }

func (s *Sim) unavailable(status int, now time.Time) Answer {
	return Answer{Status: status, Header: s.dated(borrowed(s.errorHead(), status), now),
		Body: errorBody(s.errs, "GeneralError")}
}
