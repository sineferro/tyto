// SPDX-License-Identifier: BSD-3-Clause

package rfbody_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/internal/rfbody"
)

func FuzzSets(f *testing.F) {
	for _, body := range []string{
		``, `{}`, ` {"A":1} `, `{"Boot":{"T":"Pxe","E":"Once"},"AssetTag":"x"}`, `{"BootOrder":["B1","B2"],"R":[]}`,
		`{"L":[{"x":1},{"x":2}]}`, `{"Oem":{}}`, `{"a/b":{"c~d":true}}`, `{"N":18446744073709551617,"F":1.50}`,
		`{"😀":1}`, `{"A":1,"A":2}`, `{"L":[[{"y":{"x":1,"x":2}}]]}`, `{"a\u0001":1}`, `{"\ud800":1}`,
		"{\"A\":\"\xff\"}", `{"A":1,}`, `{"A":1} x`, `{"B":{`, `{"B":{ `, `{"B":{"A":[`,
		nestedObject(rfbody.MaxSetDepth), nestedObject(rfbody.MaxSetDepth + 1), wideObject(8),
		`{"A":` + strings.Repeat("[", rfbody.MaxSetDepth) + strings.Repeat("]", rfbody.MaxSetDepth) + `}`,
		`{"A":"\ud800"}`, `{"A":["\udc00"]}`, `{"A":"\ud83d\ude00"}`, `{"a\u0085":1}`, `{"a\u202e":1}`,
	} {
		f.Add([]byte(body))
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		got, ok := rfbody.Sets(body)
		if !ok {
			if got != nil {
				t.Fatalf("a refused body gave %d values", len(got))
			}
			return
		}
		if len(got) > rfbody.MaxSets {
			t.Fatalf("%d values, over the cap", len(got))
		}
		if len(body) > 0 && (!json.Valid(body) || rfbody.VisitScalars(body, len(body), visitNone) != nil) {
			t.Fatal("a body that is not JSON, or that the bounded reader refuses, was accepted")
		}
		seen := map[string]bool{}
		for _, s := range got {
			if !strings.HasPrefix(s.Pointer, "/") || len(s.Pointer) > rfbody.MaxSetPointer || seen[s.Pointer] ||
				!json.Valid(s.Value) || rfbody.VisitScalars(s.Value, len(s.Value), visitNone) != nil {
				t.Fatalf("bad value set: %q = %q", s.Pointer, s.Value)
			}
			seen[s.Pointer] = true
		}
	})
}

func visitNone([]byte, byte, redfish.Span) error { return nil }
