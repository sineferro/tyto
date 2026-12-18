// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/sineferro/tyto/controller/files"
	"github.com/sineferro/tyto/platform/profile"
)

// messages are the Base registry messages a controller answers with; their wording is the registry's. A query's
// refusal names nothing of the query, so those carry no argument.
var messages = files.Base(
	"GeneralError", "ResourceNotFound", "ResourceCannotBeDeleted", "QueryNotSupported",
	"QueryNotSupportedOnResource", "QueryParameterValueFormatError", "QueryParameterOutOfRange",
	"QueryCombinationInvalid", "ResourceAlreadyExists", "PropertyMissing", "CreateLimitReachedForResource",
	"Success", "PreconditionFailed", "PropertyNotWritable", "PropertyValueNotInList", "PropertyValueTypeError",
	"PropertyValueFormatError", "PropertyValueConflict", "MalformedJSON", "ActionNotSupported", "ResourceInUse",
	"ServiceTemporarilyUnavailable", "ServiceInUnknownState", "OperationNotAllowed",
)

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
	takes := 0
	for strings.Contains(m.Text, "%"+strconv.Itoa(takes+1)) {
		takes++
	}
	args = append([]string{}, args[:min(len(args), takes)]...)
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
