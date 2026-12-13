// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	rf "github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/internal/wire"
)

// credentials are the Basic credentials of r's account, or none when it has none.
func (r *replay) credentials() []wire.Header {
	if r.account.UserName == "" {
		return nil
	}
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte(r.account.UserName+":"+r.account.Password))
	return []wire.Header{{Name: "Authorization", Value: basic}}
}

// request is method on target as r's account sends it: its credentials, then the headers hs, then body as JSON when
// one is given.
func (r *replay) request(method, target string, hs []wire.Header, body ...string) *wire.Request {
	req := &wire.Request{Method: method, Target: target, Proto: "HTTP/1.1",
		Headers: slices.Concat([]wire.Header{{Name: "Host", Value: "bmc"}}, r.credentials(), hs)}
	if len(body) > 0 {
		req.Headers = append(req.Headers, wire.Header{Name: "Content-Type", Value: "application/json"},
			wire.Header{Name: "Content-Length", Value: fmt.Sprint(len(body[0]))})
		req.Body = strings.NewReader(body[0])
	}
	return req
}

// send is the answer to req as it came off the wire.
func (r *replay) send(t *testing.T, req *wire.Request) *wire.Response {
	t.Helper()
	var got []byte
	resp, _, err := r.client.Do(context.Background(), req, func(_ *wire.Response, b io.Reader) error {
		var err error
		got, err = io.ReadAll(b)
		return err
	})
	if err != nil {
		t.Fatalf("%s %.80s: %v", req.Method, req.Target, err)
	}
	resp.Body = got
	return resp
}

// statusOf is the status r's node answers method on path with, sent as fetch sends it: 0 for none, so that a
// goroutine that may outlive its test can call it.
func (r *replay) statusOf(method, path string) int {
	drain := func(_ *wire.Response, b io.Reader) error { _, err := io.Copy(io.Discard, b); return err }
	resp, _, err := r.client.Do(context.Background(), r.request(method, path, r.extra), drain)
	if err != nil {
		return 0
	}
	return resp.Status
}

// fetch sends method on path as r's account, with r's extra headers and body when one is given.
func (r *replay) fetch(t *testing.T, method, path string, body ...string) *wire.Response {
	t.Helper()
	return r.send(t, r.request(method, path, r.extra, body...))
}

// servedLiteral is the literal at pointer in the body r serves at path, which must answer 200.
func servedLiteral(t *testing.T, r *replay, path, pointer string) string {
	t.Helper()
	got := r.fetch(t, "GET", path)
	if got.Status != 200 {
		t.Fatalf("GET %s = %d %s", path, got.Status, got.Body)
	}
	at, err := rf.Locate(got.Body, pointer)
	if err != nil {
		t.Fatalf("%s holds nothing at %s: %s", path, pointer, got.Body)
	}
	return string(got.Body[at.Start:at.End])
}
