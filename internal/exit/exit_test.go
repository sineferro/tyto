// SPDX-License-Identifier: BSD-3-Clause

package exit

import (
	"errors"
	"fmt"
	"testing"
)

func TestCode(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"nil is success", nil, 0},
		{"findings", &Error{Kind: Findings}, 1},
		{"usage", &Error{Kind: Usage}, 2},
		{"unreachable", &Error{Kind: Unreachable}, 3},
		{"policy", &Error{Kind: Policy}, 4},
		{"internal", &Error{Kind: Internal}, 5},
		{"wrapped typed error", fmt.Errorf("context: %w", &Error{Kind: Policy}), 4},
		{"untyped error is internal", errors.New("boom"), 5},
		{"outermost typed error wins", &Error{Kind: Policy, Err: fmt.Errorf("x: %w", &Error{Kind: Unreachable})}, 4},
		{"a typed error of kind OK is still a failure", &Error{Kind: OK}, 5},
		{"a typed nil pointer is internal", error((*Error)(nil)), 5},
		{"joined errors take the first typed one", errors.Join(errors.New("plain"), &Error{Kind: Unreachable}), 3},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Code(c.err); got != c.want {
				t.Fatalf("Code() = %d, want %d", got, c.want)
			}
		})
	}
}

func TestKinds(t *testing.T) {
	for _, k := range []Kind{10, 255} {
		if got := Code(&Error{Kind: k}); got != int(k) {
			t.Errorf("Code(Kind(%d)) = %d, want %d", k, got, k)
		}
	}
	// Codes 6 to 9 are a child program's, and 256 is not a process exit status.
	for _, k := range []Kind{6, 9, 256} {
		if got := Code(&Error{Kind: k}); got != int(Internal) {
			t.Errorf("Code(Kind(%d)) = %d, want %d", k, got, Internal)
		}
	}
}

func TestError(t *testing.T) {
	cause := errors.New("connection refused")
	e := &Error{Kind: Unreachable, Err: cause}
	if !errors.Is(e, cause) {
		t.Fatal("errors.Is(e, cause) = false")
	}
	for _, c := range []struct {
		e    *Error
		want string
	}{
		{e, "connection refused"},
		{&Error{Kind: Policy}, "exit kind 4"},
	} {
		if got := c.e.Error(); got != c.want {
			t.Errorf("Error() = %q, want %q", got, c.want)
		}
	}
}

func TestResolve(t *testing.T) {
	// Capture's precedence among its exit codes: 5, 4, 11, 3, 10, 12.
	capture := []Kind{Internal, Policy, 11, Unreachable, 10, 12}
	cases := []struct {
		name  string
		kinds []Kind
		want  Kind
	}{
		{"no kinds", nil, OK},
		{"only OK", []Kind{OK, OK}, OK},
		{"OK is skipped", []Kind{OK, 10}, 10},
		{"the tool's order, not numeric", []Kind{Unreachable, 11}, 11},
		{"most severe of three", []Kind{12, Unreachable, 10}, 3},
		{"a kind out of range is Internal", []Kind{Policy, Kind(300)}, Internal},
		{"an unlisted kind ranks below listed ones", []Kind{Usage, 12}, 12},
		{"unlisted kinds alone", []Kind{Usage}, 2},
		{"among unlisted kinds the higher code wins", []Kind{Findings, Usage}, 2},
	}
	t.Run("Internal ranks first, listed or not", func(t *testing.T) {
		for _, order := range [][]Kind{{Unreachable, Policy}, {11, Unreachable, Internal}} {
			if got := Resolve(order, 11, Unreachable, Internal); got != Internal {
				t.Errorf("Resolve(%v) = %d, want 5", order, got)
			}
		}
	})
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Resolve(capture, c.kinds...); got != c.want {
				t.Fatalf("Resolve() = %d, want %d", got, c.want)
			}
		})
	}
}

func TestChild(t *testing.T) {
	t.Run("a child's code from 1 to 255 is passed on unchanged, wrapped or not", func(t *testing.T) {
		for _, code := range []int{1, 5, 255} {
			err := Child(code, errors.New("exited"))
			if got := Code(err); got != code {
				t.Errorf("Child(%d): code %d", code, got)
			}
			if got := Code(fmt.Errorf("ran: %w", err)); got != code {
				t.Errorf("Child(%d) wrapped: code %d", code, got)
			}
		}
	})
	t.Run("a code outside 1 to 255 is internal", func(t *testing.T) {
		for _, code := range []int{0, 256} {
			if got := Code(Child(code, nil)); got != int(Internal) {
				t.Errorf("Child(%d): code %d, want %d", code, got, Internal)
			}
		}
	})
}

func TestUsagef(t *testing.T) {
	err := Usagef("--%s is required", "target")
	if Code(err) != 2 || err.Error() != "--target is required" {
		t.Errorf("Usagef = %v, exit %d; want a usage error in those words", err, Code(err))
	}
	if Code(&Error{Kind: Policy}) == Code(err) {
		t.Error("a policy error exits as a usage error")
	}
}
