// SPDX-License-Identifier: BSD-3-Clause

package profile_test

import (
	"regexp"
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
			a := c.e.Tag(capturedTag, []byte(manager), []byte(laterRead))
			b := c.e.Tag(capturedTag, []byte(manager), []byte(otherRead))
			again := c.e.Tag(`"another"`, []byte(laterClock), []byte(laterRead))
			if !regexp.MustCompile(c.form).MatchString(a) || a == b || a != again {
				t.Errorf("%+v: tags %s, %s, %s; want fresh tags of the form %s, one per body, whatever was captured",
					c.e, a, b, again, c.form)
			}
		}
	})
	t.Run("a body as captured keeps its captured tag", func(t *testing.T) {
		for _, e := range []profile.ETag{lower24, upper10, noDate} {
			if got := e.Tag(capturedTag, []byte(manager), []byte(manager)); got != capturedTag {
				t.Errorf("%+v: %s, want the captured %s", e, got, capturedTag)
			}
		}
	})
	t.Run("a change of DateTime alone keeps the tag only where DateTime is left out", func(t *testing.T) {
		if got := noDate.Tag(capturedTag, []byte(manager), []byte(laterClock)); got != capturedTag {
			t.Errorf("leaving DateTime out: %s, want the captured %s", got, capturedTag)
		}
		if got := lower24.Tag(capturedTag, []byte(manager), []byte(laterClock)); got == capturedTag {
			t.Errorf("digesting DateTime: %s, want a fresh tag", got)
		}
	})
	t.Run("the tag a body repeats is not part of its digest", func(t *testing.T) {
		repeats := `{"@odata.id":"/redfish/v1/Managers/1","DateTime":"2025-12-01T08:00:00Z","Reading":45,` +
			`"@odata.etag":"\"0123\""}`
		if a, b := lower24.Tag(capturedTag, []byte(manager), []byte(laterRead)),
			lower24.Tag(capturedTag, []byte(manager), []byte(repeats)); a != b {
			t.Errorf("two bodies that differ in their own tag alone: %s and %s, want one tag", a, b)
		}
	})
	t.Run("a batch's stamp is kept whatever its readings do", func(t *testing.T) {
		kept := profile.ETag{Kept: true, Digits: 24}
		if got := kept.Tag(capturedTag, []byte(manager), []byte(laterRead)); got != capturedTag {
			t.Errorf("%s, want the batch's %s", got, capturedTag)
		}
	})
	t.Run("a form of no digits tags a changed body with nothing", func(t *testing.T) {
		if got := (profile.ETag{}).Tag(capturedTag, []byte(manager), []byte(laterRead)); got != "" {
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
