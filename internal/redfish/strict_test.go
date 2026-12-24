// SPDX-License-Identifier: BSD-3-Clause

package redfish_test

import (
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/redfish"
)

type strictDoc struct {
	Name  string               `json:"Name"`
	Count int                  `json:"Count"`
	Inner *struct{ ID string } `json:"Inner"`
	Tags  []string             `json:"Tags"`
}

func TestStrict(t *testing.T) {
	const most = 64
	for _, c := range []struct {
		name string
		body string
		want strictDoc
		bad  bool
	}{
		{"an object", `{"Name":"a","Count":3,"Tags":["x"]}`, strictDoc{Name: "a", Count: 3, Tags: []string{"x"}}, false},
		{"an unknown member is ignored", `{"Name":"a","Other":1}`, strictDoc{Name: "a"}, false},
		{"a name of another case is no member", `{"name":"a","COUNT":3}`, strictDoc{}, false},
		{"a name given twice", `{"Name":"a","Name":"b"}`, strictDoc{}, true},
		{"a name given twice with one value", `{"Name":"a","Name":"a"}`, strictDoc{}, true},
		{"an unknown name given twice", `{"Other":1,"Other":2}`, strictDoc{}, true},
		{"a name given twice below", `{"Inner":{"ID":"a","ID":"b"}}`, strictDoc{}, true},
		{"two names that differ by case", `{"Name":"a","name":"b"}`, strictDoc{Name: "a"}, false},
		{"a value of the wrong type", `{"Count":"3"}`, strictDoc{}, true},
		{"a fraction for an integer", `{"Count":3.5}`, strictDoc{}, true},
		{"more after the value", `{"Name":"a"} {}`, strictDoc{}, true},
		{"text that is no JSON", `{"Name":`, strictDoc{}, true},
		{"invalid UTF-8", "{\"Name\":\"\xff\"}", strictDoc{}, true},
		{"nothing", ``, strictDoc{}, true},
		{"a body of exactly the cap", `{"Name":"` + strings.Repeat("a", most-11) + `"}`,
			strictDoc{Name: strings.Repeat("a", most-11)}, false},
		{"a body one byte over the cap", `{"Name":"` + strings.Repeat("a", most-10) + `"}`, strictDoc{}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			var got strictDoc
			err := redfish.Strict([]byte(c.body), most, &got)
			if c.bad {
				if !errors.Is(err, redfish.ErrStrict) {
					t.Fatalf("err = %v, want ErrStrict", err)
				}
				return
			}
			if err != nil || got.Name != c.want.Name || got.Count != c.want.Count || len(got.Tags) != len(c.want.Tags) {
				t.Errorf("got %+v, %v; want %+v", got, err, c.want)
			}
		})
	}
}

func TestStrictError(t *testing.T) {
	var s string
	err := redfish.Strict([]byte(`"`+"\xfe\xfeSECRET"+`"`), 64, &s)
	if err == nil || strings.Contains(err.Error(), "SECRET") || strings.Contains(err.Error(), "\xfe") {
		t.Errorf("an error that quotes the body: %v", err)
	}
}

func FuzzStrict(f *testing.F) {
	for _, s := range []string{`{"Name":"a","Count":3}`, `{"Name":"a","Name":"b"}`, `[1,2]`, `"x"`, `null`,
		`{"Inner":{"ID":"x"}}`} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		var d strictDoc
		err := redfish.Strict(body, 256, &d)
		if len(body) > 256 && err == nil {
			t.Fatalf("a body of %d bytes read under a cap of 256", len(body))
		}
		if err != nil && !errors.Is(err, redfish.ErrStrict) {
			t.Fatalf("an error that is not ErrStrict: %v", err)
		}
	})
}

func TestRefused(t *testing.T) {
	for body, want := range map[string]bool{
		`{"A":1,"B":{"C":[1,2]}}`: false, `{"A":1e400}`: false, `not JSON`: false, ``: false, `{"A":`: false,
		`{"A":1,"A":2}`: true, `{"A":{"B":1,"B":1}}`: true, "{\"A\":\"\xff\"}": true, `{"A":"\ud800"}`: true,
		`{"A":{"B":1},"C":{"B":1}}`: false, `[{"A":1},{"A":1}]`: false, `{"A":[{"B":1}],"B":1}`: false,
	} {
		if got := redfish.Refused([]byte(body)); got != want {
			t.Errorf("Refused(%q) = %v, want %v", body, got, want)
		}
	}
	// The names of the objects open at once are what the check holds, so past a bound they are refused, however the
	// body is shaped: the bound, not the body, sets what the check costs.
	// names is an object of n names under one member, or with closed, n names in objects of two in an array.
	names := func(n int, closed bool) []byte {
		var b strings.Builder
		b.WriteString(map[bool]string{false: `{"in":{`, true: `{"in":[{`}[closed])
		for i := range n {
			switch {
			case i > 0 && closed && i%2 == 0:
				b.WriteString("},{")
			case i > 0:
				b.WriteByte(',')
			}
			b.WriteString(`"n` + strconv.Itoa(i) + `":0`)
		}
		b.WriteString(map[bool]string{false: "}}", true: "}]}"}[closed])
		return []byte(b.String())
	}
	for _, c := range []struct {
		name string
		body []byte
		want bool
	}{
		{"one object at the bound", names(redfish.MaxNamesHeld-1, false), false},
		{"one object past it", names(redfish.MaxNamesHeld, false), true},
		{"many closed objects of more names in all", names(4*redfish.MaxNamesHeld, true), false},
	} {
		if got := redfish.Refused(c.body); got != c.want {
			t.Errorf("%s: Refused = %v, want %v", c.name, got, c.want)
		}
	}
}

// A strict body is told without a string made of each of its names.
func TestRefusedAllocates(t *testing.T) {
	var b strings.Builder
	for i := range 10000 {
		b.WriteString(`,{"Name` + strconv.Itoa(i) + `":0,"Other` + strconv.Itoa(i) + `":0}`)
	}
	body := []byte("[" + b.String()[1:] + "]")
	if n := testing.AllocsPerRun(5, func() {
		if redfish.Refused(body) {
			t.Fatal("a strict body is refused")
		}
	}); n > 1000 {
		t.Errorf("checking a body of 20000 names allocates %v times", n)
	}
}

// FuzzRefused holds the strict check to the strict reader's own view of a value: what a tolerant reader takes is
// refused exactly when the strict one finds it no valid value.
func FuzzRefused(f *testing.F) {
	for _, s := range []string{`{"A":1}`, `{"A":1e400}`, `{"A":1,"A":2}`, "{\"A\":\"\xff\"}", `{"A":"\ud800"}`, `x`, ``} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		want := json.Valid(body) && !jsontext.Value(body).IsValid()
		if got := redfish.Refused(body); got != want {
			t.Fatalf("Refused(%q) = %v, want %v", body, got, want)
		}
	})
}
