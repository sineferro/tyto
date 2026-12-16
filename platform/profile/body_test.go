// SPDX-License-Identifier: BSD-3-Clause

package profile_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/platform/profile"
)

const (
	capturedTag = `"capturedtag01"`
	manager     = `{"@odata.id":"/redfish/v1/Managers/1","DateTime":"2025-12-01T08:00:00Z","Reading":52,` +
		`"@odata.etag":"\"capturedtag01\""}`
	laterClock = `{"@odata.id":"/redfish/v1/Managers/1","DateTime":"2025-12-01T08:00:09Z","Reading":52,` +
		`"@odata.etag":"\"capturedtag01\""}`
	laterRead = `{"@odata.id":"/redfish/v1/Managers/1","DateTime":"2025-12-01T08:00:00Z","Reading":45,` +
		`"@odata.etag":"\"capturedtag01\""}`
	otherRead = `{"@odata.id":"/redfish/v1/Managers/1","DateTime":"2025-12-01T08:00:00Z","Reading":46,` +
		`"@odata.etag":"\"capturedtag01\""}`
)

func TestTag(t *testing.T) {
	lower24 := profile.ETag{Digits: 24}
	upper10 := profile.ETag{Digits: 10, Upper: true}
	noDate := profile.ETag{Digits: 20, WithoutDateTime: true}
	t.Run("a changed body gets a fresh tag of its digest, in the form's digits", func(t *testing.T) {
		for _, c := range []struct {
			e    profile.ETag
			form string
		}{{lower24, `^"[0-9a-f]{24}"$`}, {upper10, `^"[0-9A-F]{10}"$`}, {noDate, `^"[0-9a-f]{20}"$`}} {
			a := c.e.Tag(nil, "", capturedTag, []byte(manager), []byte(laterRead))
			b := c.e.Tag(nil, "", capturedTag, []byte(manager), []byte(otherRead))
			again := c.e.Tag(nil, "", `"another"`, []byte(laterClock), []byte(laterRead))
			if !regexp.MustCompile(c.form).MatchString(a) || a == b || a != again {
				t.Errorf("%+v: tags %s, %s, %s; want fresh tags of the form %s, one per body, whatever was captured",
					c.e, a, b, again, c.form)
			}
		}
	})
	t.Run("a body as captured keeps its captured tag", func(t *testing.T) {
		for _, e := range []profile.ETag{lower24, upper10, noDate} {
			if got := e.Tag(nil, "", capturedTag, []byte(manager), []byte(manager)); got != capturedTag {
				t.Errorf("%+v: %s, want the captured %s", e, got, capturedTag)
			}
		}
	})
	t.Run("a change of DateTime alone keeps the tag only where DateTime is left out", func(t *testing.T) {
		if got := noDate.Tag(nil, "", capturedTag, []byte(manager), []byte(laterClock)); got != capturedTag {
			t.Errorf("leaving DateTime out: %s, want the captured %s", got, capturedTag)
		}
		if got := lower24.Tag(nil, "", capturedTag, []byte(manager), []byte(laterClock)); got == capturedTag {
			t.Errorf("digesting DateTime: %s, want a fresh tag", got)
		}
	})
	t.Run("the tag a body repeats is not part of its digest", func(t *testing.T) {
		repeats := `{"@odata.id":"/redfish/v1/Managers/1","DateTime":"2025-12-01T08:00:00Z","Reading":45,` +
			`"@odata.etag":"\"0123\""}`
		if a, b := lower24.Tag(nil, "", capturedTag, []byte(manager), []byte(laterRead)),
			lower24.Tag(nil, "", capturedTag, []byte(manager), []byte(repeats)); a != b {
			t.Errorf("two bodies that differ in their own tag alone: %s and %s, want one tag", a, b)
		}
	})
	t.Run("a batch's stamp is kept whatever its readings do", func(t *testing.T) {
		kept := profile.ETag{Kept: true, Digits: 24}
		if got := kept.Tag(nil, "", capturedTag, []byte(manager), []byte(laterRead)); got != capturedTag {
			t.Errorf("%s, want the batch's %s", got, capturedTag)
		}
	})
	t.Run("a form of no digits tags a changed body with nothing", func(t *testing.T) {
		if got := (profile.ETag{}).Tag(nil, "", capturedTag, []byte(manager), []byte(laterRead)); got != "" {
			t.Errorf("%s, want no tag", got)
		}
	})
}

