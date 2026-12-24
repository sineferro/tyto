// SPDX-License-Identifier: BSD-3-Clause

package importer_test

import (
	"bytes"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/internal/rfbody"
)

const (
	dupPath   = root + "/Oem/Dup"
	dupBody   = `{"Name":"a","Name":"b","PowerState":"On"}`
	textBody  = "{\"Name\":\"a\xffb\"}"
	surrogate = `{"Name":"a\ud800b"}`
	bothBody  = "{\"Name\":\"a\xff\",\"Name\":\"b\"}"
)

func declared(path string, f redfish.Fault) importer.Options {
	return importer.Options{Defects: map[string]redfish.Fault{path: f}}
}

// A body the capture declares broken is kept as captured and marked, and any other that strict JSON refuses refuses the
// capture; a declaration that does not hold, in any way, refuses it too.
func TestDefects(t *testing.T) {
	base := []rec{native(root, serviceRoot), native(root+"/Systems", `{}`)}
	for _, c := range []struct {
		name string
		body string
		opts importer.Options
		want error
	}{
		{"a name given twice, declared", dupBody, declared(dupPath, redfish.DuplicateName), nil},
		{"text that is not UTF-8, declared", textBody, declared(dupPath, redfish.InvalidText), nil},
		{"a lone surrogate, declared", surrogate, declared(dupPath, redfish.InvalidText), nil},
		{"a name given twice, undeclared", dupBody, importer.Options{}, importer.ErrMalformed},
		{"a name given twice, another path declared", dupBody, declared(root+"/Systems", redfish.DuplicateName),
			importer.ErrMalformed},
		{"a name given twice, declared as bad text", dupBody, declared(dupPath, redfish.InvalidText), importer.ErrDefect},
		{"bad text, declared as a repeated name", textBody, declared(dupPath, redfish.DuplicateName), importer.ErrDefect},
		{"both faults, declared as a repeated name", bothBody, declared(dupPath, redfish.DuplicateName), importer.ErrDefect},
		{"both faults, declared as bad text", bothBody, declared(dupPath, redfish.InvalidText), importer.ErrDefect},
		{"both faults, undeclared", bothBody, importer.Options{}, importer.ErrMalformed},
		{"a strict body, declared", `{"Name":"a"}`, declared(dupPath, redfish.DuplicateName), importer.ErrDefect},
		{"a body that is no JSON, declared", `<html>502</html>`, declared(dupPath, redfish.InvalidText), importer.ErrDefect},
		{"a truncated body, declared", `{"Name":"a","Name":`, declared(dupPath, redfish.DuplicateName), importer.ErrDefect},
	} {
		t.Run(c.name, func(t *testing.T) {
			recs := append(slices.Clone(base), native(dupPath, c.body))
			c.opts.Families = markedTable
			s, _, err := importer.ImportRecords(recordsFrom(recs), c.opts)
			if !errors.Is(err, c.want) || c.want != nil && s != nil {
				t.Fatalf("ImportRecords = a store %v, %v; want %v", s != nil, err, c.want)
			}
			if c.want != nil {
				return
			}
			r, ok := s.Resource(dupPath)
			if !ok || r.Defect != c.opts.Defects[dupPath] || !bytes.Equal(r.Body, []byte(c.body)) {
				t.Errorf("the declared resource is %+v, %v; want it kept as captured and marked", r, ok)
			}
			if r, _ := s.Resource(root + "/Systems"); r.Defect != "" {
				t.Error("a body that is strict is marked a defect")
			}
		})
	}
	t.Run("a path the capture lacks, declared", func(t *testing.T) {
		_, _, err := importer.ImportRecords(recordsFrom(base), withTable(declared(dupPath, redfish.DuplicateName)))
		if !errors.Is(err, importer.ErrDefect) {
			t.Errorf("ImportRecords = %v, want a declaration that does not hold", err)
		}
	})
	t.Run("a declared path answers a defect, and another that is undeclared still refuses", func(t *testing.T) {
		recs := append(slices.Clone(base), native(dupPath, dupBody), native(root+"/Other", dupBody))
		_, _, err := importer.ImportRecords(recordsFrom(recs), withTable(declared(dupPath, redfish.DuplicateName)))
		if !errors.Is(err, importer.ErrMalformed) {
			t.Errorf("ImportRecords = %v, want the undeclared body refused", err)
		}
	})
	t.Run("a declared defect is kept in a capture directory, and its fault is not read as a fact", func(t *testing.T) {
		recs := append(slices.Clone(base), native(root+"/Systems/1", `{"PowerState":"On","PowerState":"Off"}`))
		dir := crawlOf(t, "", markedFamily, recs...)
		s, _ := imported(t, dir, declared(root+"/Systems/1", redfish.DuplicateName))
		if r, ok := s.Resource(root + "/Systems/1"); !ok || r.Defect != redfish.DuplicateName {
			t.Errorf("the declared resource is %+v, %v", r, ok)
		}
		if got := s.HostState(); len(got) != 0 {
			t.Errorf("host state %v of a body that is a defect", got)
		}
		refused(t, dir, importer.Options{}, importer.ErrMalformed)
	})
	t.Run("a service root strict JSON refuses refuses the capture at the root, for its links are read, whatever is declared",
		func(t *testing.T) {
			broken := strings.Replace(serviceRoot, `"Id": "RootService"`, `"Id": "RootService", "Id": "Again"`, 1)
			recs := []rec{native(root, broken), native(root+"/Systems", `{}`)}
			for name, c := range map[string]struct {
				opts importer.Options
				want error
			}{
				"declared":             {declared(root, redfish.DuplicateName), importer.ErrRoot},
				"undeclared, listed":   {importer.Options{Undeclared: true}, importer.ErrRoot},
				"declared as bad text": {declared(root, redfish.InvalidText), importer.ErrDefect},
				"undeclared":           {importer.Options{}, importer.ErrStrict},
			} {
				_, _, err := importer.ImportRecords(recordsFrom(recs), withTable(c.opts))
				var at *importer.Refusal
				atRoot := errors.As(err, &at) && at.Place == "record index 0"
				if !errors.Is(err, c.want) || c.want == importer.ErrRoot && !atRoot {
					t.Errorf("%s: ImportRecords = %v, want %v", name, err, c.want)
				}
			}
		})
	t.Run("a session collection the root names that is a defect names no session to drop", func(t *testing.T) {
		const named = root + "/AccountService/Sessions"
		typed := `{"@odata.type": "#SessionCollection.SessionCollection", "Members": []`
		for body, kept := range map[string]bool{typed + `}`: false, typed + `, "Name": "a", "Name": "b"}`: true} {
			recs := []rec{native(root, `{"@odata.id": "/redfish/v1", "Links": {"Sessions": {"@odata.id": "`+named+`"}}}`),
				native(root+"/Systems", `{}`), native(named, body), native(named+"/a1", `{"Id": "a1"}`)}
			opts := withTable(importer.Options{})
			if kept {
				opts = withTable(declared(named, redfish.DuplicateName))
			}
			s, _, err := importer.ImportRecords(recordsFrom(recs), opts)
			if err != nil {
				t.Fatalf("%s: ImportRecords = %v", body, err)
			}
			if _, ok := s.Resource(named + "/a1"); ok != kept {
				t.Errorf("%s: the member is kept %v, want %v", body, ok, kept)
			}
		}
	})
	t.Run("a member of a body that is a defect reaches no fact, where it would of one that is not", func(t *testing.T) {
		const system = root + "/Systems/1"
		for body, want := range map[string]int{`{"PowerState":"On"}`: 1, `{"PowerState":"On","Name":"a","Name":"b"}`: 0} {
			recs := append(slices.Clone(base), native(system, body))
			s, _, err := importer.ImportRecords(recordsFrom(recs), withTable(declared(system, redfish.DuplicateName)))
			if body == `{"PowerState":"On"}` {
				if !errors.Is(err, importer.ErrDefect) {
					t.Fatalf("a strict body declared: %v", err)
				}
				s, _, err = importer.ImportRecords(recordsFrom(recs), withTable(importer.Options{}))
			}
			if err != nil || len(s.HostState()) != want {
				t.Errorf("%s: host state %v, %v; want %d facts", body, s.HostState(), err, want)
			}
		}
	})
}

