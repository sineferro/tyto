// SPDX-License-Identifier: BSD-3-Clause

package trace_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/testing/testkit"
)

func TestReadBody(t *testing.T) {
	dir := newDir(t)
	w := create(t, dir)
	b, err := w.Put("bodies/1.req", []byte("abcd"))
	testkit.Must(t, err)
	testkit.Must(t, w.Close())
	root, err := os.OpenRoot(dir)
	testkit.Must(t, err)
	defer root.Close()
	for _, c := range []struct {
		name string
		body *trace.Body
		most int64
		want string
		err  error
	}{
		{"a body as recorded", &b, 4, "abcd", nil},
		{"a body over the bound", &b, 3, "", trace.ErrBody},
		{"no body", nil, 4, "", trace.ErrBody},
		{"a body that is no file", &trace.Body{Len: 4, Stored: 4, SHA256: b.SHA256}, 4, "", trace.ErrBody},
		{"a body stored in part", &trace.Body{File: b.File, Len: 8, Stored: 4, SHA256: b.SHA256}, 8, "", trace.ErrBody},
		{"a body of another length", &trace.Body{File: b.File, Len: 3, Stored: 3, SHA256: b.SHA256}, 4, "", atrest.ErrLimit},
		{"a body of another hash", &trace.Body{File: b.File, Len: 4, Stored: 4, SHA256: strings.Repeat("0", 64)}, 4, "",
			trace.ErrBody},
		{"a body longer than recorded", &trace.Body{File: b.File, Len: 5, Stored: 5, SHA256: b.SHA256}, 5, "", trace.ErrBody},
		{"a body named outside the directory", &trace.Body{File: "../x", Len: 4, Stored: 4, SHA256: b.SHA256}, 4, "",
			trace.ErrBody},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := trace.ReadBody(root, c.body, c.most)
			if c.err == nil && (err != nil || string(got) != c.want) {
				t.Fatalf("ReadBody = %q, %v; want %q", got, err, c.want)
			}
			if c.err != nil && (!errors.Is(err, c.err) || got != nil) {
				t.Fatalf("ReadBody = %q, %v; want %v", got, err, c.err)
			}
		})
	}
	t.Run("a body with a second name", func(t *testing.T) {
		testkit.Must(t, os.Link(filepath.Join(dir, "bodies", "1.req"), filepath.Join(dir, "bodies", "again")))
		if got, err := trace.ReadBody(root, &b, 4); err == nil || got != nil {
			t.Errorf("ReadBody = %q, %v; want a refusal", got, err)
		}
	})
}