// A body of the dmtf baseline that is changed keeps a tag in its head, where it has one.
func TestDMTFBodies(t *testing.T) {
	table, err := profile.Families()
	if err != nil {
		t.Fatal(err)
	}
	e := table.Defaults[profile.DMTF].Bodies.ETag
	if e.V.Digits <= 0 || e.V.Kept || e.From != profile.Provisional {
		t.Errorf("the dmtf baseline's ETag rule %+v; want a fresh tag of some digits, provisional", e)
	}
}

// A seeded tag is the HMAC of the path and the body under the controller's key: no digest of the body a client could
// work out, and the same for the same key, path and body.
func TestSeededTag(t *testing.T) {
	const (
		path  = "/redfish/v1/Managers/1"
		was   = `{"Reading":52}`
		moved = `{"Reading":45}`
	)
	key := []byte("controller key")
	seeded := profile.ETag{Digits: 12, Seeded: true}
	drawn := func(key []byte, path, body string) string {
		m := hmac.New(sha256.New, key)
		m.Write([]byte(path + "\x00" + body))
		return hex.EncodeToString(m.Sum(nil))
	}
	t.Run("a changed body is tagged by the HMAC of its path and body, in the form's digits and case", func(t *testing.T) {
		for _, c := range []struct {
			e    profile.ETag
			want string
		}{
			{seeded, `"` + drawn(key, path, moved)[:12] + `"`},
			{profile.ETag{Digits: 64, Upper: true, Seeded: true}, `"` + strings.ToUpper(drawn(key, path, moved)) + `"`},
		} {
			if got := c.e.Tag(key, path, capturedTag, []byte(was), []byte(moved)); got != c.want {
				t.Errorf("%+v: %s, want %s", c.e, got, c.want)
			}
		}
	})
	t.Run("the tag a body repeats is no part of what is drawn", func(t *testing.T) {
		repeats := `{"Reading":45,"@odata.etag":"\"0123\""}`
		a := seeded.Tag(key, path, capturedTag, []byte(was), []byte(`{"Reading":45,"@odata.etag":"\"9\""}`))
		if b := seeded.Tag(key, path, capturedTag, []byte(was), []byte(repeats)); a != b {
			t.Errorf("two bodies that differ in their own tag alone: %s and %s, want one tag", a, b)
		}
	})
	t.Run("another key, path or body draws another tag", func(t *testing.T) {
		one := seeded.Tag(key, path, capturedTag, []byte(was), []byte(moved))
		for name, other := range map[string]string{
			"another key":  seeded.Tag([]byte("other key"), path, capturedTag, []byte(was), []byte(moved)),
			"another path": seeded.Tag(key, path+"/2", capturedTag, []byte(was), []byte(moved)),
			"another body": seeded.Tag(key, path, capturedTag, []byte(was), []byte(`{"Reading":46}`)),
		} {
			if other == one {
				t.Errorf("%s: %s, the same tag", name, other)
			}
		}
	})
	t.Run("a seeded tag is not the digest an unseeded rule gives", func(t *testing.T) {
		digest := profile.ETag{Digits: 12}
		if got, plain := seeded.Tag(key, path, capturedTag, []byte(was), []byte(moved)),
			digest.Tag(key, path, capturedTag, []byte(was), []byte(moved)); got == plain ||
			plain != digest.Tag(nil, "", capturedTag, []byte(was), []byte(moved)) {
			t.Errorf("seeded %s, unseeded %s; want the unseeded one the body's digest, which key and path leave alone", got,
				plain)
		}
	})
	t.Run("a body as captured keeps its captured tag", func(t *testing.T) {
		if got := seeded.Tag(key, path, capturedTag, []byte(was), []byte(was)); got != capturedTag {
			t.Errorf("%s, want the captured %s", got, capturedTag)
		}
		noDate := profile.ETag{Digits: 12, Seeded: true, WithoutDateTime: true}
		if got := noDate.Tag(key, path, capturedTag, []byte(manager), []byte(laterClock)); got != capturedTag {
			t.Errorf("a change of DateTime alone, left out: %s, want the captured %s", got, capturedTag)
		}
	})
	t.Run("with no key a seeded tag is drawn under the empty key", func(t *testing.T) {
		got, want := seeded.Tag(nil, "", capturedTag, []byte(was), []byte(moved)), `"`+drawn(nil, "", moved)[:12]+`"`
		if got != want {
			t.Errorf("%s, want %s", got, want)
		}
	})
}

