// SPDX-License-Identifier: BSD-3-Clause

package operator_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/tyto/operator"
)

// served is the document the API serves, as far as the acts need it.
type served struct {
	Paths map[string]map[string]struct {
		ID          string                     `json:"operationId"`
		Responses   map[string]json.RawMessage `json:"responses"`
		RequestBody struct {
			Content map[string]struct {
				Schema shape `json:"schema"`
			} `json:"content"`
		} `json:"requestBody"`
	} `json:"paths"`
	Components struct {
		Schemas map[string]shape `json:"schemas"`
	} `json:"components"`
}

// shape is a schema as the document writes it: a reference, a one-of, or an object.
type shape struct {
	Ref        string                     `json:"$ref"`
	OneOf      []shape                    `json:"oneOf"`
	Properties map[string]json.RawMessage `json:"properties"`
	Required   []string                   `json:"required"`
}

func servedDocument(t *testing.T) served {
	t.Helper()
	var d served
	if err := json.Unmarshal(document(t, fullBackend(new(int))), &d); err != nil {
		t.Fatal(err)
	}
	return d
}

// variants are the objects a schema is one of, the references followed.
func (d served) variants(s shape) []shape {
	if s.Ref != "" {
		return d.variants(d.Components.Schemas[strings.TrimPrefix(s.Ref, "#/components/schemas/")])
	}
	if len(s.OneOf) == 0 {
		return []shape{s}
	}
	var out []shape
	for _, v := range s.OneOf {
		out = append(out, d.variants(v)...)
	}
	return out
}

// writes are the operations of the document that are acts: every one that is not a read or a question, and
// not the restore or its check.
func (d served) writes() map[string]struct{ method, path string } {
	out := map[string]struct{ method, path string }{}
	for path, item := range d.Paths {
		for method, op := range item {
			if method != "get" && !strings.HasPrefix(op.ID, "restore") && op.ID != "graphql" {
				out[op.ID] = struct{ method, path string }{strings.ToUpper(method), path}
			}
		}
	}
	return out
}

func actsAgree(t *testing.T) {
	t.Run("every act of the document is the table's", func(t *testing.T) {
		d := servedDocument(t)
		want := d.writes()
		got := operator.Acts()
		if len(got) != 65 || len(want) != 65 {
			t.Fatalf("%d acts, %d writes in the document; want 65 of each", len(got), len(want))
		}
		wide := []string{"clock-advance", "clock-scale", "protocol-faults-add", "desync-arm", "update-expect", "update-refuse",
			"update-stall", "machine-console", "machine-identity", "schedule-add"}
		for _, a := range got {
			w, ok := want[a.Name]
			if !ok || a.Method != w.method || a.Path != w.path || a.Name != strings.ReplaceAll(strings.TrimPrefix(a.Path,
				"/admin/v1/"), "/", "-") {
				t.Errorf("act %+v is not the document's %+v", a, w)
				continue
			}
			var codes []int
			for code := range d.Paths[a.Path][strings.ToLower(a.Method)].Responses {
				n, err := strconv.Atoi(code)
				if err != nil {
					t.Fatal(err)
				}
				codes = append(codes, n)
			}
			slices.Sort(codes)
			wantSuccess := 204
			if slices.Contains(wide, a.Name) {
				wantSuccess = 200
			}
			if !slices.Equal(a.Statuses, codes) || a.Success != wantSuccess || !slices.Contains(codes, a.Success) {
				t.Errorf("%s answers %d among %v; the document says %v, and 200 for those that give a body", a.Name,
					a.Success, a.Statuses, codes)
			}
		}
		if !slices.IsSortedFunc(got, func(a, b operator.Act) int { return strings.Compare(a.Name, b.Name) }) {
			t.Error("the acts are not in name order")
		}
	})
	t.Run("what is no act is none: the reads, the restore, the document, a path and a name of another case", func(t *testing.T) {
		for _, name := range []string{"status", "requests", "ipmi-requests", "clock", "protocol-faults", "snapshot",
			"snapshot-taken", "machine-identity-read", "restore", "openapi.json", "machine/button",
			"Machine-Button", "", "no-such-act"} {
			if err := operator.Check(name, []byte(`{}`)); !errors.Is(err, operator.ErrUnknownAct) {
				t.Errorf("Check(%q) = %v, want ErrUnknownAct", name, err)
			}
			if err := operator.CheckNames(name, nil); !errors.Is(err, operator.ErrUnknownAct) {
				t.Errorf("CheckNames(%q) = %v, want ErrUnknownAct", name, err)
			}
		}
	})
	t.Run("the table is the caller's own", func(t *testing.T) {
		a := operator.Acts()
		if len(a) == 0 || len(a[0].Statuses) == 0 {
			t.Fatal("no act to change")
		}
		a[0].Name, a[0].Statuses[0] = "changed", 1
		if b := operator.Acts(); b[0].Name == "changed" || b[0].Statuses[0] == 1 {
			t.Error("a change to the acts reached the next call")
		}
	})
}

