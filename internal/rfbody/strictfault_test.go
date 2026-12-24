// SPDX-License-Identifier: BSD-3-Clause

package rfbody_test

import (
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/internal/rfbody"
)

// faultCases are bodies and the fault each holds, by StrictFault's one rule: a body that decodes once a single allowance
// is made has that fault, and one that needs both, or none, or is no JSON, has none.
var faultCases = []struct {
	name  string
	body  string
	fault redfish.Fault
	ok    bool
}{
	{"a name given twice", `{"Name":"a","Name":"b"}`, redfish.DuplicateName, true},
	{"a name given twice below", `{"Inner":{"ID":"a","ID":"b"},"L":[1]}`, redfish.DuplicateName, true},
	{"a name given twice in an array's object", `{"L":[{"K":1,"K":1}]}`, redfish.DuplicateName, true},
	{"a byte that is not UTF-8", "{\"Name\":\"a\xffb\"}", redfish.InvalidText, true},
	{"a lone surrogate escape", `{"Name":"a\ud800b"}`, redfish.InvalidText, true},
	{"a lone low surrogate escape", `{"Name":"\udc00"}`, redfish.InvalidText, true},
	{"a name that is not UTF-8", "{\"N\xff\":1}", redfish.InvalidText, true},
	{"a strict body", `{"Name":"a","Inner":{"ID":"b"},"T":"\ud83d\ude00"}`, "", false},
	{"names that differ by case", `{"Name":"a","name":"b"}`, "", false},
	{"both faults", "{\"Name\":\"\xff\",\"Name\":1}", "", false},
	{"both faults, the repeat first", "{\"A\":1,\"A\":2,\"B\":\"\xff\"}", "", false},
	{"a truncated body", `{"Name":"a","Name":`, "", false},
	{"a truncated body with bad text", "{\"Name\":\"\xff", "", false},
	{"more after the value", `{"Name":"a","Name":"b"} {}`, "", false},
	{"no JSON", `<html><body>502</body></html>`, "", false},
	{"nothing", ``, "", false},
}

func TestStrictFault(t *testing.T) {
	for _, c := range faultCases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := rfbody.StrictFault([]byte(c.body), len(c.body))
			if got != c.fault || ok != c.ok {
				t.Errorf("StrictFault = %q, %v; want %q, %v", got, ok, c.fault, c.ok)
			}
		})
	}
	t.Run("a body over the bound has none, one of exactly the bound has its fault", func(t *testing.T) {
		body := `{"Name":"` + strings.Repeat("a", 40) + `","Name":"b"}`
		if got, ok := rfbody.StrictFault([]byte(body), len(body)); got != redfish.DuplicateName || !ok {
			t.Errorf("at the bound: %q, %v; want duplicate-name", got, ok)
		}
		if got, ok := rfbody.StrictFault([]byte(body), len(body)-1); ok {
			t.Errorf("over the bound: %q, %v; want none", got, ok)
		}
	})
}

// A body has a fault only if the strict decode refuses it, so the fault is never one of a body Strict takes.
func FuzzStrictFault(f *testing.F) {
	for _, c := range faultCases {
		f.Add([]byte(c.body))
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		fault, ok := rfbody.StrictFault(body, 1<<12)
		if !ok {
			if fault != "" {
				t.Fatalf("no fault, yet %q", fault)
			}
			return
		}
		var v any
		if redfish.Strict(body, 1<<12, &v) == nil {
			t.Fatalf("fault %q of a body Strict takes", fault)
		}
		if fault != redfish.DuplicateName && fault != redfish.InvalidText {
			t.Fatalf("fault %q is no word of the vocabulary", fault)
		}
		if len(body) > 1<<12 {
			t.Fatal("a fault of a body over the bound")
		}
	})
}