// A declaration covers every answer at its path, bare or with a query, each strict or broken the declared way; one whose
// path carries a query covers that answer alone, as a parent's expand that inlines a broken member is named.
func TestDefectAnswers(t *testing.T) {
	const parent = root + "/Oem"
	base := []rec{native(root, serviceRoot), native(root+"/Systems", `{}`)}
	strictPage := `{"Name":"c","Members":[]}`
	inlined := `{"Members":[{"Name":"a","Name":"b"}]}`
	type defect struct {
		path, query string
		fault       redfish.Fault
	}
	for _, c := range []struct {
		name     string
		recs     []rec
		declared map[string]redfish.Fault
		want     error
		defects  []defect // the answers kept as defects, by path and query
	}{
		{"a paged collection with one broken page", []rec{native(dupPath, strictPage), native(dupPath+"?$skip=1", dupBody)},
			map[string]redfish.Fault{dupPath: redfish.DuplicateName}, nil,
			[]defect{{dupPath, "$skip=1", redfish.DuplicateName}}},
		{"a strict select beside the declared bare answer",
			[]rec{native(dupPath, dupBody), native(dupPath+"?$select=Name", `{"Name":"b"}`)},
			map[string]redfish.Fault{dupPath: redfish.DuplicateName}, nil, []defect{{dupPath, "", redfish.DuplicateName}}},
		{"an expand of a parent, declared by its query",
			[]rec{native(parent, `{"Members":[]}`), native(parent+"?$expand=.", inlined)},
			map[string]redfish.Fault{parent + "?$expand=.": redfish.DuplicateName}, nil,
			[]defect{{parent, "$expand=.", redfish.DuplicateName}}},
		{"an expand of a parent, undeclared", []rec{native(parent, `{"Members":[]}`), native(parent+"?$expand=.", inlined)},
			nil, importer.ErrMalformed, nil},
		{"an expand of a parent, its member declared alone",
			[]rec{native(dupPath, dupBody), native(parent+"?$expand=.", inlined)},
			map[string]redfish.Fault{dupPath: redfish.DuplicateName}, importer.ErrMalformed, nil},
		{"a query declaration whose answer is strict",
			[]rec{native(parent, `{"Members":[]}`), native(parent+"?$expand=.", `{"Members":[]}`)},
			map[string]redfish.Fault{parent + "?$expand=.": redfish.DuplicateName}, importer.ErrDefect, nil},
		{"a query declaration the capture lacks", []rec{native(parent, `{"Members":[]}`)},
			map[string]redfish.Fault{parent + "?$expand=.": redfish.DuplicateName}, importer.ErrDefect, nil},
		{"a declaration whose answers all pass strictly",
			[]rec{native(dupPath, strictPage), native(dupPath+"?$skip=1", strictPage)},
			map[string]redfish.Fault{dupPath: redfish.DuplicateName}, importer.ErrDefect, nil},
		{"a page broken another way than declared", []rec{native(dupPath, dupBody), native(dupPath+"?$skip=1", textBody)},
			map[string]redfish.Fault{dupPath: redfish.DuplicateName}, importer.ErrDefect, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, _, err := importer.ImportRecords(recordsFrom(append(slices.Clone(base), c.recs...)),
				withTable(importer.Options{Defects: c.declared}))
			if !errors.Is(err, c.want) || c.want != nil && s != nil {
				t.Fatalf("ImportRecords = a store %v, %v; want %v", s != nil, err, c.want)
			}
			if c.want != nil {
				return
			}
			var got []defect
			for _, r := range slices.Concat(s.Resources(), s.Failures(), s.Queries()) {
				if r.Defect != "" {
					got = append(got, defect{r.Path, r.Query, r.Defect})
				}
			}
			if !slices.Equal(got, c.defects) {
				t.Errorf("defects kept %v, want %v", got, c.defects)
			}
			if !maps.Equal(s.Defects(), c.declared) {
				t.Errorf("the store declares %v, want %v", s.Defects(), c.declared)
			}
		})
	}
}

