// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"github.com/sineferro/tyto/internal/wire"
	"strings"
	"testing"
)

func TestCapturedBodiesAreReadStrictly(t *testing.T) {
	t.Run("an account policy", func(t *testing.T) {
		for _, c := range []struct {
			name, body string
			min, max   int
		}{
			{"read", `{"MinPasswordLength":8,"MaxPasswordLength":20}`, 8, 20},
			{"a name of another case", `{"minPasswordLength":8,"MAXPasswordLength":20}`, 0, 0},
			{"a name given twice", `{"MinPasswordLength":8,"MinPasswordLength":9,"MaxPasswordLength":20}`, 0, 0},
			{"a name given twice below", `{"Oem":{"X":1,"X":2},"MinPasswordLength":8,"MaxPasswordLength":20}`, 0, 0},
			{"a member of another type", `{"MinPasswordLength":8,"MaxPasswordLength":"20"}`, 8, 0},
		} {
			p, _ := policyOf(capturedPolicy(tree{accountService: {Status: 200, Body: []byte(c.body)}}))
			if p.min != c.min || p.max != c.max {
				t.Errorf("%s: read min %d, max %d, want %d, %d", c.name, p.min, p.max, c.min, c.max)
			}
		}
	})
	t.Run("the session listing", func(t *testing.T) {
		family := []byte(`{"@odata.id":"/family","Name":"Family"}`)
		for _, c := range []struct {
			name, captured string
			want           string
		}{
			{"a captured collection is followed", `{"Name":"Captured","Members":[]}`, `"Name":"Captured"`},
			{"a name given twice falls to the family's", `{"Name":"Captured","Name":"Twice"}`, `"Name":"Family"`},
			{"a name given twice below falls to the family's", `{"Name":"Captured","Oem":{"A":1,"A":2}}`, `"Name":"Family"`},
			{"a body that is no object falls to the family's", `[]`, `"Name":"Family"`},
		} {
			if got := string(listing([]byte(c.captured), family, "/coll", nil, nil)); !strings.Contains(got, c.want) {
				t.Errorf("%s: listing %s, want it to hold %s", c.name, got, c.want)
			}
		}
	})
	t.Run("the schema a body names", func(t *testing.T) {
		for _, c := range []struct{ name, body, want string }{
			{"named", `{"@odata.type":"#Chassis.v1_2_0.Chassis"}`, "Chassis.v1_2_0.Chassis"},
			{"named twice", `{"@odata.type":"#A.v1_0_0.A","@odata.type":"#B.v1_0_0.B"}`, ""},
			{"named of another case", `{"@ODATA.type":"#A.v1_0_0.A"}`, ""},
			{"no string", `{"@odata.type":7}`, ""},
		} {
			if got := odataType([]byte(c.body)); got != c.want {
				t.Errorf("%s: odataType = %q, want %q", c.name, got, c.want)
			}
		}
	})
}

func TestTopOf(t *testing.T) {
	for _, c := range []struct {
		pointer, top string
		deeper       bool
	}{
		{"/Password", "Password", false},
		{"/Password/", "Password", true},
		{"/Password/x", "Password", true},
		{"/a~1b", "a/b", false},
		{"/t~0", "t~", false},
		{"/a~1b/c", "a/b", true},
		{"", "", false},
		{"Password", "", false},
	} {
		if top, deeper := topOf(c.pointer); top != c.top || deeper != c.deeper {
			t.Errorf("topOf(%q) = %q, %v; want %q, %v", c.pointer, top, deeper, c.top, c.deeper)
		}
	}
}

// The kind of what a request presents follows the last line of a repeated header, and the count says it was
// repeated, which authenticate refuses.
func TestPresented(t *testing.T) {
	h := func(pairs ...string) []wire.Header {
		var out []wire.Header
		for i := 0; i < len(pairs); i += 2 {
			out = append(out, wire.Header{Name: pairs[i], Value: pairs[i+1]})
		}
		return out
	}
	for _, c := range []struct {
		name    string
		headers []wire.Header
		kind    string
		auths   int
		tokens  int
	}{
		{"nothing", h("Accept", "x"), "none", 0, 0},
		{"one Basic line", h("authorization", "Basic YTpi"), "basic", 1, 0},
		{"one other scheme", h("Authorization", "Bearer x"), "other", 1, 0},
		{"a token", h("x-auth-token", "t"), "token", 0, 1},
		{"a token and an Authorization line", h("X-Auth-Token", "t", "Authorization", "Basic YTpi"), "token", 1, 1},
		{"two lines, the last not Basic", h("Authorization", "Basic YTpi", "Authorization", "Bearer x"), "other", 2, 0},
		{"two lines, the last Basic", h("Authorization", "Bearer x", "Authorization", "Basic YTpi"), "basic", 2, 0},
		{"two token lines", h("X-Auth-Token", "a", "x-auth-token", "b"), "token", 0, 2},
	} {
		got := presented(c.headers)
		if got.kind != c.kind || got.authorizations != c.auths || got.tokens != c.tokens {
			t.Errorf("%s: kind %q, %d Authorization, %d token; want %q, %d, %d", c.name, got.kind, got.authorizations,
				got.tokens, c.kind, c.auths, c.tokens)
		}
	}
	tbl := &table{}
	if _, ok := tbl.authenticate(presented(h("Authorization", "Basic YTpi", "Authorization", "Basic YTpi"))); ok {
		t.Error("two Authorization lines authenticate")
	}
}
