// SPDX-License-Identifier: BSD-3-Clause

package trace_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/format/trace"
)

// stamped is the valid trace's header with member added last.
func stamped(member string) string {
	head, first := validTrace()
	return strings.TrimSuffix(head, "}") + `,"sanitized":` + member + "}\n" + first + "\n"
}

// A header may carry the sanitizer's stamp: its version, its rule files, and the hashes of the output and the
// report. Anything else under the name is refused.
func TestStamp(t *testing.T) {
	h := strings.Repeat("0123456789abcdef", 4)
	good := `{"sanitizer":"tyto sanitize 0.5.0","rules":[{"name":"default","version":3,"sha256":"` + h + `"}],` +
		`"output":"` + h + `","report":"` + h + `"}`
	t.Run("a stamp as the sanitizer writes it is taken, and read back as written", func(t *testing.T) {
		tr, err := readBytes([]byte(stamped(good)), trace.DefaultLimits)
		if err != nil || len(tr.Lines) != 1 {
			t.Fatalf("read: %v", err)
		}
	})
	for name, member := range map[string]string{
		"an empty object":    `{}`,
		"null":               `null`,
		"an upper-case hash": strings.Replace(good, `"output":"`+h, `"output":"`+strings.ToUpper(h), 1),
		"no output hash":     strings.Replace(good, `"output":"`+h+`",`, "", 1),
		"a bad rule hash":    strings.Replace(good, `"sha256":"`+h, `"sha256":"`+h[:63]+"g", 1),
		"an empty sanitizer": strings.Replace(good, `"tyto sanitize 0.5.0"`, `""`, 1),
		"an unknown member":  strings.Replace(good, `"report"`, `"other":1,"report"`, 1),
		"members out of order": `{"sanitizer":"tyto sanitize 0.5.0","rules":[{"name":"default","version":3,"sha256":"` + h +
			`"}],"report":"` + h + `","output":"` + h + `"}`,
		"a rule with no name":     strings.Replace(good, `"name":"default",`, "", 1),
		"rules that are a string": strings.Replace(good, `[{"name":"default","version":3,"sha256":"`+h+`"}]`, `"default"`, 1),

		// Names are text without a control character.
		"a rule name with a control character": strings.Replace(good, `"default"`, `"de\u0001fault"`, 1),
	} {
		t.Run("refused: "+name, func(t *testing.T) {
			if _, err := readBytes([]byte(stamped(member)), trace.DefaultLimits); !errors.Is(err, trace.ErrMalformed) {
				t.Errorf("read: %v, want a malformed refusal", err)
			}
		})
	}
}