// strictBody takes a body strict JSON takes, and one broken the way a declaration that covers it names, and refuses all
// others; a declaration of a query covers that answer before one of its path.
func FuzzStrictBody(f *testing.F) {
	for _, s := range []string{dupBody, textBody, surrogate, bothBody, `{"Name":"a"}`, `<html>`, ``, `{"a":`, `[1,1]`,
		`{"a":{"b":1,"b":2}}`} {
		f.Add(s, string(redfish.DuplicateName), "$skip=1")
		f.Add(s, string(redfish.InvalidText), "")
		f.Add(s, "", "$expand=.")
	}
	f.Fuzz(func(t *testing.T, body, fault, query string) {
		defect, err := importer.StrictBody([]byte(body), redfish.Fault(fault), 1<<12)
		got, held := rfbody.StrictFault([]byte(body), 1<<12)
		switch {
		case err != nil && !errors.Is(err, importer.ErrMalformed) && !errors.Is(err, importer.ErrDefect):
			t.Fatalf("refused with %v", err)
		case defect != "" && (err != nil || fault == "" || !held || got != redfish.Fault(fault) || defect != got):
			t.Fatalf("a defect kept of %q declared %q: %v", body, fault, err)
		case err == nil && defect == "" && redfish.Refused([]byte(body)):
			t.Fatalf("a body strict JSON refuses was taken: %q", body)
		}
		declared := map[string]redfish.Fault{dupPath: redfish.DuplicateName, dupPath + "?" + query: redfish.InvalidText}
		at, ok := importer.Covering(dupPath, query, declared)
		want := dupPath
		if query != "" {
			want += "?" + query
		}
		if !ok || at != want {
			t.Fatalf("Covering(%q) = %q, %v; want %q", query, at, ok, want)
		}
		if at, ok := importer.Covering(root, query, declared); ok {
			t.Fatalf("Covering of an undeclared path = %q", at)
		}
	})
}

