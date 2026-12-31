// SPDX-License-Identifier: BSD-3-Clause

package operator_test

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/operator"
)

func TestBodyCaps(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-086", func(t *testing.T) {
		for _, r := range registered(t) {
			if r.Max == 0 {
				continue
			}
			method := r.Method
			t.Run(r.ID, func(t *testing.T) {
				var called int
				h := handler(secret, watched(&called))
				chunked := &tally{r: strings.NewReader(strings.Repeat(" ", int(r.Max)+1<<10))}
				refusedAs(t, "undeclared cap+1", call(h, method, r.Path, "Bearer "+secret, chunked, -1), 413)
				if int64(chunked.n) > r.Max+1 || called != 0 {
					t.Errorf("an undeclared body over the cap: %d read, %d calls, want at most cap+1 and none", chunked.n, called)
				}
				endless := &tally{r: &endless{}}
				refusedAs(t, "endless", call(h, method, r.Path, "Bearer "+secret, endless, -1), 413)
				if int64(endless.n) > r.Max+1 {
					t.Errorf("an endless body was read for %d bytes, cap %d", endless.n, r.Max)
				}
			})
		}
		t.Run("the two caps are told apart", func(t *testing.T) {
			var called int
			h := handler(secret, watched(&called))
			five := strings.Repeat(" ", 5<<10)
			reads := &tally{r: strings.NewReader(five)}
			refusedAs(t, "5 KiB on an act", call(h, "POST", "/admin/v1/clock/advance", "Bearer "+secret, reads, 5<<10), 413)
			if reads.n != 0 {
				t.Errorf("5 KiB declared on an act: %d bytes read, want none", reads.n)
			}
			if w := send(h, "POST", "/admin/v1/restore", `"`+five+`"`); w.Code != 204 || called != 1 {
				t.Errorf("5 KiB on restore = %d with %d calls, want it handed on", w.Code, called)
			}
		})
	})
}

// slow is a body that sends first and then fails.
type slow struct {
	first string
	then  error
}

func (s *slow) Read(p []byte) (int, error) {
	if s.first != "" {
		n := copy(p, s.first)
		s.first = s.first[n:]
		return n, nil
	}
	return 0, s.then
}

func TestReadDeadlines(t *testing.T) {
	t.Run("T-MODEL-079", func(t *testing.T) {
		t.Run("every operation that takes a body gives it the backend's read guard", func(t *testing.T) {
			for _, r := range registered(t) {
				if r.Max > 0 && r.Timeout != guard {
					t.Errorf("%s gives its body %v, want the guard %v", r.ID, r.Timeout, guard)
				}
			}
		})
		t.Run("a body that fails mid-read is a 400, not Huma's 500", func(t *testing.T) {
			var called int
			w := call(handler(secret, watched(&called)), "POST", "/admin/v1/clock/advance", "Bearer "+secret,
				&slow{first: `{"by":`, then: errors.New("the connection broke")}, -1)
			refusedAs(t, "a body that broke", w, 400)
			if called != 0 {
				t.Errorf("a body that broke reached the node")
			}
		})
		t.Run("a body that stalls past the guard is a 400, not a 408", func(t *testing.T) {
			var called int
			b := watched(&called)
			b.ReadGuard, b.RestoreBytes = 50*time.Millisecond, machineMax
			srv := testkit.Unstarted(t, operator.Handler(bearing(secret), b))
			srv.Start()
			defer srv.Close()
			conn, err := net.Dial("tcp", srv.Listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			fmt.Fprintf(conn, "POST /admin/v1/clock/advance HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\n"+
				"Content-Length: 20\r\n\r\n{\"by\":", secret)
			resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			got, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != 400 || string(got) != "{\"reason\":\"bad-body\"}\n" || called != 0 {
				t.Errorf("a stalled body = %d %q with %d calls, want 400 and bad-body", resp.StatusCode, got, called)
			}
		})
	})
}

func TestGuardsArePositive(t *testing.T) {
	t.Parallel()
	restore := func([]byte) error { return nil }
	for _, c := range []struct {
		what   string
		b      operator.Backend
		panics bool
	}{
		{"a body route with no read guard", operator.Backend{Clock: &steered{}}, true},
		{"a body route with a negative read guard", operator.Backend{Clock: &steered{}, ReadGuard: -1}, true},
		{"a restore with no cap", operator.Backend{Restore: restore, ReadGuard: guard}, true},
		{"a restore with a negative cap", operator.Backend{Restore: restore, ReadGuard: guard, RestoreBytes: -1}, true},
		{"a restore with both", operator.Backend{Restore: restore, ReadGuard: guard, RestoreBytes: 1}, false},
		{"no body route and no guard", operator.Backend{Validity: func() operator.Validity { return operator.Validity{} }},
			false},
	} {
		func() {
			defer func() {
				if p := recover(); (p != nil) != c.panics {
					t.Errorf("%s: panicked %v, want a panic %v", c.what, p, c.panics)
				}
			}()
			operator.Handler(bearing(secret), c.b)
		}()
	}
}

// linksOf is a body that sets n links of a part whose name is as long as given.
func linksOf(n, name int) string {
	l := `{"component":"` + strings.Repeat("g", name) + `","width":4}`
	return `{"links":[` + strings.TrimSuffix(strings.Repeat(l+",", n), ",") + `]}`
}

// inputsOf is a body that gives n inputs whose names are as long as given.
func inputsOf(n, name int) string {
	in := `{"signal":"` + strings.Repeat("s", name) + `","value":"25.125"}`
	return `{"inputs":[` + strings.TrimSuffix(strings.Repeat(in+",", n), ",") + `]}`
}

// An act of many links or inputs holds as many as a large node has, from outside and in the schedule, and no other act holds
// more for it.
func TestListsBounds(t *testing.T) {
	t.Parallel()
	entry := func(act, body string) string { return `{"after":"1m","act":"` + act + `","body":` + body + `}` }
	const links, inputs, add = "/admin/v1/machine/links", "/admin/v1/machine/inputs", "/admin/v1/schedule/add"
	long := `{"component":"` + strings.Repeat("g", 5<<10) + `"}`
	for _, c := range []struct {
		name, path, body string
		want             int
	}{
		{"the most links", links, linksOf(256, 32), 204},
		{"one more", links, linksOf(257, 1), 400},
		{"names too long for the body", links, linksOf(256, 64), 413},
		{"the most inputs", inputs, inputsOf(256, 24), 204},
		{"one input more", inputs, inputsOf(257, 1), 400},
		{"names of inputs too long for the body", inputs, inputsOf(256, 40), 413},
		{"the most inputs in an entry", add, entry("machine-inputs", inputsOf(256, 24)), 200},
		{"the most links in an entry", add, entry("machine-links", linksOf(256, 32)), 200},
		{"one more in an entry", add, entry("machine-links", linksOf(257, 1)), 400},
		{"names too long for the body, in an entry that holds them", add, entry("machine-links", linksOf(200, 64)), 400},
		{"another act's body past that act's bound, in an entry", add, entry("machine-reseat", long), 400},
	} {
		var called int
		w := send(handler(secret, watched(&called)), "POST", c.path, c.body)
		if w.Code != c.want || (called == 1) != (c.want < 300) {
			t.Errorf("%s = %d with %d calls, want %d", c.name, w.Code, called, c.want)
		}
	}
}
