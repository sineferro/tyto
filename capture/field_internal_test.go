// SPDX-License-Identifier: BSD-3-Clause

package capture

import (
	"testing"

	"github.com/sineferro/tyto/internal/wire"
)

func TestFieldOf(t *testing.T) {
	etag := func(name string, values ...string) *wire.Response {
		r := &wire.Response{}
		for _, v := range values {
			r.Headers = append(r.Headers, wire.Header{Name: name, Value: v})
		}
		return r
	}
	for _, c := range []struct {
		name string
		a, b *wire.Response
		same bool
	}{
		{"the same value", etag("ETag", `"a"`), etag("ETag", `"a"`), true},
		{"a value in another case", etag("ETag", `"A"`), etag("ETag", `"a"`), false},
		{"a name in another case", etag("etag", `"a"`), etag("ETag", `"a"`), true},
		{"the first of two fields alone", etag("ETag", `"a"`, `"b"`), etag("ETag", `"a"`), true},
		{"the first of two fields differing", etag("ETag", `"b"`, `"a"`), etag("ETag", `"a"`), false},
		{"neither present", etag("ETag"), etag("ETag"), true},
		{"one present, one absent", etag("ETag", `"a"`), etag("ETag"), false},
		{"an empty value is not absent", etag("ETag", ""), etag("ETag"), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := fieldOf(c.a, "ETag") == fieldOf(c.b, "ETag"); got != c.same {
				t.Errorf("same = %v, want %v", got, c.same)
			}
		})
	}
}