// bodiesOf are the bodies that act is held to: its sample, each strict refusal of it, each member emptied, and the rows
// of the tables written for its route.
func bodiesOf(t *testing.T, a operator.Act) []string {
	t.Helper()
	sample := sampleOf(t, a.Method, a.Path)
	out := []string{sample}
	for _, b := range strictRows(t, sample) {
		out = append(out, b)
	}
	m, _ := members(t, sample)
	for k, v := range m {
		if strings.HasPrefix(v, `"`) && k != "pointer" {
			out = append(out, strings.Replace(sample, `"`+k+`":`+v, `"`+k+`":""`, 1))
		}
	}
	switch a.Name {
	case "clock-advance":
		for _, c := range advanceCases {
			out = append(out, c.body)
		}
	case "clock-scale":
		for _, c := range scaleCases {
			out = append(out, c.body)
		}
	case "controller-session-timeout":
		for _, c := range timeoutCases {
			out = append(out, c.body)
		}
	case "protocol-faults-add":
		for _, c := range faultCases {
			out = append(out, c.body)
		}
	case "protocol-faults-clear":
		for _, c := range clearCases {
			out = append(out, c.body)
		}
	case "schedule-add":
		for _, c := range scheduleCases {
			out = append(out, c.body)
		}
	case "machine-os":
		out = append(out, `{"computer":"h","response":"delays"}`, `{"computer":"h","response":"delays","delay":"90s"}`,
			`{"computer":"h","response":"honours","delay":"1s"}`, `{"computer":"h","response":"melts"}`,
			`{"computer":"h","response":"delays","delay":"24h0m0.000000001s"}`, `{"computer":"h","response":"ignores"}`,
			`{"computer":"h","response":null}`, `{"computer":"h","response":"delays","delay":null}`)
	case "pins-set":
		const to = `"controller":"bmc","path":"/r"`
		out = append(out, `{`+to+`,"metricProperty":"/p#/a","value":1}`,
			`{`+to+`,"pointer":"/A","metricProperty":"/p","value":1}`,
			`{`+to+`,"pointer":"/A"}`, `{`+to+`,"pointer":"","value":null}`, `{`+to+`,"pointer":"/A","value":{"a":null}}`,
			`{`+to+`,"pointer":null,"value":1}`, `{`+to+`,"pointer":"/A","value":"`+strings.Repeat("x", 4100)+`"}`)
	}
	return out
}

func checkAgrees(t *testing.T) {
	t.Run("what is taken is what is served", func(t *testing.T) {
		t.Run("a body is taken exactly when the API serves it with a success, and any other is ErrBody", func(t *testing.T) {
			var taken, refusedRows, called int
			// One handler serves every row, since building one marshals the whole API document. Its backend takes
			// every call, so what a row leaves in it changes no later answer.
			h := handler(secret, fullBackend(&called))
			for _, a := range operator.Acts() {
				for _, body := range bodiesOf(t, a) {
					w := send(h, a.Method, a.Path, body)
					err := operator.Check(a.Name, []byte(body))
					switch {
					case w.Code/100 == 2 && err == nil:
						taken++
					case w.Code/100 != 2 && errors.Is(err, operator.ErrBody):
						refusedRows++
					default:
						t.Errorf("%s %.80q: served %d, Check = %v", a.Name, body, w.Code, err)
					}
				}
			}
			if taken < 40 || refusedRows < 200 {
				t.Errorf("only %d rows taken and %d refused: the corpora are not walked", taken, refusedRows)
			}
		})
		t.Run("anchors", func(t *testing.T) {
			const head = `{"controller":"bmc","path":"/r","pointer":"/A","value":"`
			big := head + strings.Repeat("x", 4096-len(head)-2) + `"}`
			for _, c := range []struct {
				act, body string
				ok        bool
			}{
				{"clock-advance", `{"by":"24h"}`, true}, {"clock-advance", `{"by":"25h"}`, false},
				{"clock-advance", ``, false}, {"clock-advance", `{"by":"1s"}{"by":"1s"}`, false},
				{"machine-os", `{"computer":"h","response":"honours"}`, true},
				{"machine-os", `{"computer":"h","response":"delays"}`, false},
				{"machine-os", `{"computer":"h","response":"delays","delay":"1s"}`, true},
				{"protocol-faults-add", `{"kind":"latency"}`, false},
				{"protocol-faults-add", `{"kind":"latency","delay":"1s"}`, true},
				{"machine-button", `{"computer":""}`, false}, {"machine-button", `{"By":"1s"}`, false},
				{"machine-button", `{"computer":"nosuch"}`, true}, {"machine-button-hold", `{"computer":""}`, false},
				{"machine-button-hold", `{"computer":"nosuch"}`, true}, {"controller-reset", `{"controller":"nosuch"}`, true},
				{"pins-set", `{"controller":"nosuch","path":"/r","pointer":"/nothing/here","value":1}`, true},
				{"pins-set", big, true}, {"pins-set", big + " ", false},
			} {
				err := operator.Check(c.act, []byte(c.body))
				if (err == nil) != c.ok || err != nil && !errors.Is(err, operator.ErrBody) {
					t.Errorf("Check(%s, %.60q) = %v, want ok %v", c.act, c.body, err, c.ok)
				}
			}
		})
	})
}

