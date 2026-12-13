// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/format/trace"
)

// The pages are made absolute when the package starts, since the tests run away from the repository.
var (
	reportPage, reportPageErr   = filepath.Abs("../docs/reference/sanitize-report.md")
	capturePage, capturePageErr = filepath.Abs("../docs/reference/capture-format.md")
)

// fencedItems are the items of the list fenced as name on the page, each joined onto one line.
func fencedItems(page, name string) ([]string, error) {
	_, rest, found := strings.Cut(page, "<!-- members: "+name+".")
	fenced, _, closed := strings.Cut(rest, "<!-- end members -->")
	if !found || !closed {
		return nil, errors.New("no fenced member list " + name)
	}
	var items []string
	for line := range strings.Lines(fenced) {
		switch {
		case strings.HasPrefix(line, "- "):
			items = append(items, line[2:])
		case strings.HasPrefix(line, "  ") && len(items) > 0:
			items[len(items)-1] += " " + strings.TrimSpace(line)
		}
	}
	return items, nil
}

// pageMembers are the member paths the list fenced as name on the page names: the backquoted words of each item's
// head, which ends at its first colon outside backquotes.
func pageMembers(page, name string) ([]string, error) {
	items, err := fencedItems(page, name)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, item := range items {
		headed := false
		for i, word := range strings.Split(item, "`") {
			if i%2 == 1 {
				out = append(out, word)
			} else if strings.Contains(word, ":") {
				headed = true
				break
			}
		}
		if !headed {
			return nil, errors.New("an item of " + name + " has no head")
		}
	}
	slices.Sort(out)
	return out, nil
}

// tagPaths are the member paths a value of t encodes to under prefix, as encoding/json names them: a struct's
// members and, below a list of structs, its entries' members after "[]".
func tagPaths(t reflect.Type, prefix string) []string {
	var out []string
	for f := range t.Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if !f.IsExported() || name == "-" {
			continue
		}
		path := prefix + name
		out = append(out, path)
		ft := f.Type
		for ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		switch {
		case ft.Kind() == reflect.Struct:
			out = append(out, tagPaths(ft, path+".")...)
		case ft.Kind() == reflect.Slice && ft.Elem().Kind() == reflect.Struct:
			out = append(out, tagPaths(ft.Elem(), path+"[].")...)
		}
	}
	slices.Sort(out)
	return out
}

// memberDrift is what the page lists that the type lacks, and what the type has that the page leaves out.
func memberDrift(listed, tagged []string) (unknown, unlisted []string) {
	for _, m := range listed {
		if !slices.Contains(tagged, m) {
			unknown = append(unknown, m)
		}
	}
	for _, m := range tagged {
		if !slices.Contains(listed, m) {
			unlisted = append(unlisted, m)
		}
	}
	return unknown, unlisted
}

func TestReportPageMembers(t *testing.T) {
	data, err := os.ReadFile(reportPage)
	if err = errors.Join(reportPageErr, err); err != nil {
		t.Fatal(err)
	}
	page := string(data)
	types := []struct {
		fence, prefix string
		typ           reflect.Type
		holds         string
	}{
		{"report", "", reflect.TypeFor[reportDoc](), "rules[].sha256"},
		{"stamp", "sanitized.", reflect.TypeFor[trace.Sanitized](), "sanitized.rules[].sha256"},
	}
	for _, c := range types {
		t.Run("the page lists every member of the "+c.fence+" and no other", func(t *testing.T) {
			listed, err := pageMembers(page, c.fence)
			if err != nil {
				t.Fatal(err)
			}
			tagged := tagPaths(c.typ, c.prefix)
			if !slices.Contains(tagged, c.holds) {
				t.Fatalf("the %s's members %v lack %s", c.fence, tagged, c.holds)
			}
			if unknown, unlisted := memberDrift(listed, tagged); unknown != nil || unlisted != nil {
				t.Errorf("%s: listed but no member: %v; members not listed: %v", reportPage, unknown, unlisted)
			}
		})
	}

	t.Run("a member left off the page, or one the type lacks, is named", func(t *testing.T) {
		listed, err := pageMembers(page, "report")
		if err != nil {
			t.Fatal(err)
		}
		tagged := tagPaths(reflect.TypeFor[reportDoc](), "")
		short := slices.DeleteFunc(slices.Clone(listed), func(m string) bool { return m == "outputSha256" })
		if _, unlisted := memberDrift(short, tagged); !slices.Equal(unlisted, []string{"outputSha256"}) {
			t.Errorf("a page without outputSha256: unlisted %v, want [outputSha256]", unlisted)
		}
		if unknown, _ := memberDrift(append(listed, "counts.extra"), tagged); !slices.Equal(unknown, []string{"counts.extra"}) {
			t.Errorf("a page listing counts.extra: unknown %v, want [counts.extra]", unknown)
		}
	})

	t.Run("a renamed tag moves the member", func(t *testing.T) {
		type entry struct {
			Kept string `json:"kept"`
		}
		type doc struct {
			Top     int     `json:"top"`
			Entries []entry `json:"entries"`
			Skipped string  `json:"-"`
		}
		want := []string{"entries", "entries[].kept", "top"}
		if got := tagPaths(reflect.TypeFor[doc](), ""); !slices.Equal(got, want) {
			t.Errorf("tag paths %v, want %v", got, want)
		}
	})

	t.Run("a page with no fenced list, or an item with no head, is refused", func(t *testing.T) {
		if _, err := pageMembers("# Sanitize report\n- `report`: the format\n", "report"); err == nil {
			t.Error("a page with no fence was read")
		}
		headless := "<!-- members: report. -->\n- `report` the format\n<!-- end members -->\n"
		if _, err := pageMembers(headless, "report"); err == nil {
			t.Error("an item with no colon was read")
		}
	})
}

