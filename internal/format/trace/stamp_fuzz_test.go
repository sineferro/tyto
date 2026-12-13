// SPDX-License-Identifier: BSD-3-Clause

package trace_test

import (
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/format/trace"
)

// A stamp the reader takes is one the writer writes, byte for byte, with every hash in the sanitizer's form.
func FuzzStamp(f *testing.F) {
	h := strings.Repeat("0123456789abcdef", 4)
	good := `{"sanitizer":"tyto sanitize 0.5.0","rules":[{"name":"default","version":3,"sha256":"` + h + `"}],` +
		`"output":"` + h + `","report":"` + h + `"}`
	for _, seed := range []string{good, `{}`, `null`, `true`, `[]`, `{"sanitizer":"x","rules":[],"output":"` + h +
		`","report":"` + h + `"}`, strings.Replace(good, h, strings.ToUpper(h), 1), strings.Replace(good, `"default"`,
		`"\u00e9t\u00e9"`, 1)} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, member string) {
		data := []byte(stamped(member))
		tr, err := readBytes(data, fuzzLimits)
		if err != nil {
			return
		}
		z := tr.Header.Sanitized
		if z == nil {
			t.Fatal("a stamp member was taken as none")
		}
		hex := func(s string) bool { return len(s) == 64 && strings.Trim(s, "0123456789abcdef") == "" }
		if z.Sanitizer == "" || !hex(z.Output) || !hex(z.Report) || len(z.Rules) > trace.MaxRuleFiles {
			t.Fatalf("a stamp taken as %+v", z)
		}
		for _, r := range z.Rules {
			if r.Name == "" || r.Version < 0 || !hex(r.SHA256) {
				t.Fatalf("a rule taken as %+v", r)
			}
		}
		line, err := trace.HeaderLine(tr.Header)
		if err != nil || !strings.HasPrefix(string(data), string(line)) {
			t.Fatalf("the header taken is not as written (%v)", err)
		}
	})
}
