// SPDX-License-Identifier: BSD-3-Clause

package trace_test

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/format/trace"
)

func TestIntentAndRole(t *testing.T) {
	t.Run("a declared intent reads back from the header; one not declared is refused, writing nothing", func(t *testing.T) {
		for _, intent := range []string{"read-only", "write"} {
			dir := newDir(t)
			h := header()
			h.Intent = intent
			w, err := trace.Create(dir, h, 1<<30)
			if err != nil {
				t.Fatalf("Create with intent %s: %v", intent, err)
			}
			if got := closeAndRead(t, w, dir).Header.Intent; got != intent {
				t.Errorf("intent %q read back as %q", intent, got)
			}
		}
		for _, intent := range []string{"readonly", "Write", planted} {
			dir := newDir(t)
			h := header()
			h.Intent = intent
			if _, err := trace.Create(dir, h, 1<<30); !errors.Is(err, trace.ErrMalformed) {
				t.Errorf("Create with intent %q: %v, want ErrMalformed", intent, err)
			}
			if entries, _ := os.ReadDir(dir); len(entries) != 0 {
				t.Errorf("intent %q: the refused Create left %d entries", intent, len(entries))
			}
		}
	})
	t.Run("the role is written once, after lines, and reads back with them", func(t *testing.T) {
		for _, role := range []string{"ReadOnly", trace.RoleUnknown, "caf\u00e9"} {
			dir := newDir(t)
			w := create(t, dir)
			addAll(t, w, line(1))
			if err := w.Role(role); err != nil {
				t.Fatalf("Role(%q): %v", role, err)
			}
			addAll(t, w, line(2))
			if err := w.Role("Administrator"); err == nil {
				t.Errorf("a second role after %q was taken", role)
			}
			tr := closeAndRead(t, w, dir)
			if tr.Role != role || len(tr.Lines) != 2 {
				t.Errorf("read role %q and %d lines, want %q and 2", tr.Role, len(tr.Lines), role)
			}
		}
	})
	t.Run("a line the proxy sent itself reads back marked; any other origin is refused", func(t *testing.T) {
		dir := newDir(t)
		w := create(t, dir)
		own := line(1)
		own.Origin = trace.OriginProxy
		if err := w.Add(own); err != nil {
			t.Fatalf("Add of a proxy line: %v", err)
		}
		other := line(2)
		other.Origin = "client"
		if err := w.Add(other); !errors.Is(err, trace.ErrMalformed) {
			t.Errorf("Add of origin client: %v, want ErrMalformed", err)
		}
		addAll(t, w, line(3))
		tr := closeAndRead(t, w, dir)
		if len(tr.Lines) != 2 || tr.Lines[0].Origin != trace.OriginProxy || tr.Lines[1].Origin != "" {
			t.Errorf("read %d lines, origins %q", len(tr.Lines), func() []string {
				var o []string
				for _, l := range tr.Lines {
					o = append(o, l.Origin)
				}
				return o
			}())
		}
		head, first := validTrace()
		bad := head + "\n" + strings.Replace(first, `"rewrites":0}`, `"rewrites":0,"origin":"`+planted+`"}`, 1) + "\n"
		if _, err := readBytes([]byte(bad), trace.DefaultLimits); !errors.Is(err, trace.ErrMalformed) ||
			strings.Contains(err.Error(), planted) {
			t.Errorf("a line of an unknown origin: %v, want ErrMalformed without quoting it", err)
		}
	})
}
