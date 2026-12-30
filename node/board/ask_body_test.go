// SPDX-License-Identifier: BSD-3-Clause

package board

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/sineferro/tyto/controller"
)

func TestBodyOf(t *testing.T) {
	stream := func(s string, n int64) *controller.Request {
		return &controller.Request{Stream: strings.NewReader(s), Length: n}
	}
	for name, c := range map[string]struct {
		req  *controller.Request
		want string
		err  error
	}{
		"a body that was read":          {&controller.Request{Body: []byte("{}")}, "{}", nil},
		"a stream, to its length":       {stream("abcdef", 4), "abcd", nil},
		"a stream shorter than it says": {stream("abc", 4), "abc", io.ErrUnexpectedEOF},
		"a stream of a length it has":   {stream("abc", 3), "abc", nil},
	} {
		if got, err := bodyOf(t.Context(), c.req); string(got) != c.want || !errors.Is(err, c.err) {
			t.Errorf("%s: %q, %v; want %q, %v", name, got, err, c.want, c.err)
		}
	}
	t.Run("the end of the context ends the read of a stream that does not come", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		pr, pw := io.Pipe()
		cut := errors.New("cut")
		cancel()
		r := &controller.Request{Stream: pr, Length: 1, Abort: func() { pw.CloseWithError(cut) }}
		if _, err := bodyOf(ctx, r); err != cut {
			t.Errorf("bodyOf = %v, want the abort", err)
		}
	})
}
