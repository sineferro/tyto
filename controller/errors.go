// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/registry"
)

// messages are the Base registry's messages, those a controller answers with among them; their wording is the registry's.
// A query's refusal names nothing of the query, so those carry no argument.
var messages = registry.Base()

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
	text, as := messages[id].Text, said[args]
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
	m := messages[id]
	args = append([]string{}, args[:min(len(args), places(m.Text))]...)
	pairs := make([]string, 0, 2*len(args))
	for i, a := range args {
		pairs = append(pairs, "%"+strconv.Itoa(i+1), a)
	}
	// One pass, so an argument holding a placeholder is not substituted in turn.
	text := strings.NewReplacer(pairs...).Replace(m.Text)
	var v any
	if e.Envelope.V == profile.Wrapped {
		var w wrapped
		w.Error.Code, w.Error.Message = e.Code.V+"GeneralError", messages["GeneralError"].Text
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