func TestETagKeys(t *testing.T) {
	t.Run("a seeded rule and a repeat in the body are read, for the BMC and a relayed controller", func(t *testing.T) {
		table, err := famOf(head + "defaults:\n  bodies: {etag: {value: {digits: 12, upper: true, seeded: true, " +
			"inBody: header}, from: capture}}\n" +
			"  relays: {rly: {bodies: {etag: {value: {digits: 64, seeded: true}, from: manual}}}}\n")
		if err != nil {
			t.Fatal(err)
		}
		p := table.Defaults["fam"]
		if got, want := p.Bodies.ETag, (profile.Value[profile.ETag]{V: profile.ETag{Digits: 12, Upper: true, Seeded: true,
			InBody: profile.AsHeader}, From: profile.Capture}); got != want {
			t.Errorf("the BMC's rule %+v, want %+v", got, want)
		}
		if got := p.Relays["rly"].Bodies.ETag.V; got != (profile.ETag{Digits: 64, Seeded: true}) {
			t.Errorf("the relayed controller's rule %+v, want 64 seeded digits", got)
		}
		var rows []profile.Sourced
		for _, s := range p.Sourced(profile.Scope{Modelled: true, Relays: []string{"rly"}}) {
			if strings.HasSuffix(s.Name, "etag form") {
				rows = append(rows, s)
			}
		}
		if want := []profile.Sourced{{Name: "relayed etag form", Value: "64 digits, seeded", From: profile.Manual,
			Controller: "rly"}}; !reflect.DeepEqual(rows, want) {
			t.Errorf("rows %+v, want %+v", rows, want)
		}
	})
	t.Run("a rule's row says where the body repeats the tag", func(t *testing.T) {
		table, err := famOf(head + "defaults: {bodies: {etag: {value: {digits: 8, inBody: header}, from: manual}}}\n")
		if err != nil {
			t.Fatal(err)
		}
		rows := slices.DeleteFunc(table.Defaults["fam"].Sourced(profile.Scope{Modelled: true}),
			func(s profile.Sourced) bool { return s.Name != "etag form" })
		if want := []profile.Sourced{{Name: "etag form", Value: "8 digits, in the body as in the head",
			From: profile.Manual}}; !reflect.DeepEqual(rows, want) {
			t.Errorf("rows %+v, want %+v", rows, want)
		}
	})
	t.Run("an unseeded rule of more than 64 digits is still taken", func(t *testing.T) {
		if _, err := famOf(head + "defaults: {bodies: {etag: {value: {digits: 65}, from: manual}}}\n"); err != nil {
			t.Errorf("65 unseeded digits: %v", err)
		}
	})
	const said = "is not a valid family: a seeded tag that is kept, or of no hex digits or over 64"
	for _, c := range []struct{ name, rule, said string }{
		{"a seeded tag that is kept", "{digits: 12, seeded: true, kept: true}", said},
		{"a seeded tag of no digits", "{seeded: true}", said},
		{"a seeded tag of over 64 digits", "{digits: 65, seeded: true}", said},
		{"a seeded tag of negative digits", "{digits: -1, seeded: true}", said},
		{"a repeat in a form tyto has none of", "{digits: 12, inBody: bare}", "has a value of the wrong type"},
	} {
		t.Run(c.name+" is refused, for the BMC and a relayed controller", func(t *testing.T) {
			_, err := famOf(head + "defaults: {bodies: {etag: {value: " + c.rule + ", from: manual}}}\n")
			refusedAs(t, err, c.said)
			_, err = famOf(head + "defaults: {relays: {rly: {bodies: {etag: {value: " + c.rule + ", from: manual}}}}}\n")
			refusedAs(t, err, c.said)
		})
	}
}