// An import that lists what a capture holds keeps a body strict JSON refuses that no declaration covers, as a
// declaration of its one fault would, and reports the declaration that would cover it; a body broken both ways, or one
// a declaration covers otherwise, is refused still.
func TestUndeclared(t *testing.T) {
	base := []rec{native(root, serviceRoot), native(root+"/Systems", `{}`)}
	expand := root + "/Systems?$expand=."
	for _, c := range []struct {
		name string
		recs []rec
		opts importer.Options
		want []importer.Undeclared
		err  error
	}{
		{"a name given twice", []rec{native(dupPath, dupBody), native(dupPath+"?$skip=1", dupBody)}, importer.Options{},
			[]importer.Undeclared{{At: dupPath, Breaks: redfish.DuplicateName, Answers: 2}}, nil},
		{"bad text, and an expand broken alone", []rec{native(dupPath, textBody), native(expand, dupBody)}, importer.Options{},
			[]importer.Undeclared{{At: dupPath, Breaks: redfish.InvalidText, Answers: 1},
				{At: expand, Breaks: redfish.DuplicateName, Answers: 1}}, nil},
		{"a declared defect beside one undeclared", []rec{native(dupPath, dupBody), native(root+"/Other", dupBody)},
			declared(dupPath, redfish.DuplicateName),
			[]importer.Undeclared{{At: root + "/Other", Breaks: redfish.DuplicateName, Answers: 1}}, nil},
		{"a strict capture", nil, importer.Options{}, nil, nil},
		{"both faults", []rec{native(dupPath, bothBody)}, importer.Options{}, nil, importer.ErrStrict},
		{"a declaration of the other fault", []rec{native(dupPath, dupBody)}, declared(dupPath, redfish.InvalidText), nil,
			importer.ErrDefect},
		{"two answers at a path broken two ways: a declaration each", []rec{native(dupPath, dupBody),
			native(dupPath+"?$skip=1", textBody)}, importer.Options{},
			[]importer.Undeclared{{At: dupPath, Breaks: redfish.DuplicateName, Answers: 1},
				{At: dupPath + "?$skip=1", Breaks: redfish.InvalidText, Answers: 1}}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			c.opts.Families, c.opts.Undeclared = markedTable, true
			s, rep, err := importer.ImportRecords(recordsFrom(append(slices.Clone(base), c.recs...)), c.opts)
			if !errors.Is(err, c.err) || c.err != nil && s != nil {
				t.Fatalf("ImportRecords = a store %v, %v; want %v", s != nil, err, c.err)
			}
			if c.err != nil {
				return
			}
			if !slices.Equal(rep.Undeclared, c.want) {
				t.Errorf("undeclared %+v, want %+v", rep.Undeclared, c.want)
			}
			kept := map[string]int{}
			for _, r := range slices.Concat(s.Resources(), s.Failures(), s.Queries()) {
				if r.Defect != "" {
					at, asked := r.Path, r.Path+"?"+r.Query
					named := func(at string) bool {
						return slices.ContainsFunc(c.want, func(u importer.Undeclared) bool { return u.At == at })
					}
					if r.Query != "" && (named(asked) || !named(at)) {
						at = asked
					}
					kept[at]++
				}
			}
			for _, u := range c.want {
				if kept[u.At] != u.Answers {
					t.Errorf("answers kept as defects under %s: %d, want %d", u.At, kept[u.At], u.Answers)
				}
			}
			if !maps.Equal(s.Defects(), c.opts.Defects) {
				t.Errorf("the store's declared defects %v, want only those declared, %v", s.Defects(), c.opts.Defects)
			}
		})
	}
	t.Run("an import that does not list them refuses the capture", func(t *testing.T) {
		recs := append(slices.Clone(base), native(dupPath, dupBody))
		if _, rep, err := importer.ImportRecords(recordsFrom(recs), withTable(importer.Options{})); !errors.Is(err,
			importer.ErrStrict) || rep.Undeclared != nil {
			t.Errorf("ImportRecords = %v, %+v; want the capture refused", err, rep.Undeclared)
		}
	})
}

