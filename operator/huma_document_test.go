// SPDX-License-Identifier: BSD-3-Clause

package operator_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sineferro/libhootl/testing/update"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/view/https"
)

// document is the served document of an API over b.
func document(t *testing.T, b operator.Backend) []byte {
	t.Helper()
	w := send(operator.Handler(bearing(secret), b), "GET", "/admin/v1/openapi.json", "")
	if w.Code != 200 || w.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("the document = %d %q", w.Code, w.Header().Get("Content-Type"))
	}
	return w.Body.Bytes()
}

// replayBackend is the parts of a node that replays a capture: none of the machine's, and no snapshot.
func replayBackend() operator.Backend { return replaying(new(int)) }

func replaying(called *int) operator.Backend {
	b := fullBackend(called)
	b.Act, b.Console, b.Controller, b.Snapshot, b.Restore, b.Level, b.Attestation = nil, nil, nil, nil, nil, nil, nil
	b.Power, b.Machine, b.Changes, b.Clocks, b.Structure, b.Presentation = nil, nil, nil, nil, nil, nil
	b.Ask, b.Replace, b.Numbers, b.Renumber = nil, nil, nil, nil
	b.IPMILog = nil
	return b
}

func TestDocumentGolden(t *testing.T) {
	golden := func(file string, b operator.Backend) func(*testing.T) {
		return func(t *testing.T) {
			got := document(t, b)
			if update.Asked() {
				if err := os.MkdirAll("../docs/reference", 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, got, 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(file)
			if err != nil || !bytes.Equal(got, want) {
				t.Errorf("the document differs from %s (%v); rewrite it with -update and read the difference", file, err)
			}
		}
	}
	t.Run("T-MODEL-087", golden("../docs/reference/operator-api.json", fullBackend(new(int))))
	t.Run("T-REPLAY-218", golden("testdata/openapi-replay.json", replayBackend()))
	t.Run("the document holds nothing a node that lacks a part cannot do", func(t *testing.T) {
		full, replay := string(document(t, fullBackend(new(int)))), string(document(t, replayBackend()))
		for _, id := range []string{"machine-button", "machine-power", "machine", "machine-changes",
			"machine-structure", "machine-presentation", "graphql", "controller-clocks",
			"controller-reset", "level", "snapshot", "snapshot-take", "snapshot-taken", "restore",
			"restore-check"} {
			if !strings.Contains(full, `"operationId":"`+id+`"`) || strings.Contains(replay, `"operationId":"`+id+`"`) {
				t.Errorf("%s is in the full document and not the replay one: want both", id)
			}
		}
	})
}

func TestDocumentShape(t *testing.T) {
	t.Parallel()
	var doc struct {
		Paths map[string]map[string]struct {
			OperationID string `json:"operationId"`
			Security    []map[string][]string
			Responses   map[string]struct {
				Content map[string]struct {
					Schema struct {
						Ref string `json:"$ref"`
					}
				} `json:"content"`
			}
			Cap *int64 `json:"x-max-body-bytes"`
		}
		Components struct {
			Schemas map[string]struct {
				Properties map[string]struct{ Enum []any }
			}
		}
	}
	if err := json.Unmarshal(document(t, fullBackend(new(int))), &doc); err != nil {
		t.Fatal(err)
	}
	t.Run("every operation needs a token; a 400, a 403, a 409 and a 503 give a reason, others no body", func(t *testing.T) {
		for path, item := range doc.Paths {
			for method, op := range item {
				asks := path == graphqlAt // whose refusals have a form of their own
				if len(op.Security) != 1 || !asks && op.Responses["401"].Content != nil ||
					op.Responses["default"].Content != nil {
					t.Errorf("%s %s: security %v, 401 content %v", method, path, op.Security, op.Responses["401"].Content)
				}
				for code, r := range op.Responses {
					reason := code == "400" || code == "403" || code == "409" || code == "503"
					got := r.Content["application/json"].Schema.Ref
					if asks {
						if code[0] != '2' && got != "#/components/schemas/Unanswered" {
							t.Errorf("%s %s answers %s with the body %v", method, path, code, r.Content)
						}
						continue
					}
					if code[0] != '2' && (reason && got != "#/components/schemas/Reason" || !reason && r.Content != nil) {
						t.Errorf("%s %s answers %s with the body %v", method, path, code, r.Content)
					}
				}
			}
		}
	})
	t.Run("every 200 is JSON, and a snapshot the node refuses is a 409", func(t *testing.T) {
		for path, item := range doc.Paths {
			for method, op := range item {
				types := 1
				if path == graphqlAt {
					types = 2 // GraphQL's own beside it
				}
				if r, ok := op.Responses["200"]; ok && len(r.Content) != types {
					t.Errorf("%s %s answers 200 with content %v, want %d types", method, path, r.Content, types)
				}
			}
		}
		codes := slices.Sorted(maps.Keys(doc.Paths["/admin/v1/snapshot"]["get"].Responses))
		if want := []string{"200", "401", "403", "409", "500"}; !slices.Equal(codes, want) {
			t.Errorf("the snapshot lists the answers %v, want %v", codes, want)
		}
	})
	t.Run("each body route states the cap its body is read to", func(t *testing.T) {
		for _, r := range registered(t) {
			op := doc.Paths[r.Path][strings.ToLower(r.Method)]
			if (r.Max > 0) != (op.Cap != nil) || op.Cap != nil && *op.Cap != r.Max {
				t.Errorf("%s: the document says cap %v, the route %d", r.ID, op.Cap, r.Max)
			}
		}
	})
	t.Run("each vocabulary in the document is its owner's table", func(t *testing.T) {
		enum := func(schema, prop string) (out []string) {
			for _, v := range doc.Components.Schemas[schema].Properties[prop].Enum {
				out = append(out, fmt.Sprint(v))
			}
			return out
		}
		var kinds []string
		for _, s := range []string{"NewLatencyFault", "NewStatusFault", "NewBytesFault", "NewPlainFault"} {
			kinds = append(kinds, enum(s, "kind")...)
		}
		var want []string
		for _, k := range https.Kinds() {
			want = append(want, string(k))
		}
		slices.Sort(kinds)
		slices.Sort(want)
		if !slices.Equal(kinds, want) {
			t.Errorf("fault kinds in the document %v, the table %v", kinds, want)
		}
		var forms []string
		for _, f := range https.StatusBodies() {
			forms = append(forms, string(f))
		}
		if got := enum("NewStatusFault", "body"); !slices.Equal(got, forms) {
			t.Errorf("fault bodies in the document %v, the table %v", got, forms)
		}
		var resp []string
		for _, r := range machine.Responses() {
			resp = append(resp, string(r))
		}
		got := append(slices.Clone(enum("OSResponsePlain", "response")), enum("OSResponseDelays", "response")...)
		if slices.Sort(got); !slices.Equal(got, slices.Sorted(slices.Values(resp))) {
			t.Errorf("OS responses in the document %v, the table %v", got, resp)
		}
		failing := []string{operator.KindPanic, operator.KindListen, operator.KindHost, operator.KindController}
		if got := enum("Failure", "kind"); !slices.Equal(got, failing) {
			t.Errorf("failure kinds %v", got)
		}
		if got := enum("Mode", "run"); !slices.Equal(got, []string{operator.RunReplay, operator.RunModelled}) {
			t.Errorf("run modes %v", got)
		}
	})
}

// It describes its routes afresh, which a case running beside it could describe first: it runs alone.
func TestDocumentIsStable(t *testing.T) {
	want := document(t, fullBackend(new(int)))
	for name, arrange := range map[string]func([]func()){
		"reversed": func(r []func()) { slices.Reverse(r) },
		"rotated":  func(r []func()) { r[0], r[len(r)-1] = r[len(r)-1], r[0] },
	} {
		h, _ := operator.Registrations(bearing(secret), fullBackend(new(int)), arrange)
		w := send(h, "GET", "/admin/v1/openapi.json", "")
		if !bytes.Equal(w.Body.Bytes(), want) {
			t.Errorf("registered %s, the document differs", name)
		}
	}
	t.Run("a change of a cap changes the document", func(t *testing.T) {
		b := fullBackend(new(int))
		b.RestoreBytes++
		if bytes.Equal(document(t, b), want) {
			t.Error("a restore cap one byte over leaves the document as it was")
		}
	})
	t.Run("only the document's own path serves it, behind the token", func(t *testing.T) {
		for _, p := range []string{"/admin/v1/openapi.yaml", "/admin/v1/openapi-3.0.json", "/admin/v1/docs",
			"/admin/v1/schemas"} {
			refusedAs(t, p, send(handler(secret, fullBackend(new(int))), "GET", p, ""), 404)
		}
	})
}

// It counts the documents made, which a case running beside it could add to: it runs alone.
func TestDocumentMadeWhenAsked(t *testing.T) {
	hs, documentOf := operator.Undescribed(bearing(secret), fullBackend(new(int)), 2)
	send(hs[0], "GET", "/admin/v1/status", "")
	if n := operator.Documents(); n != 0 {
		t.Fatalf("%d documents made for APIs nobody asked for one", n)
	}
	got := make([][]byte, 16)
	var wg sync.WaitGroup
	for i := range got {
		wg.Go(func() { got[i] = documentOf[i%2]() })
	}
	wg.Wait()
	for i := range got {
		if &got[i][0] != &got[0][0] {
			t.Errorf("request %d, at once with the first, made a document of its own", i+1)
		}
	}
	if w := send(hs[1], "GET", "/admin/v1/openapi.json", ""); !bytes.Equal(w.Body.Bytes(), got[0]) ||
		operator.Documents() != 1 {
		t.Errorf("the API served %d bytes of %d, with %d documents made, want the one", w.Body.Len(), len(got[0]),
			operator.Documents())
	}
}
