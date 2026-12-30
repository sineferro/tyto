// SPDX-License-Identifier: BSD-3-Clause

package update

import (
	jsonv2 "encoding/json/v2"
	"slices"
	"strings"

	"github.com/sineferro/libhootl/net/wire"
)

// Payload is what a Task shows of the request that made it. It holds nothing that could be a secret of the client's.
type Payload struct {
	HTTPOperation string   `json:"HttpOperation"`
	TargetURI     string   `json:"TargetUri"`
	HTTPHeaders   []string `json:"HttpHeaders"`
	JSONBody      string   `json:"JsonBody,omitempty"`
}

// shownHeaders are the headers that a Payload shows: named one by one, as any other may hold a login or a token.
var shownHeaders = []string{"accept", "accept-encoding", "user-agent", "host", "connection", "content-length", "upgrade"}

// PayloadOf is the Payload of a request of method for path, its query left off, with the headers head and the body JSONBody.
func PayloadOf(method, path string, head []wire.Header, body string) *Payload {
	p := &Payload{HTTPOperation: method, TargetURI: path, HTTPHeaders: []string{}, JSONBody: body}
	for _, h := range head {
		if slices.Contains(shownHeaders, strings.ToLower(h.Name)) && !strings.Contains(h.Value, "@") {
			p.HTTPHeaders = append(p.HTTPHeaders, h.Name+": "+h.Value)
		}
	}
	return p
}

// SimpleShown is what a Payload shows of the body of a SimpleUpdate that SimpleRequest took: the parameters that the controller
// reads, never the credentials. An address loses its query, where a signature or a token may be, and one with an "@" is left
// out, as what is before that may be a login.
func SimpleShown(body []byte) string {
	var p simpleParams
	if jsonv2.Unmarshal(body, &p) != nil {
		return ""
	}
	login := func(s string) bool { return strings.Contains(s, "@") }
	image := p.ImageURI
	if login(image) {
		image = ""
	}
	if i := strings.IndexAny(image, "?#"); i >= 0 {
		image = image[:i]
	}
	b, _ := jsonv2.Marshal(struct {
		ImageURI         string   `json:"ImageURI,omitempty"`
		TransferProtocol string   `json:"TransferProtocol,omitempty"`
		Targets          []string `json:"Targets,omitempty"`
		ApplyTime        string   `json:"@Redfish.OperationApplyTime,omitempty"`
	}{image, p.TransferProtocol, slices.DeleteFunc(p.Targets, login), p.ApplyTime})
	return string(b)
}
