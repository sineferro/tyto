// SPDX-License-Identifier: BSD-3-Clause

package nodeapi

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// schema is the part of a JSON schema that the contract is held to.
type schema struct {
	Ref        string            `json:"$ref"`
	Properties map[string]schema `json:"properties"`
	Required   []string          `json:"required"`
	Items      *schema           `json:"items"`
}

type content struct {
	Content map[string]struct {
		Schema schema `json:"schema"`
	} `json:"content"`
}

type contractDocument struct {
	Paths map[string]map[string]struct {
		OperationID string `json:"operationId"`
		Parameters  []struct {
			Name string `json:"name"`
		} `json:"parameters"`
		Responses map[string]content `json:"responses"`
	} `json:"paths"`
	Components struct {
		Schemas map[string]schema `json:"schemas"`
	} `json:"components"`
}

func (d contractDocument) resolve(s schema) schema {
	if s.Ref == "" {
		return s
	}
	return d.Components.Schemas[strings.TrimPrefix(s.Ref, "#/components/schemas/")]
}

// promises fails for each member of a row, or of the answer itself, that the client needs and the schema does not promise.
func (d contractDocument) promises(t *testing.T, at string, s schema, must []string) {
	t.Helper()
	s = d.resolve(s)
	for _, name := range must {
		if _, there := s.Properties[name]; !there || !slices.Contains(s.Required, name) {
			t.Errorf("%s may lack %s", at, name)
		}
	}
}

func (d contractDocument) gives(t *testing.T, id string, s schema, n needs) {
	t.Helper()
	s = d.resolve(s)
	d.promises(t, id, s, n.must)
	for list, must := range n.rows {
		of := s
		if list != "" {
			of = d.resolve(s.Properties[list])
		}
		if of.Items == nil {
			t.Errorf("%s has no list %q", id, list)
			continue
		}
		d.promises(t, id+" "+list+"[]", *of.Items, must)
	}
}

// has fails for each member of a body of the client's own that the schema lacks. The other bodies are the server's too.
func (d contractDocument) has(t *testing.T, at string, s schema, typ reflect.Type) {
	t.Helper()
	for _, f := range reflect.VisibleFields(typ) {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if _, there := d.resolve(s).Properties[name]; !there && !f.Anonymous {
			t.Errorf("%s has no %s", at, name)
		}
	}
}

// The client is held to the document of the API, which the tests of the server hold that to.
func TestContract(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../docs/reference/operator-api.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc contractDocument
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	for id, op := range map[string]operation{
		"status": getStatus, "clock": getClock, "machine": getMachine, "machine-changes": getMachineChanges,
		"alarms": getAlarms, "controller-clocks": getControllerClocks, "schedule": getSchedule, "schedule-add": addSchedule,
		"schedule-clear": clearSchedule, "snapshot": getSnapshot, "snapshot-taken": getTaken, "restore": restoreSnapshot,
		"restore-check": checkRestore,
	} {
		got, ok := doc.Paths[op.path][strings.ToLower(op.method)]
		if !ok || got.OperationID != id {
			t.Errorf("%s %s is %q, want %s", op.method, op.path, got.OperationID, id)
			continue
		}
		doc.gives(t, id, got.Responses["200"].Content["application/json"].Schema, op.gives)
		if op.method == "POST" {
			doc.promises(t, id+" refuses", got.Responses["409"].Content["application/json"].Schema, []string{"reason"})
		}
	}
	doc.has(t, "status", doc.Components.Schemas["Status"], reflect.TypeFor[statusBody]())
	doc.promises(t, "machine-changes", doc.Components.Schemas["MachineChanges"], []string{"seed", "more", "runValidity", "mark"})
	// Wrong passes over what a node does not say, so a member of another name would hide all that goes wrong there.
	for _, name := range wrong {
		for _, schema := range []string{"RunValidity", "Wrong"} {
			if _, there := doc.Components.Schemas[schema].Properties[name]; !there {
				t.Errorf("the %s of a node has no %s", schema, name)
			}
		}
	}
	if p := doc.Paths[getMachineChanges.path]["get"].Parameters; len(p) != 3 || p[0].Name != "after" ||
		p[1].Name != "wait" || p[2].Name != "mark" {
		t.Errorf("machine-changes takes %+v", p)
	}
}

// The page of the bounds has the client's as the code does.
func TestBoundsArePublished(t *testing.T) {
	t.Parallel()
	page, err := os.ReadFile("../docs/bounds.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, bound := range []string{
		fmt.Sprintf("%d MiB (`nodeapi.MaxAnswer`)", MaxAnswer>>20),
		fmt.Sprintf("%d s (`nodeapi.defaultLimit`)", defaultLimit/time.Second),
		fmt.Sprintf("%d (`nodeapi.keptOpen`)", keptOpen),
		fmt.Sprintf("%d (`nodeapi.MaxLinks`)", MaxLinks),
		fmt.Sprintf("%d (`nodeapi.MaxInputs`)", MaxInputs),
		fmt.Sprintf("%d KiB (`nodeapi.MaxInputsBody`", MaxInputsBody>>10),
		fmt.Sprintf("%d KiB\n  (`nodeapi.MaxLinksBody`", MaxLinksBody>>10),
	} {
		if !strings.Contains(string(page), " "+bound) {
			t.Errorf("docs/bounds.md does not say %q", bound)
		}
	}
}