func namesAgree(t *testing.T) {
	t.Run("the names of a body are those of a variant", func(t *testing.T) {
		d := servedDocument(t)
		t.Run("each variant of each act takes its members, its required ones, and those with any one more", func(t *testing.T) {
			var checked int
			for _, a := range operator.Acts() {
				op := d.Paths[a.Path][strings.ToLower(a.Method)]
				vs := d.variants(op.RequestBody.Content["application/json"].Schema)
				for _, v := range vs {
					props := make([]string, 0, len(v.Properties))
					for p := range v.Properties {
						props = append(props, p)
					}
					taken := [][]string{props, v.Required}
					for _, p := range props {
						if !slices.Contains(v.Required, p) {
							taken = append(taken, append(slices.Clone(v.Required), p))
						}
					}
					for _, names := range taken {
						if err := operator.CheckNames(a.Name, names); err != nil {
							t.Errorf("%s %v = %v, want it taken", a.Name, names, err)
						}
						checked++
					}
					foreign := append(slices.Clone(props), "x-foreign")
					if err := operator.CheckNames(a.Name, foreign); !errors.Is(err, operator.ErrBody) {
						t.Errorf("%s with a member of no variant = %v, want ErrBody", a.Name, err)
					}
					if len(vs) == 1 {
						for i := range v.Required {
							short := slices.Delete(slices.Clone(v.Required), i, i+1)
							if err := operator.CheckNames(a.Name, short); !errors.Is(err, operator.ErrBody) {
								t.Errorf("%s of %v = %v, want ErrBody for a required member missing", a.Name, short, err)
							}
						}
					}
				}
			}
			if checked < 60 {
				t.Errorf("%d name sets walked: the document's variants were not read", checked)
			}
		})
		t.Run("anchors", func(t *testing.T) {
			for _, c := range []struct {
				act   string
				names []string
				ok    bool
			}{
				{"pins-set", []string{"controller", "path", "pointer", "value"}, true},
				{"pins-set", []string{"controller", "path", "metricProperty", "metricId", "value"}, true},
				{"pins-set", []string{"controller", "path", "metricProperty", "value"}, true},
				{"pins-set", []string{"controller", "path", "pointer", "metricProperty", "value"}, false},
				{"pins-set", []string{"controller", "path", "pointer"}, false},
				{"machine-firmware", []string{"component", "firmware", "slot", "version"}, true},
				{"machine-firmware", []string{"component"}, false},
				{"machine-firmware", []string{"component", "firmware", "slot", "version", "extra"}, false},
				{"machine-os", []string{"computer", "response", "delay"}, true},
				{"machine-os", []string{"computer"}, false},
				{"machine-link", []string{"component", "width"}, true},
				{"machine-link", []string{"computer", "port", "up"}, true},
				{"machine-link", []string{"computer", "port", "width"}, false},
				{"protocol-faults-clear", []string{"id"}, true}, {"protocol-faults-clear", []string{"all"}, true},
				{"protocol-faults-clear", []string{"id", "all"}, false}, {"protocol-faults-clear", nil, false},
				{"machine-button", []string{"computer", "computer"}, false}, {"machine-button", []string{"Computer"}, false},
			} {
				err := operator.CheckNames(c.act, c.names)
				if (err == nil) != c.ok || err != nil && !errors.Is(err, operator.ErrBody) {
					t.Errorf("CheckNames(%s, %v) = %v, want ok %v", c.act, c.names, err, c.ok)
				}
			}
		})
	})
}

// The table of acts, what Check takes and what CheckNames takes are the served API's.
func TestActVocabulary(t *testing.T) {
	t.Run("T-MODEL-247", func(t *testing.T) {
		t.Run("the acts", actsAgree)
		t.Run("Check", checkAgrees)
		t.Run("CheckNames", namesAgree)
	})
}