// topLevel are those of paths that name a member of the top object, not one below it.
func topLevel(paths []string) []string {
	return slices.DeleteFunc(slices.Clone(paths), func(p string) bool { return strings.ContainsAny(p, ".[") })
}

// unnamedChildren are the paths below the top level whose last member the item of their top-level member on the list
// fenced as name never backquotes.
func unnamedChildren(page, name string, paths []string) ([]string, error) {
	items, err := fencedItems(page, name)
	if err != nil {
		return nil, err
	}
	words := map[string][]string{}
	for _, item := range items {
		quoted := strings.Split(item, "`")
		for i := 1; i < len(quoted); i += 2 {
			words[quoted[1]] = append(words[quoted[1]], quoted[i])
		}
	}
	var out []string
	for _, p := range paths {
		top, _, below := strings.Cut(p, ".")
		if below && !slices.Contains(words[strings.TrimSuffix(top, "[]")], p[strings.LastIndex(p, ".")+1:]) {
			out = append(out, p)
		}
	}
	return out, nil
}

// The capture page lists capture.json's top-level members and names those below them in the prose of their item.
func TestCapturePageMembers(t *testing.T) {
	data, err := os.ReadFile(capturePage)
	if err = errors.Join(capturePageErr, err); err != nil {
		t.Fatal(err)
	}
	page := string(data)
	tagged := topLevel(tagPaths(reflect.TypeFor[capdir.Capture](), ""))
	if !slices.Contains(tagged, "runs") || slices.Contains(tagged, "tls.subject") {
		t.Fatalf("capture.json's top-level members %v", tagged)
	}

	t.Run("the page lists every top-level member of capture.json and no other", func(t *testing.T) {
		listed, err := pageMembers(page, "capture")
		if err != nil {
			t.Fatal(err)
		}
		if unknown, unlisted := memberDrift(listed, tagged); unknown != nil || unlisted != nil {
			t.Errorf("%s: listed but no member: %v; members not listed: %v", capturePage, unknown, unlisted)
		}
	})

	t.Run("each member below the top level is named in its top-level member's item", func(t *testing.T) {
		paths := tagPaths(reflect.TypeFor[capdir.Capture](), "")
		if !slices.Contains(paths, "limits.retries") || !slices.Contains(paths, "runs[].staleLogout") {
			t.Fatalf("capture.json's members %v", paths)
		}
		unnamed, err := unnamedChildren(page, "capture", paths)
		if err != nil {
			t.Fatal(err)
		}
		if unnamed != nil {
			t.Errorf("%s: members no item names: %v", capturePage, unnamed)
		}
		unnamed, err = unnamedChildren(strings.Replace(page, "`retries`, ", "", 1), "capture", paths)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(unnamed, []string{"limits.retries"}) {
			t.Errorf("a page without retries: unnamed %v, want [limits.retries]", unnamed)
		}
	})

	t.Run("a member dropped from the page, or renamed on it, is named", func(t *testing.T) {
		const note = "- `note`: the operator's `--note`.\n"
		if !strings.Contains(page, note) {
			t.Fatalf("the page has no item %q", note)
		}
		listed, err := pageMembers(strings.Replace(page, note, "", 1), "capture")
		if err != nil {
			t.Fatal(err)
		}
		if unknown, unlisted := memberDrift(listed, tagged); unknown != nil || !slices.Equal(unlisted, []string{"note"}) {
			t.Errorf("a page without note: unknown %v, unlisted %v, want [] and [note]", unknown, unlisted)
		}
		listed, err = pageMembers(strings.Replace(page, note, "- `notes`: the operator's `--note`.\n", 1), "capture")
		if err != nil {
			t.Fatal(err)
		}
		unknown, unlisted := memberDrift(listed, tagged)
		if !slices.Equal(unknown, []string{"notes"}) || !slices.Equal(unlisted, []string{"note"}) {
			t.Errorf("a page naming notes: unknown %v, unlisted %v, want [notes] and [note]", unknown, unlisted)
		}
	})
}
