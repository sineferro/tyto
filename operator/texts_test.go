// SPDX-License-Identifier: BSD-3-Clause

package operator_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/operator"
)

// written is what the tests read of a document.
type written struct {
	Info struct{ Description string }
	Tags []struct{ Name, Description string }
	// Paths are the calls by path and method.
	Paths      map[string]map[string]writtenCall
	Components struct {
		Schemas map[string]struct {
			Properties map[string]struct{ Description string }
		}
		SecuritySchemes map[string]struct{ Description string }
	}
}

type writtenCall struct {
	path, method                      string
	OperationID, Summary, Description string
	Tags                              []string
	Parameters                        []struct{ Name, Description string }
	RequestBody                       *struct {
		Content map[string]struct{ Example json.RawMessage }
	}
	Responses map[string]struct{ Description string }
}

// readDocuments are the documents of a node that has every part and of one that replays a capture, by what a failure calls them.
func readDocuments(t *testing.T) map[string]written {
	t.Helper()
	out := map[string]written{}
	for name, b := range map[string]operator.Backend{"full": fullBackend(new(int)), "replay": replayBackend()} {
		var d written
		if err := json.Unmarshal(document(t, b), &d); err != nil {
			t.Fatal(err)
		}
		out[name] = d
	}
	return out
}

// calls are the calls of the document, by path.
func (d written) calls() []writtenCall {
	var out []writtenCall
	for _, path := range slices.Sorted(maps.Keys(d.Paths)) {
		for method, c := range d.Paths[path] {
			c.path, c.method = path, strings.ToUpper(method)
			out = append(out, c)
		}
	}
	return out
}

var listedReason = regexp.MustCompile("(?m)^- `([a-z0-9-]+)`: (.*)$")

func TestDocumentTexts(t *testing.T) {
	docs := readDocuments(t)
	t.Run("the document, its token and every call, parameter, answer and member has a text", func(t *testing.T) {
		for name, d := range docs {
			if d.Info.Description == "" || d.Components.SecuritySchemes["bearer"].Description == "" {
				t.Errorf("%s: the document or its token has no description", name)
			}
			if len(d.Paths) == 0 || len(d.Components.Schemas) == 0 {
				t.Fatalf("%s: no calls or no schemas", name)
			}
			for _, c := range d.calls() {
				if c.Summary == "" || c.Description == "" {
					t.Errorf("%s: %s %s has no summary or no description", name, c.method, c.path)
				}
				for _, p := range c.Parameters {
					if p.Description == "" {
						t.Errorf("%s: the parameter %s of %s has no description", name, p.Name, c.OperationID)
					}
				}
				for status, r := range c.Responses {
					if r.Description == "" {
						t.Errorf("%s: the answer %s of %s has no description", name, status, c.OperationID)
					}
				}
			}
			for schema, s := range d.Components.Schemas {
				for member, of := range s.Properties {
					if of.Description == "" {
						t.Errorf("%s: %s.%s has no description", name, schema, member)
					}
				}
			}
		}
	})
	t.Run("every summary is short, has no full stop and is of one call", func(t *testing.T) {
		for name, d := range docs {
			of := map[string]string{}
			for _, c := range d.calls() {
				if len(c.Summary) > 60 || strings.HasSuffix(c.Summary, ".") {
					t.Errorf("%s: the summary of %s is over 60 characters or ends in a full stop: %q",
						name, c.OperationID, c.Summary)
				}
				if other := of[c.Summary]; other != "" {
					t.Errorf("%s: %s and %s have one summary: %q", name, other, c.OperationID, c.Summary)
				}
				of[c.Summary] = c.OperationID
			}
		}
	})
	t.Run("every call is in one group, and the groups are those of the calls, each described", func(t *testing.T) {
		for name, d := range docs {
			calls := map[string]int{}
			for _, c := range d.calls() {
				if len(c.Tags) != 1 {
					t.Errorf("%s: %s is in the groups %q: want one", name, c.OperationID, c.Tags)
					continue
				}
				calls[c.Tags[0]]++
			}
			for _, g := range d.Tags {
				if g.Description == "" || calls[g.Name] == 0 {
					t.Errorf("%s: the group %s has no description, or no call: %d", name, g.Name, calls[g.Name])
				}
				delete(calls, g.Name)
			}
			if len(calls) > 0 {
				t.Errorf("%s: groups that calls are in and the document does not have: %v", name, calls)
			}
		}
	})
	t.Run("every text is of something that is there", func(t *testing.T) {
		d := docs["full"]
		there := map[string]bool{}
		for _, c := range d.calls() {
			there[c.OperationID] = true
			for _, p := range c.Parameters {
				there[c.OperationID+"."+p.Name] = true
			}
			for _, r := range c.Responses {
				for _, m := range listedReason.FindAllStringSubmatch(r.Description, -1) {
					there["reason "+m[1]] = true
					there[c.OperationID+" reason "+m[1]] = true
				}
			}
		}
		for schema, s := range d.Components.Schemas {
			for member := range s.Properties {
				there["member "+schema+"."+member] = true
			}
		}
		for _, g := range d.Tags {
			there["group "+g.Name] = true
		}
		for _, name := range operator.Texts() {
			if !there[name] {
				t.Errorf("there is a text for %q, which the document does not have", name)
			}
		}
	})
}

func TestDocumentExamples(t *testing.T) {
	backends := map[string]operator.Backend{"full": fullBackend(new(int)), "replay": replayBackend()}
	for name, d := range readDocuments(t) {
		h := operator.Handler(bearing(secret), backends[name])
		for _, c := range d.calls() {
			if c.RequestBody == nil {
				continue
			}
			t.Run(name+" takes the example of "+c.OperationID, func(t *testing.T) {
				example := c.RequestBody.Content["application/json"].Example
				if len(example) == 0 {
					t.Fatal("there is none")
				}
				if w := send(h, c.method, c.path, string(example)); w.Code >= http.StatusBadRequest {
					t.Errorf("%s is refused: %d %s", example, w.Code, w.Body)
				}
			})
		}
	}
}

func TestDocumentReasons(t *testing.T) {
	for name, d := range readDocuments(t) {
		for _, c := range d.calls() {
			for _, status := range []string{"400", "409"} {
				r, gives := c.Responses[status]
				listed := listedReason.FindAllStringSubmatch(r.Description, -1)
				if gives && status == "400" && len(listed) == 0 {
					t.Errorf("%s: %s lists no reason for its 400", name, c.OperationID)
				}
				words := map[string]bool{}
				for _, m := range listed {
					if m[2] == "" || words[m[1]] {
						t.Errorf("%s: %s lists %s twice or with no text", name, c.OperationID, m[1])
					}
					words[m[1]] = true
				}
			}
		}
	}
	t.Run("a call lists no reason that has no text, or whose status it never answers", func(t *testing.T) {
		d := readDocuments(t)["full"]
		answers := map[string][]string{}
		for _, c := range d.calls() {
			for status, r := range c.Responses {
				if status == "403" {
					continue // for the token, whatever the call
				}
				for _, m := range listedReason.FindAllStringSubmatch(r.Description, -1) {
					answers[c.OperationID] = append(answers[c.OperationID], m[1])
				}
			}
		}
		for id, words := range operator.Refusals() {
			got := slices.Sorted(slices.Values(answers[id]))
			if want := slices.Sorted(slices.Values(words)); !slices.Equal(got, want) {
				t.Errorf("%s lists %q of its reasons %q", id, got, want)
			}
		}
		if len(answers) == 0 || !slices.Contains(slices.Collect(maps.Keys(answers)), "pins-set") {
			t.Error("no call lists a reason")
		}
	})
}
