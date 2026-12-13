// SPDX-License-Identifier: BSD-3-Clause

package wire

import (
	"bufio"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestGet(t *testing.T) {
	hs := []Header{{Name: "Host", Value: "bmc"}, {Name: "x-dup", Value: "first"}, {Name: "X-Dup", Value: "second"},
		{Name: "X-Empty", Value: ""}}
	for _, c := range []struct {
		name, want string
		ok         bool
	}{
		{"Host", "bmc", true},
		{"HOST", "bmc", true},
		{"X-Dup", "first", true},
		{"X-Empty", "", true},
		{"X-Absent", "", false},
		{"Hos", "", false},
		{"Host ", "", false},
		{"", "", false},
	} {
		if got, ok := Get(hs, c.name); got != c.want || ok != c.ok {
			t.Errorf("Get(%q) = %q, %v; want %q, %v", c.name, got, ok, c.want, c.ok)
		}
	}
	if got, ok := Get(nil, "Host"); got != "" || ok {
		t.Errorf("Get of no headers = %q, %v", got, ok)
	}
}

func TestValues(t *testing.T) {
	hs := []Header{{Name: "Via", Value: "a"}, {Name: "X", Value: "x"}, {Name: "via", Value: "b"}, {Name: "VIA", Value: ""}}
	if got, want := Values(hs, "Via"), []string{"a", "b", ""}; !reflect.DeepEqual(got, want) {
		t.Errorf("Values(Via) = %q, want %q", got, want)
	}
	if got := Values(hs, "Absent"); len(got) != 0 {
		t.Errorf("Values(Absent) = %q, want none", got)
	}
}

func FuzzGet(f *testing.F) {
	f.Add("Name", "name", "v")
	f.Add("a", "B", "")
	f.Fuzz(func(t *testing.T, name, asked, value string) {
		hs := []Header{{Name: "Other", Value: "o"}, {Name: name, Value: value}, {Name: name, Value: "again"}}
		var want []string
		for _, h := range hs {
			if strings.EqualFold(h.Name, asked) {
				want = append(want, h.Value)
			}
		}
		got, ok := Get(hs, asked)
		if ok != (len(want) > 0) || ok && got != want[0] {
			t.Fatalf("Get(%q) = %q, %v among %q", asked, got, ok, want)
		}
		if all := Values(hs, asked); !slices.Equal(all, want) {
			t.Fatalf("Values(%q) = %q, want %q", asked, all, want)
		}
	})
}

func TestRequestLength(t *testing.T) {
	for _, c := range []struct {
		name, head string
		want       int64
		refused    bool
	}{
		{"none declared", "Host: b\r\n", 0, false},
		{"one declared", "Content-Length: 5\r\n", 5, false},
		{"another case", "content-length: 7\r\n", 7, false},
		{"twice, agreeing", "Content-Length: 5\r\ncontent-length: 5\r\n", 5, false},
		{"twice, conflicting", "Content-Length: 5\r\ncontent-length: 6\r\n", 0, true},
		{"not a number", "Content-Length: 5x\r\n", 0, true},
		{"chunked", "Transfer-Encoding: chunked\r\n", 0, true},
		{"chunked beside a length", "Content-Length: 5\r\nTransfer-Encoding: chunked\r\n", 0, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, err := ReadRequest(bufio.NewReader(strings.NewReader("POST /x HTTP/1.1\r\n" + c.head + "\r\n12345")))
			if c.refused {
				if err == nil {
					t.Fatalf("read with Length %d, want a refusal", r.Length)
				}
				return
			}
			if err != nil || r.Length != c.want {
				t.Fatalf("Length = %d, %v; want %d", r.Length, err, c.want)
			}
		})
	}
}

func TestCloses(t *testing.T) {
	conn := func(v string) []Header { return []Header{{Name: "connection", Value: v}} }
	for _, c := range []struct {
		name  string
		proto string
		hs    []Header
		want  bool
	}{
		{"1.1 with nothing", "HTTP/1.1", nil, false},
		{"1.1 close", "HTTP/1.1", conn("close"), true},
		{"1.1 close in a list, any case", "HTTP/1.1", conn("Keep-Alive, CLOSE"), true},
		{"1.1 on a second line", "HTTP/1.1", append(conn("keep-alive"), Header{Name: "Connection", Value: "close"}), true},
		{"1.1 a token that only holds close", "HTTP/1.1", conn("closed"), false},
		{"1.0 with nothing", "HTTP/1.0", nil, true},
		{"1.0 keep-alive", "HTTP/1.0", conn("keep-alive"), false},
		{"1.0 keep-alive then close", "HTTP/1.0", conn("keep-alive, close"), true},
	} {
		if got := Closes(c.proto, c.hs); got != c.want {
			t.Errorf("%s: Closes = %v, want %v", c.name, got, c.want)
		}
	}
}