// TestBodiesStrictJSON pins that a capture holding a body that is JSON but that the one strict decode refuses is
// refused, in the importer's fixed words, and that a body that is no JSON at all is kept as it is.
func TestBodiesStrictJSON(t *testing.T) {
	const page = `<html><body>502 Bad Gateway</body></html>`
	for _, c := range []struct {
		name string
		recs []rec
		bad  bool
	}{
		{"a name given twice in a nested member", []rec{native(root+"/Systems", `{"Name":"a","Oem":{"X":{"K":1,"K":2}}}`)}, true},
		{"a name given twice in an array element", []rec{native(root+"/Systems", `{"L":[{"K":1},{"K":1,"K":1}]}`)}, true},
		{"a byte that is not UTF-8 in a string", []rec{native(root+"/Systems", "{\"Name\":\"a\xffb\"}")}, true},
		{"a lone surrogate in a string", []rec{native(root+"/Systems", `{"Name":"a\ud800b"}`)}, true},
		{"a name given twice in a relayed body", []rec{relayed(root+"/Systems/1", `{"A":{"K":1,"K":2}}`)}, true},
		{"a name given twice in a failure", []rec{failed(root+"/Gone", 404, "application/json", `{"E":{"K":1,"K":2}}`)}, true},
		{"a name given twice in a body that is not the answer", []rec{native(root+"/Systems", `[{"K":1,"K":2}]`)}, true},
		{"a body of valid JSON", []rec{native(root+"/Systems",
			`{"Name":"a","Oem":{"X":{"K":1}},"L":[1,"b\ud83d\ude00"]}`)}, false},
		{"names that differ by case", []rec{native(root+"/Systems", `{"Name":"a","name":"b"}`)}, false},
		{"an empty body", []rec{native(root+"/Systems", ``)}, false},
		{"an HTML page", []rec{failed(root+"/Gone", 502, "text/html", page)}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			recs := append([]rec{native(root, `{"@odata.id": "/redfish/v1"}`)}, c.recs...)
			layout := crawlSpec("", markedFamily, recs...)
			_, _, err := importer.ImportRecords(recordsFrom(recs), importer.Options{})
			t.Run("records", func(t *testing.T) {
				if c.bad != errors.Is(err, importer.ErrMalformed) || !c.bad && err != nil {
					t.Errorf("records imported with %v, want malformed %v", err, c.bad)
				}
			})
			t.Run("capture", func(t *testing.T) {
				in := captureDir(t, layout)
				if c.bad {
					refused(t, in, importer.Options{}, importer.ErrMalformed)
					return
				}
				imported(t, in, importer.Options{})
			})
		})
	}
}
