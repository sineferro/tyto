// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/rules"
)

// FuzzReportRules holds the reader of a report's rule files to its word: whatever the bytes are, it gives no list a run
// could not have made, and where the bytes are a JSON document it gives the list a plain decoder finds.
func FuzzReportRules(f *testing.F) {
	sum := strings.Repeat("ab", 32)
	file := func(name string) string { return `{"name":"` + name + `","version":1,"sha256":"` + sum + `"}` }
	for _, s := range []string{
		`{"report":2,"rules":[` + file("base") + `,` + file("acme") + `]}`,
		`{"findings":[{"file":"a","rules":[]},[1,[2]],{}],"rules":[` + file("base") + `],"review":null}`,
		`{"rules":[` + file("base") + `],"rules":[` + file("base") + `,` + file("acme") + `]}`,
		`{"rules":[` + file("acme") + `]}`, `{"rules":[` + file("base") + `,` + file("base") + `]}`,
		`{"rules":[{"name":"base","version":0,"sha256":"` + sum + `"}]}`,
		`{"rules":[{"name":"base","version":1,"sha256":"AB"}]}`, `{"rules":[]}`, `{"report":2}`, `[]`, `{`, ``,
		`{"rules":[` + file("base") + `]} trailing`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		got, err := readRecorded(bytes.NewReader(data))
		if err != nil {
			return
		}
		if len(got) == 0 || len(got) > 17 || got[0].Name != "base" {
			t.Fatalf("read %+v, which no run lists", got)
		}
		for i, r := range got {
			if !rules.ValidName(r.Name) || r.Version < 1 || len(r.SHA256) != 64 ||
				slices.ContainsFunc(got[:i], func(o rules.Info) bool { return o.Name == r.Name }) {
				t.Fatalf("read %+v, which no run lists", got)
			}
		}
		var doc map[string]json.RawMessage
		var want []rules.Info
		if json.Valid(data) {
			if err := json.Unmarshal(data, &doc); err != nil || json.Unmarshal(doc["rules"], &want) != nil ||
				!slices.Equal(want, got) {
				t.Fatalf("read %+v, a decoder finds %+v (%v)", got, want, err)
			}
		}
	})
}

// The rule files are read from a report however many findings come before them: the reader is bounded by what a run
// writes, not by what a list of rule files needs.
func TestRecordedPastFindings(t *testing.T) {
	sum := strings.Repeat("ab", 32)
	doc := reportDoc{Report: 2, Rules: []rules.Info{{Name: "base", Version: 1, SHA256: sum}}}
	for i := range 1 << 14 {
		doc.Findings = append(doc.Findings, finding{File: "bodies/" + strconv.Itoa(i) + ".json",
			Pointer: "/" + strings.Repeat("Member/", 40), Matcher: "hex", Kind: "shape", SHA256: sum})
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	in := filepath.Join(t.TempDir(), "out")
	if err := os.WriteFile(in+reportSuffix, data, 0o600); err != nil {
		t.Fatal(err)
	}
	got, found, err := recordedRules(in)
	if err != nil || !found || !slices.Equal(got, doc.Rules) {
		t.Errorf("a report of %d bytes: %+v, %v, %v; want its rule files", len(data), got, found, err)
	}
}
