// SPDX-License-Identifier: BSD-3-Clause

package operator

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
)

func TestErrorConstructor(t *testing.T) {
	t.Parallel()
	Handler(func() Tokens { return Tokens{Admin: "t"} }, Backend{}) // with no setup of the test's own
	for status, want := range map[int]int{500: 400, 408: 400, 422: 400, 400: 400, 413: 413, 404: 404} {
		e := huma.NewError(status, "a message with a client's bytes")
		var out bytes.Buffer
		wrote := ""
		if want == 400 {
			wrote = "{\"reason\":\"bad-body\"}\n"
		}
		if e.GetStatus() != want || e.Error() != words[want] || marshal(&out, e) != nil || out.String() != wrote {
			t.Errorf("NewError(%d) = %d %q, wrote %q; want %d %q and %q", status, e.GetStatus(), e.Error(),
				out.String(), want, words[want], wrote)
		}
	}
	if e := huma.NewErrorWithContext(nil, 422, "x"); e.GetStatus() != 400 {
		t.Errorf("NewErrorWithContext(422) = %d, want 400", e.GetStatus())
	}
	for _, c := range []struct {
		err  error
		want refusal
	}{{nil, refusal{}}, {ErrBody, refuse(400, "bad-body")}, {ErrConflict, refuse(409, "conflict")},
		{ErrUnavailable, refuse(500, "")}} {
		got := answer(c.err)
		if c.err == nil && got != nil || c.err != nil && got != error(c.want) {
			t.Errorf("answer(%v) = %v, want %v", c.err, got, c.want)
		}
	}
}

// TestOneRegistrar holds that every operation is registered behind the mapper, and the error constructors are set in
// one place.
func TestOneRegistrar(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatal(err)
	}
	registers, installs := 0, 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		registers += strings.Count(string(src), "huma.Register(")
		if n := strings.Count(string(src), "huma.NewError = "); n > 0 && f != "huma.go" {
			t.Errorf("%s sets the error constructor", f)
		} else {
			installs += n
		}
	}
	if registers != 1 || installs != 1 {
		t.Errorf("%d calls of huma.Register and %d error constructors set in the package, want one each", registers, installs)
	}
}
