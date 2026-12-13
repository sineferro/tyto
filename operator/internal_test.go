// SPDX-License-Identifier: BSD-3-Clause

package operator

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
)

func TestSchemaNames(t *testing.T) {
	t.Parallel()
	type unnamed struct{ X int }
	t.Run("a struct the table does not name fails the build of the API", func(t *testing.T) {
		defer func() {
			if recover() == nil {
				t.Error("a struct with no name in the table was named")
			}
		}()
		namer(reflect.TypeFor[unnamed](), "")
	})
	t.Run("a type that takes no schema of its own needs no name", func(t *testing.T) {
		for _, v := range []reflect.Type{reflect.TypeFor[string](), reflect.TypeFor[[]Request](), reflect.TypeFor[*int]()} {
			if n := namer(v, ""); n != "" {
				t.Errorf("%v named %q", v, n)
			}
		}
		if namer(reflect.TypeFor[*Mode](), "") != "Mode" {
			t.Error("a pointer to a named struct is not named as the struct is")
		}
	})
}

func TestErrorConstructor(t *testing.T) {
	t.Parallel()
	Handler("t", Backend{}) // with no setup of the test's own
	for status, want := range map[int]int{500: 400, 408: 400, 422: 400, 400: 400, 413: 413, 404: 404} {
		e := huma.NewError(status, "a message with a client's bytes")
		var out bytes.Buffer
		if e.GetStatus() != want || e.Error() != words[want] || marshal(&out, e) != nil || out.Len() != 0 {
			t.Errorf("NewError(%d) = %d %q, wrote %q; want %d %q and nothing", status, e.GetStatus(), e.Error(),
				out.String(), want, words[want])
		}
	}
	if e := huma.NewErrorWithContext(nil, 422, "x"); e.GetStatus() != 400 {
		t.Errorf("NewErrorWithContext(422) = %d, want 400", e.GetStatus())
	}
	for _, c := range []struct {
		err  error
		want int
	}{{nil, 0}, {ErrBody, 400}, {ErrConflict, 409}, {ErrUnavailable, 500}} {
		got := answer(c.err)
		if b, ok := got.(bare); c.err == nil && got != nil || c.err != nil && (!ok || b.status != c.want) {
			t.Errorf("answer(%v) = %v, want %d", c.err, got, c.want)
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

// Only an answer of a success takes a body: an answer that writes no status at all takes none.
func TestServedAnswer(t *testing.T) {
	t.Parallel()
	a := Act{Name: "x", Method: http.MethodPost, Path: "/admin/v1/x"}
	writes := func(codes ...int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			for _, c := range codes {
				w.WriteHeader(c)
			}
		}
	}
	for name, c := range map[string]struct {
		h    http.HandlerFunc
		want error
	}{
		"a 204":                    {writes(http.StatusNoContent), nil},
		"a body with no status":    {func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("{}")) }, nil},
		"a 400":                    {writes(http.StatusBadRequest), ErrBody},
		"a status after the first": {writes(http.StatusNoContent, http.StatusConflict), nil},
		"nothing written":          {writes(), ErrBody},
	} {
		if got := served(c.h, a, []byte("{}")); got != c.want {
			t.Errorf("%s: served = %v, want %v", name, got, c.want)
		}
	}
}
